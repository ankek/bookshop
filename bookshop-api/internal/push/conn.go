package push

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultQueueSize is the per-connection outbound buffer (FR-P-09).
const DefaultQueueSize = 256

// DefaultPingInterval is the server ping period.
const DefaultPingInterval = 30 * time.Second

const (
	closeNormalShutdown = 1001 // "going away"
	writeTimeout        = 10 * time.Second
)

// Socket is the transport a Conn writes to. T024 adapts *websocket.Conn
// (coder/websocket) to it; tests use an in-memory fake.
type Socket interface {
	// WriteText sends one text frame.
	WriteText(ctx context.Context, data []byte) error
	// Ping sends a ping and waits for the pong (or ctx expiry).
	Ping(ctx context.Context) error
	// Close performs the close handshake with code; it must not block
	// indefinitely and must be safe to call after the peer has gone.
	Close(code int, reason string) error
}

// Conn is one authenticated socket owned by a Hub. Frames are queued on a
// bounded channel and written by a single goroutine; a full queue closes the
// connection with 4408 instead of blocking the emitter.
type Conn struct {
	hub    *Hub
	sock   Socket
	userID int64

	out     chan []byte
	closing chan struct{} // graceful: flush queue, then close
	done    chan struct{} // closed once the socket has been closed

	closeOnce sync.Once
	code      int
	reason    string
	finished  atomic.Bool

	coalesce coalesceState // conn_coalesce.go

	subMu sync.RWMutex
	subs  map[string]struct{}
}

func newConn(h *Hub, sock Socket, userID int64, queue int) *Conn {
	return &Conn{
		hub:     h,
		sock:    sock,
		userID:  userID,
		out:     make(chan []byte, queue),
		closing: make(chan struct{}),
		done:    make(chan struct{}),
		subs:    map[string]struct{}{},
	}
}

// UserID is the authenticated user.
func (c *Conn) UserID() int64 { return c.userID }

// Done is closed once the connection has been closed and deregistered.
func (c *Conn) Done() <-chan struct{} { return c.done }

// CloseCode reports the code the connection was closed with (0 while open).
func (c *Conn) CloseCode() int {
	select {
	case <-c.done:
		return c.code
	default:
		return 0
	}
}

// Subscribe opts the connection in to a subscribable topic (e.g. /queue/log).
func (c *Conn) Subscribe(topic string) {
	c.subMu.Lock()
	c.subs[topic] = struct{}{}
	c.subMu.Unlock()
}

// Unsubscribe reverses Subscribe.
func (c *Conn) Unsubscribe(topic string) {
	c.subMu.Lock()
	delete(c.subs, topic)
	c.subMu.Unlock()
}

// Subscribed reports whether topic was subscribed.
func (c *Conn) Subscribed(topic string) bool {
	c.subMu.RLock()
	_, ok := c.subs[topic]
	c.subMu.RUnlock()
	return ok
}

// Send queues an encoded frame without blocking. It reports false when the
// connection is closing/closed or when the queue overflowed (in which case the
// connection is closed with 4408). A per-connection coalescer (T022) plugs in
// by calling Send for each frame it flushes.
func (c *Conn) Send(frame []byte) bool {
	select {
	case <-c.closing:
		return false
	case <-c.done:
		return false
	default:
	}
	select {
	case c.out <- frame:
		return true
	default:
		c.Close(CloseSlowConsumer, "slow consumer")
		return false
	}
}

// SendEnvelope marshals and queues env.
func (c *Conn) SendEnvelope(env Envelope) bool {
	b, err := env.Marshal()
	if err != nil {
		return false
	}
	return c.Send(b)
}

// Close closes the connection immediately (queued frames are dropped).
func (c *Conn) Close(code int, reason string) {
	c.closeOnce.Do(func() {
		c.code, c.reason = code, reason
		close(c.closing)
		c.finish(false)
	})
}

// CloseAfterFlush writes everything already queued, then closes with code.
func (c *Conn) CloseAfterFlush(code int, reason string) {
	c.closeOnce.Do(func() {
		c.code, c.reason = code, reason
		close(c.closing)
	})
}

func (c *Conn) finish(flushFirst bool) {
	if !c.finished.CompareAndSwap(false, true) {
		return
	}
	_ = flushFirst
	_ = c.sock.Close(c.code, c.reason)
	c.hub.remove(c)
	close(c.done)
}

// run is the single writer: it drains the queue, pings on the hub's ticker and
// performs the close once asked to. Started by Hub.Attach.
func (c *Conn) run(ctx context.Context) {
	tk := c.hub.newTicker(c.hub.pingEvery)
	defer tk.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ctx.Done():
			c.Close(closeNormalShutdown, "server shutdown")
			return
		case frame := <-c.out:
			if !c.write(ctx, frame) {
				return
			}
		case <-tk.C():
			pctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := c.sock.Ping(pctx)
			cancel()
			if err != nil {
				c.Close(CloseSlowConsumer, "ping failed")
				return
			}
		case <-c.closing:
			// Graceful close: flush what is queued (Close() already
			// finished the conn, in which case done wins above/below).
			for {
				select {
				case frame := <-c.out:
					if !c.write(ctx, frame) {
						return
					}
				default:
					c.finish(true)
					return
				}
			}
		}
	}
}

func (c *Conn) write(ctx context.Context, frame []byte) bool {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := c.sock.WriteText(wctx, frame); err != nil {
		c.Close(CloseSlowConsumer, "write failed")
		return false
	}
	return true
}
