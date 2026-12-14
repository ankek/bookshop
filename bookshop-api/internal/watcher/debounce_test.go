package watcher

import (
	"context"
	"io/fs"
	"reflect"
	"sync"
	"testing"
	"time"
)

type fakeFS struct {
	mu    sync.Mutex
	files map[string]FileStat
}

func newFakeFS() *fakeFS { return &fakeFS{files: map[string]FileStat{}} }

func (f *fakeFS) set(p string, size int64, mt time.Time) {
	f.mu.Lock()
	f.files[p] = FileStat{Size: size, ModTime: mt}
	f.mu.Unlock()
}
func (f *fakeFS) remove(p string) { f.mu.Lock(); delete(f.files, p); f.mu.Unlock() }
func (f *fakeFS) stat(p string) (FileStat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.files[p]
	if !ok {
		return FileStat{}, fs.ErrNotExist
	}
	return st, nil
}

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func newTestDeb(f *fakeFS) *Debouncer {
	return NewDebouncer(DebouncerConfig{Stat: f.stat})
}

func TestDebounceStableFileEmittedAfterTwoSeconds(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	f.set("a/b.epub", 100, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "a/b.epub"}, at(0))
	if got := d.Tick(at(1)); len(got) != 0 {
		t.Fatalf("t=1: want none, got %v", got)
	}
	got := d.Tick(at(2))
	want := []Change{{Kind: ChangeCreated, Path: "a/b.epub"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("t=2: got %v want %v", got, want)
	}
	if d.Pending() != 0 {
		t.Fatalf("pending = %d", d.Pending())
	}
}

func TestDebounceGrowingFileOver5s(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	f.set("big.pdf", 10, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "big.pdf"}, at(0))
	for s := 1; s <= 5; s++ {
		f.set("big.pdf", int64(10+s*10), t0) // grows every second
		if got := d.Tick(at(s)); len(got) != 0 {
			t.Fatalf("t=%d: emitted while growing: %v", s, got)
		}
	}
	// stops growing at t=5
	if got := d.Tick(at(6)); len(got) != 0 {
		t.Fatalf("t=6: %v", got)
	}
	got := d.Tick(at(7))
	if len(got) != 1 || got[0].Kind != ChangeCreated || got[0].Path != "big.pdf" {
		t.Fatalf("t=7: got %v", got)
	}
}

func TestDebounceMtimeChangeResetsStability(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	f.set("x.txt", 5, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "x.txt"}, at(0))
	d.Tick(at(1))
	f.set("x.txt", 5, at(1)) // same size, new mtime
	if got := d.Tick(at(2)); len(got) != 0 {
		t.Fatalf("t=2: %v", got)
	}
	if got := d.Tick(at(3)); len(got) != 0 {
		t.Fatalf("t=3: %v", got)
	}
	if got := d.Tick(at(4)); len(got) != 1 {
		t.Fatalf("t=4: %v", got)
	}
}

func TestDebounceTicksCloserThanGapDoNotCount(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	f.set("x", 1, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "x"}, at(0))
	for i := 1; i < 20; i++ { // 100 ms ticks up to 1.9 s
		now := t0.Add(time.Duration(i) * 100 * time.Millisecond)
		if got := d.Tick(now); len(got) != 0 {
			t.Fatalf("emitted at %v: %v", now.Sub(t0), got)
		}
	}
	if got := d.Tick(at(2)); len(got) != 1 {
		t.Fatalf("t=2: %v", got)
	}
}

func TestDebounceDeleteEmittedAfterGrace(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.Add(Change{Kind: ChangeDeleted, Path: "gone.epub"}, at(0))
	if got := d.Tick(at(1)); len(got) != 0 {
		t.Fatalf("t=1: %v", got)
	}
	got := d.Tick(at(2))
	want := []Change{{Kind: ChangeDeleted, Path: "gone.epub"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDebounceDeleteThenCreateSamePathWithin2s(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.Remember("Lib/Book.epub", 500)
	d.Add(Change{Kind: ChangeDeleted, Path: "Lib/Book.epub"}, at(0))
	f.set("Lib/Book.epub", 900, at(1)) // replaced with different content
	d.Add(Change{Kind: ChangeCreated, Path: "Lib/Book.epub"}, at(1))
	var all []Change
	for s := 1; s <= 6; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	want := []Change{{Kind: ChangeModified, Path: "Lib/Book.epub"}}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("got %v want %v", all, want)
	}
}

func TestDebounceDeleteThenCreateCaseOnlyPathDiffIsRename(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.Add(Change{Kind: ChangeDeleted, Path: "Lib/book.epub"}, at(0))
	f.set("Lib/Book.epub", 7, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "Lib/Book.epub"}, at(1))
	var all []Change
	for s := 1; s <= 6; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	want := []Change{{Kind: ChangeRenamed, Path: "Lib/Book.epub", OldPath: "Lib/book.epub"}}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("got %v want %v", all, want)
	}
}

