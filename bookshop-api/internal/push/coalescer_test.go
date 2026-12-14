package push

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}
func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	f.t = f.t.Add(d)
	f.mu.Unlock()
}

func bookRaw(id int64) json.RawMessage { return json.RawMessage(fmt.Sprintf(`{"id":%d}`, id)) }

func decodeIDs(t *testing.T, env Envelope) []int64 {
	t.Helper()
	var p struct {
		Books []struct {
			ID int64 `json:"id"`
		} `json:"books"`
	}
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, len(p.Books))
	for i, b := range p.Books {
		ids[i] = b.ID
	}
	return ids
}

func TestCoalescerWindowAndMerge(t *testing.T) {
	clk := newFakeClock()
	c := NewCoalescer(clk, 0)
	for _, id := range []int64{1, 2, 1, 3, 2} {
		if err := c.AddBook(TopicBookAdd, id, bookRaw(id)); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.Drain(); len(got) != 0 {
		t.Fatalf("frame before window closed: %d", len(got))
	}
	clk.Advance(499 * time.Millisecond)
	if got := c.Drain(); len(got) != 0 {
		t.Fatalf("frame at 499ms: %d", len(got))
	}
	if dl, ok := c.NextDeadline(); !ok || dl.Sub(clk.Now()) != time.Millisecond {
		t.Fatalf("deadline = %v %v", dl, ok)
	}
	clk.Advance(time.Millisecond)
	got := c.Drain()
	if len(got) != 1 || got[0].Topic != TopicBookAdd {
		t.Fatalf("frames = %+v", got)
	}
	if ids := decodeIDs(t, got[0]); fmt.Sprint(ids) != "[1 2 3]" {
		t.Fatalf("ids = %v", ids)
	}
	if c.Pending() {
		t.Fatal("still pending")
	}
}

func TestCoalescerTopicsIndependent(t *testing.T) {
	clk := newFakeClock()
	c := NewCoalescer(clk, 0)
	_ = c.AddBook(TopicBookAdd, 1, bookRaw(1))
	clk.Advance(300 * time.Millisecond)
	_ = c.AddBook(TopicBookUpdate, 2, bookRaw(2))
	clk.Advance(200 * time.Millisecond)
	got := c.Drain()
	if len(got) != 1 || got[0].Topic != TopicBookAdd {
		t.Fatalf("frames = %+v", got)
	}
	clk.Advance(300 * time.Millisecond)
	got = c.Drain()
	if len(got) != 1 || got[0].Topic != TopicBookUpdate {
		t.Fatalf("frames = %+v", got)
	}
}

func TestCoalescerRejectsNonBookTopic(t *testing.T) {
	c := NewCoalescer(newFakeClock(), 0)
	if err := c.AddBook(TopicLog, 1, bookRaw(1)); err == nil {
		t.Fatal("expected error")
	}
}

func TestCoalescerTaskProgressLastWins(t *testing.T) {
	clk := newFakeClock()
	c := NewCoalescer(clk, 0)
	c.AddTaskProgress("b", json.RawMessage(`{"task":"b","pct":10}`))
	c.AddTaskProgress("a", json.RawMessage(`{"task":"a","pct":1}`))
	c.AddTaskProgress("b", json.RawMessage(`{"task":"b","pct":90}`))
	clk.Advance(CoalesceWindow)
	got := c.Drain()
	if len(got) != 2 {
		t.Fatalf("frames = %d", len(got))
	}
	if string(got[0].Payload) != `{"task":"a","pct":1}` || string(got[1].Payload) != `{"task":"b","pct":90}` {
		t.Fatalf("payloads = %s / %s", got[0].Payload, got[1].Payload)
	}
	if got[0].Topic != TopicTaskProgress {
		t.Fatalf("topic = %s", got[0].Topic)
	}
	if c.Pending() {
		t.Fatal("still pending")
	}
}

func TestCoalescerCapAndRate(t *testing.T) {
	cases := []struct {
		name      string
		adds      int
		distinct  bool
		maxFrames int
	}{
		{"5000 distinct", 5000, true, 25},
		{"5000 same id", 5000, false, 1},
		{"exactly cap", MaxBooksPerFrame, true, 1},
		{"cap plus one", MaxBooksPerFrame + 1, true, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeClock()
			c := NewCoalescer(clk, 0)
			added := map[int64]bool{}
			for i := 0; i < tc.adds; i++ {
				id := int64(7)
				if tc.distinct {
					id = int64(i + 1)
				}
				added[id] = true
				if err := c.AddBook(TopicBookAdd, id, bookRaw(id)); err != nil {
					t.Fatal(err)
				}
			}
			got := map[int64]bool{}
			frames := 0
			perSecond := map[int64]int{}
			start := clk.Now()
			for step := 0; step < 200 && c.Pending(); step++ {
				clk.Advance(250 * time.Millisecond)
				for _, env := range c.Drain() {
					ids := decodeIDs(t, env)
					if len(ids) > MaxBooksPerFrame {
						t.Fatalf("frame has %d books", len(ids))
					}
					for _, id := range ids {
						if got[id] {
							t.Fatalf("id %d delivered twice", id)
						}
						got[id] = true
					}
					frames++
					perSecond[int64(clk.Now().Sub(start)/time.Second)]++
				}
			}
			if frames != tc.maxFrames {
				t.Fatalf("frames = %d, want %d", frames, tc.maxFrames)
			}
			for sec, n := range perSecond {
				if n > 2 {
					t.Fatalf("second %d had %d frames (>2/s)", sec, n)
				}
			}
			if len(got) != len(added) {
				t.Fatalf("union size %d != added %d", len(got), len(added))
			}
			for id := range added {
				if !got[id] {
					t.Fatalf("id %d lost", id)
				}
			}
		})
	}
}

