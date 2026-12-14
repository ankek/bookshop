package logtail

import (
	"context"
	"log/slog"
	"time"

	"github.com/bookshop-app/bookshop/internal/push"
)

// Publisher fans a redacted line out to live subscribers (the /queue/log
// topic). Implementations must not block.
type Publisher interface {
	PublishLog(push.LogLine)
}

// PublisherFunc adapts a function to Publisher.
type PublisherFunc func(push.LogLine)

// PublishLog implements Publisher.
func (f PublisherFunc) PublishLog(l push.LogLine) { f(l) }

// Handler is a slog.Handler that passes every record to the wrapped handler
// unchanged and additionally redacts records at level >= info into the ring
// and the publisher.
type Handler struct {
	next   slog.Handler
	ring   *Ring
	pub    Publisher // may be nil
	min    slog.Level
	groups []string
	pre    map[string]any // redacted, nested by groups at time of WithAttrs
}

// New wraps next. ring must be non-nil (use NewRing(DefaultCapacity)); pub may be nil.
func New(next slog.Handler, ring *Ring, pub Publisher) *Handler {
	return &Handler{next: next, ring: ring, pub: pub, min: slog.LevelInfo}
}

// Ring returns the backing ring (for snapshot-on-subscribe).
func (h *Handler) Ring() *Ring { return h.ring }

// Enabled implements slog.Handler.
func (h *Handler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.min || h.next.Enabled(ctx, l)
}

// Handle implements slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if h.next.Enabled(ctx, r.Level) {
		err = h.next.Handle(ctx, r.Clone())
	}
	if r.Level < h.min {
		return err
	}
	attrs := cloneMap(h.pre)
	if r.NumAttrs() > 0 {
		target := descend(attrs, h.groups)
		r.Attrs(func(a slog.Attr) bool {
			addAttr(target, a)
			return true
		})
	}
	t := r.Time
	if t.IsZero() {
		t = time.Now()
	}
	line := push.LogLine{
		Time:  t.UTC().Format(time.RFC3339Nano),
		Level: r.Level.String(),
		Msg:   RedactString(r.Message),
	}
	if len(attrs) > 0 {
		line.Attrs = attrs
	}
	h.ring.Add(line)
	if h.pub != nil {
		h.pub.PublishLog(line)
	}
	return err
}

// WithAttrs implements slog.Handler.
func (h *Handler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.next = h.next.WithAttrs(as)
	c.pre = cloneMap(h.pre)
	if c.pre == nil {
		c.pre = map[string]any{}
	}
	target := descend(c.pre, h.groups)
	for _, a := range as {
		addAttr(target, a)
	}
	return &c
}

// WithGroup implements slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	c := *h
	c.next = h.next.WithGroup(name)
	if name != "" {
		c.groups = append(append([]string(nil), h.groups...), name)
	}
	return &c
}

// descend returns the nested map at path, creating it as needed.
func descend(m map[string]any, path []string) map[string]any {
	for _, g := range path {
		sub, ok := m[g].(map[string]any)
		if !ok {
			sub = map[string]any{}
			m[g] = sub
		}
		m = sub
	}
	return m
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			out[k] = cloneMap(sub)
		} else {
			out[k] = v
		}
	}
	return out
}

// addAttr redacts and stores a into dst.
func addAttr(dst map[string]any, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		members := a.Value.Group()
		if a.Key == "" { // inline group
			for _, m := range members {
				addAttr(dst, m)
			}
			return
		}
		if IsDeniedKey(a.Key) {
			dst[a.Key] = Mask
			return
		}
		sub, ok := dst[a.Key].(map[string]any)
		if !ok {
			sub = map[string]any{}
			dst[a.Key] = sub
		}
		for _, m := range members {
			addAttr(sub, m)
		}
		return
	}
	if IsDeniedKey(a.Key) {
		dst[a.Key] = Mask
		return
	}
	dst[a.Key] = RedactValue(a.Value.Any())
}