func TestDebounceMoveBySizeAndBasenameIsRename(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.Remember("old/dir/Dune.epub", 1234)
	d.Add(Change{Kind: ChangeDeleted, Path: "old/dir/Dune.epub"}, at(0))
	f.set("new/Dune.epub", 1234, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "new/Dune.epub"}, at(1))
	var all []Change
	for s := 1; s <= 6; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	want := []Change{{Kind: ChangeRenamed, Path: "new/Dune.epub", OldPath: "old/dir/Dune.epub"}}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("got %v want %v", all, want)
	}
}

func TestDebounceCreateBeforeDeleteExpiresStillClaims(t *testing.T) {
	// create arrives while still growing (size unknown at arrival), delete is
	// claimed once the size settles, provided the deletion is still pooled.
	f := newFakeFS()
	d := NewDebouncer(DebouncerConfig{Stat: f.stat, DeleteGrace: 10 * time.Second})
	d.Remember("a/Z.pdf", 300)
	d.Add(Change{Kind: ChangeDeleted, Path: "a/Z.pdf"}, at(0))
	f.set("b/Z.pdf", 100, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "b/Z.pdf"}, at(0))
	f.set("b/Z.pdf", 300, t0)
	var all []Change
	for s := 1; s <= 5; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	want := []Change{{Kind: ChangeRenamed, Path: "b/Z.pdf", OldPath: "a/Z.pdf"}}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("got %v want %v", all, want)
	}
}

func TestDebounceUnmatchedCreateAndDeleteStaySeparate(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.Remember("a/one.epub", 10)
	d.Add(Change{Kind: ChangeDeleted, Path: "a/one.epub"}, at(0))
	f.set("a/two.epub", 20, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "a/two.epub"}, at(0))
	var all []Change
	for s := 1; s <= 4; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	want := []Change{
		{Kind: ChangeCreated, Path: "a/two.epub"},
		{Kind: ChangeDeleted, Path: "a/one.epub"},
	}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("got %v want %v", all, want)
	}
}

func TestDebounceCreatedThenDeletedBeforeSettlingEmitsNothingForIt(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	f.set("tmp.part", 1, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "tmp.part"}, at(0))
	f.remove("tmp.part")
	d.Add(Change{Kind: ChangeDeleted, Path: "tmp.part"}, at(1))
	var all []Change
	for s := 1; s <= 5; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	for _, c := range all {
		if c.Kind == ChangeCreated || c.Kind == ChangeModified {
			t.Fatalf("unexpected %v", c)
		}
	}
}

func TestDebounceVanishedWhilePendingBecomesDeletion(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	f.set("v.epub", 1, t0)
	d.Add(Change{Kind: ChangeModified, Path: "v.epub"}, at(0))
	f.remove("v.epub")
	var all []Change
	for s := 1; s <= 5; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	want := []Change{{Kind: ChangeDeleted, Path: "v.epub"}}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("got %v want %v", all, want)
	}
}

type fakeDebounceClock struct {
	mu  sync.Mutex
	now time.Time
	ch  chan time.Time
}

func (c *fakeDebounceClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fakeDebounceClock) NewTicker(time.Duration) (<-chan time.Time, func()) {
	return c.ch, func() {}
}
func (c *fakeDebounceClock) advance(s int) {
	c.mu.Lock()
	c.now = c.now.Add(time.Duration(s) * time.Second)
	n := c.now
	c.mu.Unlock()
	c.ch <- n
}

