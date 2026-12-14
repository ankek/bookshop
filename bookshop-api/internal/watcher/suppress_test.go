package watcher

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSuppressTimer struct {
	at time.Duration
	f  func()
}

func (*fakeSuppressTimer) Stop() bool { return true }

type fakeSuppressClock struct {
	mu     sync.Mutex
	now    time.Duration
	timers []*fakeSuppressTimer
}

func (c *fakeSuppressClock) AfterFunc(d time.Duration, f func()) SuppressTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeSuppressTimer{at: c.now + d, f: f}
	c.timers = append(c.timers, t)
	return t
}

func (c *fakeSuppressClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now += d
	var due []func()
	rest := c.timers[:0]
	for _, t := range c.timers {
		if t.at <= c.now {
			due = append(due, t.f)
		} else {
			rest = append(rest, t)
		}
	}
	c.timers = rest
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
}

// deliver mimics the Manager: a job is enqueued only for allowed changes.
func deliver(s *Suppressor, jobs *atomic.Int32, lib int64, c Change) {
	if s.Allow(lib, c) {
		jobs.Add(1)
	}
}

func TestSuppressJobCounter(t *testing.T) {
	clk := &fakeSuppressClock{}
	s := NewSuppressorWithClock(clk, SuppressDrain)
	var jobs atomic.Int32
	mod := func(p string) Change { return Change{Kind: ChangeModified, Path: p} }

	err := s.Suppress(1, []string{"Author/Book.epub"}, func() error {
		deliver(s, &jobs, 1, mod("Author/Book.epub"))  // suppressed
		deliver(s, &jobs, 1, mod("author/book.EPUB"))  // case-insensitive
		deliver(s, &jobs, 1, mod("Author/Other.epub")) // other path
		deliver(s, &jobs, 2, mod("Author/Book.epub"))  // other library
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := jobs.Load(); got != 2 {
		t.Fatalf("during fn: jobs=%d want 2", got)
	}

	clk.Advance(299 * time.Millisecond)
	deliver(s, &jobs, 1, mod("Author/Book.epub"))
	if got := jobs.Load(); got != 2 {
		t.Fatalf("inside drain: jobs=%d want 2", got)
	}

	clk.Advance(time.Millisecond)
	deliver(s, &jobs, 1, mod("Author/Book.epub"))
	if got := jobs.Load(); got != 3 {
		t.Fatalf("after drain: jobs=%d want 3", got)
	}
}

func TestSuppressRenameDirAndNormalization(t *testing.T) {
	clk := &fakeSuppressClock{}
	s := NewSuppressorWithClock(clk, SuppressDrain)
	_ = s.Suppress(1, []string{"./Inbox/Sub/", "Old.epub"}, func() error { return nil })

	for _, c := range []Change{
		{Kind: ChangeCreated, Path: "Inbox/Sub/a.epub"},
		{Kind: ChangeRenamed, Path: "New.epub", OldPath: "old.epub"},
	} {
		if s.Allow(1, c) {
			t.Errorf("%+v should be suppressed", c)
		}
	}
	for _, c := range []Change{
		{Kind: ChangeCreated, Path: "Inbox/Subway/a.epub"},
		{Kind: ChangeCreated, Path: "Inbox/a.epub"},
	} {
		if !s.Allow(1, c) {
			t.Errorf("%+v should be allowed", c)
		}
	}
	clk.Advance(SuppressDrain)
	if !s.Allow(1, Change{Kind: ChangeCreated, Path: "Inbox/Sub/a.epub"}) {
		t.Error("should be allowed after drain")
	}
}

func TestSuppressNestedOverlapping(t *testing.T) {
	clk := &fakeSuppressClock{}
	s := NewSuppressorWithClock(clk, SuppressDrain)
	c := Change{Kind: ChangeModified, Path: "a.epub"}

	_ = s.Suppress(1, []string{"a.epub"}, func() error {
		_ = s.Suppress(1, []string{"a.epub", "b.epub"}, func() error { return nil })
		clk.Advance(SuppressDrain) // inner released; outer still holds a.epub
		if s.Allow(1, c) {
			t.Error("outer suppression must survive inner release")
		}
		if !s.Allow(1, Change{Kind: ChangeModified, Path: "b.epub"}) {
			t.Error("b.epub released with the inner call")
		}
		return nil
	})
	if s.Allow(1, c) {
		t.Error("drain window after outer fn")
	}
	clk.Advance(SuppressDrain)
	if !s.Allow(1, c) {
		t.Error("fully released")
	}
	if len(s.refs) != 0 {
		t.Errorf("refs leaked: %v", s.refs)
	}
}

func TestSuppressErrorAndPanicStillDrain(t *testing.T) {
	clk := &fakeSuppressClock{}
	s := NewSuppressorWithClock(clk, SuppressDrain)
	boom := errors.New("boom")
	if err := s.Suppress(1, []string{"x"}, func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err=%v", err)
	}
	clk.Advance(SuppressDrain)
	func() {
		defer func() { _ = recover() }()
		_ = s.Suppress(1, []string{"y"}, func() error { panic("x") })
	}()
	clk.Advance(SuppressDrain)
	if len(s.refs) != 0 {
		t.Errorf("refs leaked: %v", s.refs)
	}
}

func TestSuppressConcurrent(t *testing.T) {
	s := NewSuppressorWithClock(&fakeSuppressClock{}, SuppressDrain)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_ = s.Suppress(1, []string{"a"}, func() error { s.Allow(1, Change{Path: "a"}); return nil })
		})
	}
	wg.Wait()
}
