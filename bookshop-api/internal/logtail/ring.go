package logtail

import (
	"sync"

	"github.com/bookshop-app/bookshop/internal/push"
)

// DefaultCapacity is the number of recent lines retained.
const DefaultCapacity = 500

// Ring is a fixed-capacity, concurrency-safe buffer of log lines.
type Ring struct {
	mu    sync.Mutex
	buf   []push.LogLine
	start int // index of oldest
	n     int
}

// NewRing returns a ring holding at most capacity lines (DefaultCapacity if <= 0).
func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Ring{buf: make([]push.LogLine, capacity)}
}

// Add appends a line, evicting the oldest when full.
func (r *Ring) Add(l push.LogLine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.n < len(r.buf) {
		r.buf[(r.start+r.n)%len(r.buf)] = l
		r.n++
		return
	}
	r.buf[r.start] = l
	r.start = (r.start + 1) % len(r.buf)
}

// Snapshot returns a copy of the retained lines, oldest to newest.
func (r *Ring) Snapshot() []push.LogLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]push.LogLine, r.n)
	for i := 0; i < r.n; i++ {
		out[i] = r.buf[(r.start+i)%len(r.buf)]
	}
	return out
}

// Len returns the number of retained lines.
func (r *Ring) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}
