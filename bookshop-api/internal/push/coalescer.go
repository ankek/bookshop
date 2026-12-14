package push

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
)

// CoalesceWindow is the per-connection, per-topic coalescing window (A18:
// "about 2 Hz" implemented as 500 ms).
const CoalesceWindow = 500 * time.Millisecond

// Clock is the time source injected into a Coalescer so tests are
// deterministic.
type Clock interface{ Now() time.Time }

// ClockFunc adapts a func to Clock (e.g. ClockFunc(time.Now)).
type ClockFunc func() time.Time

// Now implements Clock.
func (f ClockFunc) Now() time.Time { return f() }

// topicState is the pending state for one coalesced topic.
type topicState struct {
	start time.Time // window start; zero when idle
	ids   []int64   // insertion order of pending book ids
	books map[int64]json.RawMessage
}

// Coalescer batches the high-rate topics of ONE connection (A18). It is pull
// based: the owner calls Add* as events arrive, asks NextDeadline for when to
// wake (timer), and calls Drain at/after that time to obtain the frames to
// write. It never starts goroutines or sleeps. Safe for concurrent use.
//
// Rules:
//   - book-add / book-update: ids merge within a window (a re-added id keeps
//     its position, last payload wins); at most MaxBooksPerFrame per frame and
//     at most one frame per topic per window, so a backlog drains at <= 2
//     frames/s per topic; the union of frames equals the set added.
//   - task-progress: last payload per task id wins; one envelope per pending
//     task id per window.
type Coalescer struct {
	clock  Clock
	window time.Duration

	mu     sync.Mutex
	books  map[string]*topicState // TopicBookAdd, TopicBookUpdate
	tasks  map[string]json.RawMessage
	tstart time.Time
	tseq   []string
}

// NewCoalescer builds a Coalescer. A zero window means CoalesceWindow; a nil
// clock means the wall clock.
func NewCoalescer(clock Clock, window time.Duration) *Coalescer {
	if clock == nil {
		clock = ClockFunc(time.Now)
	}
	if window <= 0 {
		window = CoalesceWindow
	}
	return &Coalescer{
		clock:  clock,
		window: window,
		books: map[string]*topicState{
			TopicBookAdd:    {books: map[int64]json.RawMessage{}},
			TopicBookUpdate: {books: map[int64]json.RawMessage{}},
		},
		tasks: map[string]json.RawMessage{},
	}
}

// AddBook queues one book (id plus its JSON representation) for topic, which
// must be TopicBookAdd or TopicBookUpdate.
func (c *Coalescer) AddBook(topic string, id int64, book json.RawMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.books[topic]
	if !ok {
		return fmt.Errorf("push: topic %q is not coalesced as books", topic)
	}
	if _, dup := st.books[id]; !dup {
		st.ids = append(st.ids, id)
	}
	st.books[id] = book
	if st.start.IsZero() {
		st.start = c.clock.Now()
	}
	return nil
}

// DropBooks discards any pending book-add / book-update entries for ids, so a
// frame queued before the books were hidden or purged can never reach the
// client after the books-remove that followed it. A later AddBook for the same
// id (e.g. after an unhide) is queued normally.
func (c *Coalescer) DropBooks(ids ...int64) {
	if len(ids) == 0 {
		return
	}
	drop := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		drop[id] = struct{}{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, st := range c.books {
		if len(st.ids) == 0 {
			continue
		}
		kept := st.ids[:0:0]
		for _, id := range st.ids {
			if _, gone := drop[id]; gone {
				delete(st.books, id)
				continue
			}
			kept = append(kept, id)
		}
		st.ids = kept
		if len(st.ids) == 0 {
			st.start = time.Time{}
		}
	}
}

// AddTaskProgress queues a task-progress payload; the last one per taskID in a
// window wins.
func (c *Coalescer) AddTaskProgress(taskID string, payload json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, dup := c.tasks[taskID]; !dup {
		c.tseq = append(c.tseq, taskID)
	}
	c.tasks[taskID] = payload
	if c.tstart.IsZero() {
		c.tstart = c.clock.Now()
	}
}

// Pending reports whether anything is queued.
func (c *Coalescer) Pending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.nextLocked()
	return ok
}

// NextDeadline returns when the earliest pending window closes.
func (c *Coalescer) NextDeadline() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nextLocked()
}

func (c *Coalescer) nextLocked() (time.Time, bool) {
	var best time.Time
	found := false
	consider := func(start time.Time) {
		d := start.Add(c.window)
		if !found || d.Before(best) {
			best, found = d, true
		}
	}
	for _, st := range c.books {
		if len(st.ids) > 0 {
			consider(st.start)
		}
	}
	if len(c.tseq) > 0 {
		consider(c.tstart)
	}
	return best, found
}

// Drain returns the frames whose window has closed at the clock's current
// time, in a stable order (book-add, book-update, task-progress). Leftover
// books beyond MaxBooksPerFrame stay queued and a new window opens now.
func (c *Coalescer) Drain() []Envelope {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	var out []Envelope

	for _, topic := range []string{TopicBookAdd, TopicBookUpdate} {
		st := c.books[topic]
		if len(st.ids) == 0 || now.Before(st.start.Add(c.window)) {
			continue
		}
		n := min(len(st.ids), MaxBooksPerFrame)
		p := BooksPayload{Books: make([]json.RawMessage, 0, n)}
		for _, id := range st.ids[:n] {
			p.Books = append(p.Books, st.books[id])
			delete(st.books, id)
		}
		st.ids = append([]int64(nil), st.ids[n:]...)
		if len(st.ids) > 0 {
			st.start = now // backlog drains one frame per window
		} else {
			st.start = time.Time{}
		}
		if env, err := NewEnvelope(topic, p); err == nil {
			out = append(out, env)
		}
	}

	if len(c.tseq) > 0 && !now.Before(c.tstart.Add(c.window)) {
		ids := append([]string(nil), c.tseq...)
		sort.Strings(ids)
		for _, id := range ids {
			out = append(out, Envelope{Topic: TopicTaskProgress, Payload: c.tasks[id]})
		}
		c.tasks = map[string]json.RawMessage{}
		c.tseq = nil
		c.tstart = time.Time{}
	}
	return out
}
