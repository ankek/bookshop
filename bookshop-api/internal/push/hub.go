package push

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ErrHubClosed is returned by Attach after Shutdown.
var ErrHubClosed = errors.New("push: hub closed")

// Ticker abstracts time.Ticker so tests can drive pings.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

// NewTickerFunc builds a ping ticker; tests inject a manual one.
type NewTickerFunc func(d time.Duration) Ticker

func realNewTicker(d time.Duration) Ticker { return realTicker{time.NewTicker(d)} }

type realTicker struct{ *time.Ticker }

func (t realTicker) C() <-chan time.Time { return t.Ticker.C }

// Builder produces the payload one recipient should receive. Returning
// ok=false skips that recipient.
type Builder func(u *domain.User) (payload any, ok bool)

// Hub routes events to the connections authorized to receive them.
type Hub struct {
	opts      Options
	clock     Clock
	newTicker NewTickerFunc
	pingEvery time.Duration
	queue     int
	authz     *authzCache

	mu     sync.RWMutex
	conns  map[int64]map[*Conn]struct{}
	closed bool
	wg     sync.WaitGroup
}

// NewHub builds a hub.
func NewHub(opts Options) *Hub {
	h := &Hub{opts: opts, clock: opts.Clock, newTicker: opts.NewTicker, pingEvery: opts.PingInterval, queue: opts.QueueSize,
		conns: map[int64]map[*Conn]struct{}{}}
	if h.clock == nil {
		h.clock = ClockFunc(time.Now)
	}
	if h.newTicker == nil {
		h.newTicker = realNewTicker
	}
	if h.pingEvery <= 0 {
		h.pingEvery = DefaultPingInterval
	}
	if h.queue <= 0 {
		h.queue = DefaultQueueSize
	}
	h.authz = newAuthzCache(opts.Users, h.clock, opts.AuthzTTL)
	return h
}

// Attach registers an authenticated socket for userID and starts its writer.
// The returned Conn is closed (and deregistered) via its Close methods, a
// write/ping failure, a queue overflow, Revoke or Shutdown. T024 calls Attach
// after a successful auth frame; ctx should outlive the request handler's
// read loop (cancelling it closes the Conn with 1001).
func (h *Hub) Attach(ctx context.Context, sock Socket, userID int64) (*Conn, error) {
	c := newConn(h, sock, userID, h.queue)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ErrHubClosed
	}
	set := h.conns[userID]
	if set == nil {
		set = map[*Conn]struct{}{}
		h.conns[userID] = set
	}
	set[c] = struct{}{}
	h.wg.Add(1)
	h.mu.Unlock()
	go func() {
		defer h.wg.Done()
		c.run(ctx)
	}()
	return c, nil
}

func (h *Hub) remove(c *Conn) {
	h.mu.Lock()
	if set := h.conns[c.userID]; set != nil {
		delete(set, c)
		if len(set) == 0 {
			delete(h.conns, c.userID)
		}
	}
	h.mu.Unlock()
}

// ConnCount returns the number of live connections for userID.
func (h *Hub) ConnCount(userID int64) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.conns[userID])
}

// Invalidate drops the cached authorization state of userID so the next
// delivery decision re-reads the directory (call after library assignment or
// admin-flag changes).
func (h *Hub) Invalidate(userID int64) { h.authz.Invalidate(userID) }

// User returns the (TTL-cached) directory state of userID; T024 uses it for
// subscribe authorization.
func (h *Hub) User(ctx context.Context, userID int64) (*domain.User, error) {
	return h.authz.get(ctx, userID)
}

func (h *Hub) snapshot() []*Conn {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []*Conn
	for _, set := range h.conns {
		for c := range set {
			out = append(out, c)
		}
	}
	return out
}

// Emit delivers topic to every connection whose user the builder accepts,
// checking authorization (cached <= 5 s) per recipient. Subscribable topics
// reach only connections that subscribed. Reserved topics return
// ErrReservedTopic.
func (h *Hub) Emit(topic string, build Builder) error {
	if err := DefaultRegistry.CheckEmit(topic); err != nil {
		return err
	}
	entry, _ := DefaultRegistry.Lookup(topic)
	ctx := context.Background()
	for _, c := range h.snapshot() {
		if entry.Subscribable && !c.Subscribed(topic) {
			continue
		}
		u, err := h.authz.get(ctx, c.userID)
		if err != nil {
			continue
		}
		payload, ok := build(u)
		if !ok {
			continue
		}
		env, err := NewEnvelope(topic, payload)
		if err != nil {
			return err
		}
		c.SendEnvelope(env)
	}
	return nil
}

// EmitLibrary delivers a library-scoped event (book-add, book-update,
// books-remove, book-cover-update, library-health) to exactly the connected
// users assigned the library, and to admins. Reserved topics return
// ErrReservedTopic.
func (h *Hub) EmitLibrary(topic string, libraryID int64, payload any) error {
	if err := DefaultRegistry.CheckEmit(topic); err != nil {
		return err
	}
	if e, _ := DefaultRegistry.Lookup(topic); e.Scope != ScopeLibrary {
		return fmt.Errorf("push: topic %s is not library-scoped", topic)
	}
	return h.Emit(topic, func(u *domain.User) (any, bool) {
		return payload, u.CanAccessLibrary(libraryID)
	})
}

// EmitAfterCommit registers EmitLibrary on tx so the event is announced only
// once the transaction has committed, exactly once, and never on rollback.
// Topic validity is checked eagerly so callers see the error inside the tx.
func (h *Hub) EmitAfterCommit(tx postgres.Tx, topic string, libraryID int64, payload any) error {
	if err := DefaultRegistry.CheckEmit(topic); err != nil {
		return err
	}
	tx.AfterCommit(func() { _ = h.EmitLibrary(topic, libraryID, payload) })
	return nil
}

// Revoke sends `/queue/session-revoked` with the reason to every socket of the
// user and then closes them (4401) once the frame is flushed. The user's
// cached authorization is dropped.
func (h *Hub) Revoke(userID int64, reason string) error {
	h.authz.Invalidate(userID)
	env, err := NewEnvelope(TopicSessionRevoked, SessionRevokedPayload{Reason: reason})
	if err != nil {
		return err
	}
	h.mu.RLock()
	var conns []*Conn
	for c := range h.conns[userID] {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	for _, c := range conns {
		c.SendEnvelope(env)
		c.CloseAfterFlush(CloseUnauthorized, "session revoked")
	}
	return nil
}

// Shutdown closes every connection with 1001 (flushing queued frames), refuses
// new ones and waits for the writers to finish or ctx to expire.
func (h *Hub) Shutdown(ctx context.Context) error {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	for _, c := range h.snapshot() {
		c.CloseAfterFlush(closeNormalShutdown, "server shutdown")
	}
	waited := make(chan struct{})
	go func() { h.wg.Wait(); close(waited) }()
	select {
	case <-waited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
