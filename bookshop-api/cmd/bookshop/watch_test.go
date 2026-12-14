package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

func TestToSyncChanges(t *testing.T) {
	got, err := toSyncChanges([]watcher.Change{
		{Kind: watcher.ChangeCreated, Path: "a.epub"},
		{Kind: watcher.ChangeModified, Path: "b.epub"},
		{Kind: watcher.ChangeDeleted, Path: "c.epub"},
		{Kind: watcher.ChangeRenamed, Path: "d.epub", OldPath: "e.epub"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []jobs.SyncChange{
		{Kind: jobs.SyncCreated, Path: "a.epub"},
		{Kind: jobs.SyncModified, Path: "b.epub"},
		{Kind: jobs.SyncDeleted, Path: "c.epub"},
		{Kind: jobs.SyncRenamed, Path: "d.epub", OldPath: "e.epub"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if _, err := toSyncChanges([]watcher.Change{{Kind: 99, Path: "x"}}); err == nil {
		t.Error("unknown kind must be an error")
	}
}

type fakeLatch struct {
	ids []int64
	err error
}

func (f *fakeLatch) FullScanSucceeded(id int64) error { f.ids = append(f.ids, id); return f.err }

func TestScanSucceededHook(t *testing.T) {
	t.Run("nil manager is a no-op", func(t *testing.T) {
		var ref atomic.Pointer[watcher.Manager]
		scanSucceededHook(&ref)(7) // must not panic
	})
	t.Run("clears the latch", func(t *testing.T) {
		f := &fakeLatch{}
		scanSucceededHookFor(func() latchClearer { return f })(7)
		if len(f.ids) != 1 || f.ids[0] != 7 {
			t.Errorf("ids = %v", f.ids)
		}
	})
	t.Run("error does not panic", func(t *testing.T) {
		f := &fakeLatch{err: errors.New("boom")}
		scanSucceededHookFor(func() latchClearer { return f })(1)
	})
	t.Run("late-bound real manager is picked up", func(t *testing.T) {
		g := &fakeGuard{}
		m, err := watcher.NewManager(watcher.ManagerConfig{
			Roots:        func(domain.Library) ([]string, error) { return nil, nil },
			KnownFiles:   func(context.Context, int64) (int, error) { return 0, nil },
			KnownUnder:   func(context.Context, int64, string) ([]string, error) { return nil, nil },
			NewInotify:   func(domain.Library) watcher.FallbackBackend { return nil },
			NewPoll:      func(domain.Library, time.Duration) (watcher.Backend, error) { return nil, errors.New("unused") },
			NewDebouncer: func(domain.Library) *watcher.Debouncer { return nil },
			Apply:        func(context.Context, int64, []watcher.Change) error { return nil },
			Guard:        g,
		})
		if err != nil {
			t.Fatal(err)
		}
		var ref atomic.Pointer[watcher.Manager]
		h := scanSucceededHook(&ref)
		h(1) // before Store: no-op
		if len(g.ids) != 0 {
			t.Fatalf("hook ran before the manager was stored: %v", g.ids)
		}
		ref.Store(m)
		h(9)
		if len(g.ids) != 1 || g.ids[0] != 9 {
			t.Errorf("guard latch clears = %v, want [9]", g.ids)
		}
	})
}

type fakeGuard struct{ ids []int64 }

func (g *fakeGuard) Evaluate(watcher.Window) (watcher.Decision, error) {
	return watcher.Decision{}, nil
}
func (g *fakeGuard) FullScanSucceeded(id int64) error { g.ids = append(g.ids, id); return nil }
func (g *fakeGuard) Health(int64) watcher.Health      { return watcher.Health{} }

func TestScanWorkerOptionsPassed(t *testing.T) {
	var ref atomic.Pointer[watcher.Manager]
	if got := scanWorkerOptions(&ref); len(got) != 1 || got[0] == nil {
		t.Fatalf("want exactly one non-nil scan option, got %d", len(got))
	}
}