func TestDebounceRunEmitsBatches(t *testing.T) {
	f := newFakeFS()
	clk := &fakeDebounceClock{now: t0, ch: make(chan time.Time)}
	d := NewDebouncer(DebouncerConfig{Stat: f.stat, clock: clk})
	in := make(chan Change)
	out := make(chan []Change, 4)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { d.Run(ctx, in, out); close(done) }()

	f.set("r.epub", 1, t0)
	in <- Change{Kind: ChangeCreated, Path: "r.epub"}
	clk.advance(1)
	clk.advance(1)
	clk.advance(1) // unbuffered sends sync with the loop; this one proves tick 2 ran

	select {
	case b := <-out:
		if len(b) != 1 || b[0].Path != "r.epub" {
			t.Fatalf("batch %v", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no batch")
	}
	cancel()
	<-done
}

func runTicks(d *Debouncer, from, to int) []Change {
	var all []Change
	for s := from; s <= to; s++ {
		all = append(all, d.Tick(at(s))...)
	}
	return all
}

func TestDebounceRenameNewBasenameUniqueSizeMtimePairs(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.RememberFile("r/old-name.epub", 777, t0)
	d.Add(Change{Kind: ChangeDeleted, Path: "r/old-name.epub"}, at(0))
	f.set("r/new-name.epub", 777, t0.Add(300*time.Millisecond)) // same second
	d.Add(Change{Kind: ChangeCreated, Path: "r/new-name.epub"}, at(0))
	want := []Change{{Kind: ChangeRenamed, Path: "r/new-name.epub", OldPath: "r/old-name.epub"}}
	if got := runTicks(d, 1, 6); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if d.Pending() != 0 {
		t.Fatalf("pending = %d", d.Pending())
	}
}

func TestDebounceRenameNewBasenameAmbiguousCreationsNotPaired(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.RememberFile("r/old.epub", 50, t0)
	d.Add(Change{Kind: ChangeDeleted, Path: "r/old.epub"}, at(0))
	f.set("r/a.epub", 50, t0)
	f.set("r/b.epub", 50, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "r/a.epub"}, at(0))
	d.Add(Change{Kind: ChangeCreated, Path: "r/b.epub"}, at(0))
	want := []Change{
		{Kind: ChangeCreated, Path: "r/a.epub"},
		{Kind: ChangeCreated, Path: "r/b.epub"},
		{Kind: ChangeDeleted, Path: "r/old.epub"},
	}
	if got := runTicks(d, 1, 6); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDebounceRenameNewBasenameAmbiguousDeletionsNotPaired(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.RememberFile("r/x1.epub", 50, t0)
	d.RememberFile("r/x2.epub", 50, t0)
	d.Add(Change{Kind: ChangeDeleted, Path: "r/x1.epub"}, at(0))
	d.Add(Change{Kind: ChangeDeleted, Path: "r/x2.epub"}, at(0))
	f.set("r/y.epub", 50, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "r/y.epub"}, at(0))
	want := []Change{
		{Kind: ChangeCreated, Path: "r/y.epub"},
		{Kind: ChangeDeleted, Path: "r/x1.epub"},
		{Kind: ChangeDeleted, Path: "r/x2.epub"},
	}
	if got := runTicks(d, 1, 6); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDebounceRenameDifferentMtimeOrUnknownMtimeNotPaired(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.RememberFile("r/a.epub", 50, t0.Add(-time.Hour)) // different mtime
	d.Remember("r/b.epub", 60)                         // mtime unknown
	d.Add(Change{Kind: ChangeDeleted, Path: "r/a.epub"}, at(0))
	d.Add(Change{Kind: ChangeDeleted, Path: "r/b.epub"}, at(0))
	f.set("r/c.epub", 50, t0)
	f.set("r/d.epub", 60, time.Unix(0, 0))
	d.Add(Change{Kind: ChangeCreated, Path: "r/c.epub"}, at(0))
	d.Add(Change{Kind: ChangeCreated, Path: "r/d.epub"}, at(0))
	for _, c := range runTicks(d, 1, 6) {
		if c.Kind == ChangeRenamed {
			t.Fatalf("unexpected rename %v", c)
		}
	}
}

func TestDebounceSameBasenameWinsOverMtimeRule(t *testing.T) {
	f := newFakeFS()
	d := NewDebouncer(DebouncerConfig{Stat: f.stat, DeleteGrace: 10 * time.Second})
	// "old/Dune.epub" matches "new/Dune.epub" by (size, basename); "z/other.epub"
	// matches it by (size, mtime) only. The basename rule must win.
	d.RememberFile("old/Dune.epub", 40, t0.Add(-time.Hour))
	d.RememberFile("z/other.epub", 40, t0)
	d.Add(Change{Kind: ChangeDeleted, Path: "old/Dune.epub"}, at(0))
	d.Add(Change{Kind: ChangeDeleted, Path: "z/other.epub"}, at(0))
	f.set("new/Dune.epub", 40, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "new/Dune.epub"}, at(1))
	want := []Change{
		{Kind: ChangeRenamed, Path: "new/Dune.epub", OldPath: "old/Dune.epub"},
		{Kind: ChangeDeleted, Path: "z/other.epub"},
	}
	if got := runTicks(d, 1, 12); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDebounceMtimeRuleWindowExpiryTurnsIntoDelete(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.RememberFile("r/old.epub", 70, t0)
	d.Add(Change{Kind: ChangeDeleted, Path: "r/old.epub"}, at(0))
	// The matching create only appears long after the grace window.
	if got := d.Tick(at(2)); !reflect.DeepEqual(got, []Change{{Kind: ChangeDeleted, Path: "r/old.epub"}}) {
		t.Fatalf("t=2: %v", got)
	}
	f.set("r/new.epub", 70, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "r/new.epub"}, at(3))
	want := []Change{{Kind: ChangeCreated, Path: "r/new.epub"}}
	if got := runTicks(d, 4, 9); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDebounceMtimeRuleHoldsDeletionForLateCreate(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.RememberFile("r/old.epub", 70, t0)
	d.Add(Change{Kind: ChangeDeleted, Path: "r/old.epub"}, at(0))
	f.set("r/new.epub", 70, t0)
	d.Add(Change{Kind: ChangeCreated, Path: "r/new.epub"}, t0.Add(1500*time.Millisecond)) // inside the window, settles after it
	want := []Change{{Kind: ChangeRenamed, Path: "r/new.epub", OldPath: "r/old.epub"}}
	if got := runTicks(d, 1, 8); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
