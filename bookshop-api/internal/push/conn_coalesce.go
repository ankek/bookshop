package push

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// coalesceWindow is the per-connection window; a variable so tests can shrink it.
var coalesceWindow = CoalesceWindow

// coalesceState is the per-Conn coalescing plumbing (A18/A72). It is created
// lazily on first use, so connections that never receive a coalesced topic pay
// nothing. The flush goroutine exits when the Conn is done.
type coalesceState struct {
	once sync.Once
	co   *Coalescer
	kick chan struct{}
}

// Coalescer returns the connection's coalescer, starting its flush goroutine
// on first use. After mutating it directly call KickCoalescer; the
// Hub.EmitCoalesced / Conn.Coalesce helpers do both.
func (c *Conn) Coalescer() *Coalescer {
	c.coalesce.once.Do(func() {
		c.coalesce.co = NewCoalescer(c.hub.clock, coalesceWindow)
		c.coalesce.kick = make(chan struct{}, 1)
		go c.flushLoop()
	})
	return c.coalesce.co
}

// KickCoalescer tells the flush goroutine to re-read NextDeadline.
func (c *Conn) KickCoalescer() {
	c.Coalescer()
	select {
	case c.coalesce.kick <- struct{}{}:
	default:
	}
}

// Coalesce runs add against the connection's Coalescer and re-arms the flush
// timer.
func (c *Conn) Coalesce(add func(*Coalescer)) {
	add(c.Coalescer())
	c.KickCoalescer()
}

// flushLoop sleeps until the coalescer's earliest deadline, drains it and
// queues the frames with Send (so overflow still closes with 4408).
func (c *Conn) flushLoop() {
	co := c.coalesce.co
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		wait := time.Hour
		if dl, ok := co.NextDeadline(); ok {
			wait = max(dl.Sub(c.hub.clock.Now()), time.Millisecond)
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
		select {
		case <-c.done:
			return
		case <-c.closing:
			return
		case <-c.coalesce.kick:
		case <-timer.C:
			for _, env := range co.Drain() {
				c.SendEnvelope(env)
				if alias, ok := scanAlias(env); ok {
					c.SendEnvelope(alias)
				}
			}
		}
	}
}

// scanAlias duplicates a LIBRARY_SCAN task-progress frame onto
// /queue/library-scan-progress (contracts/ws-push.md).
func scanAlias(env Envelope) (Envelope, bool) {
	if env.Topic != TopicTaskProgress {
		return Envelope{}, false
	}
	var p struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(env.Payload, &p) != nil || p.Type != string(domain.TaskTypeLibraryScan) {
		return Envelope{}, false
	}
	return Envelope{Topic: TopicLibraryScanAlias, Payload: env.Payload}, true
}

// EmitCoalesced is Emit for coalesced topics: for every connection whose user
// the callback accepts (return true after queueing on co), the connection's
// flush goroutine delivers the batched frame at the end of its window. topic
// is only validated (not reserved/unknown) and used for the Subscribable gate;
// the callback decides what to Add*.
func (h *Hub) EmitCoalesced(topic string, add func(u *domain.User, co *Coalescer) bool) error {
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
		co := c.Coalescer()
		if add(u, co) {
			c.KickCoalescer()
		}
	}
	return nil
}

// EmitTaskProgress queues a task resource (payload, already in REST shape,
// JSON-encodable) for every connected user: GET /tasks is not filtered per
// user, so neither is this. Last payload per taskID wins within a window;
// LIBRARY_SCAN frames are also sent on /queue/library-scan-progress.
func (h *Hub) EmitTaskProgress(taskID string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return h.EmitCoalesced(TopicTaskProgress, func(_ *domain.User, co *Coalescer) bool {
		co.AddTaskProgress(taskID, raw)
		return true
	})
}