func TestCoalescerConcurrentAdd(t *testing.T) {
	clk := newFakeClock()
	c := NewCoalescer(clk, 0)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 100 {
				id := int64(g*100 + i + 1)
				_ = c.AddBook(TopicBookUpdate, id, bookRaw(id))
			}
		}(g)
	}
	wg.Wait()
	seen := 0
	for c.Pending() {
		clk.Advance(CoalesceWindow)
		for _, env := range c.Drain() {
			seen += len(decodeIDs(t, env))
		}
	}
	if seen != 800 {
		t.Fatalf("seen = %d", seen)
	}
}

func TestCoalescerDropBooks(t *testing.T) {
	t.Run("add then drop yields no frame", func(t *testing.T) {
		clk := newFakeClock()
		c := NewCoalescer(clk, 0)
		_ = c.AddBook(TopicBookAdd, 1, bookRaw(1))
		_ = c.AddBook(TopicBookUpdate, 1, bookRaw(1))
		_ = c.AddBook(TopicBookAdd, 2, bookRaw(2))
		c.DropBooks(1)
		clk.Advance(CoalesceWindow)
		got := c.Drain()
		if len(got) != 1 || got[0].Topic != TopicBookAdd {
			t.Fatalf("frames = %+v, want only book-add for id 2", got)
		}
		if ids := decodeIDs(t, got[0]); len(ids) != 1 || ids[0] != 2 {
			t.Fatalf("ids = %v, want [2]", ids)
		}
	})
	t.Run("drop of the only entry leaves nothing pending", func(t *testing.T) {
		clk := newFakeClock()
		c := NewCoalescer(clk, 0)
		_ = c.AddBook(TopicBookAdd, 1, bookRaw(1))
		c.DropBooks(1)
		if c.Pending() {
			t.Fatal("pending after dropping the only book")
		}
		clk.Advance(CoalesceWindow)
		if got := c.Drain(); len(got) != 0 {
			t.Fatalf("frames = %d, want 0", len(got))
		}
	})
	t.Run("drop then add is delivered", func(t *testing.T) {
		clk := newFakeClock()
		c := NewCoalescer(clk, 0)
		_ = c.AddBook(TopicBookAdd, 1, bookRaw(1))
		c.DropBooks(1)
		_ = c.AddBook(TopicBookAdd, 1, bookRaw(1))
		clk.Advance(CoalesceWindow)
		got := c.Drain()
		if len(got) != 1 {
			t.Fatalf("frames = %d, want 1", len(got))
		}
		if ids := decodeIDs(t, got[0]); len(ids) != 1 || ids[0] != 1 {
			t.Fatalf("ids = %v, want [1]", ids)
		}
	})
}
