package watcher

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/pathx"
)

// pollFakeRow is one index row for the fake snapshot.
type pollFakeRow struct {
	path          string
	size, modUnix int64
	missing       bool
}

// pollFakeSnap serves rows in byte order, like the Postgres cursor.
type pollFakeSnap struct {
	rows []pollFakeRow
	i    int
}

func newPollFakeSnap(rows []pollFakeRow) *pollFakeSnap {
	r := append([]pollFakeRow(nil), rows...)
	sort.Slice(r, func(i, j int) bool { return r[i].path < r[j].path })
	return &pollFakeSnap{rows: r, i: -1}
}
func (s *pollFakeSnap) Next() bool      { s.i++; return s.i < len(s.rows) }
func (s *pollFakeSnap) SubPath() string { return s.rows[s.i].path }
func (s *pollFakeSnap) Size() int64     { return s.rows[s.i].size }
func (s *pollFakeSnap) ModUnix() int64  { return s.rows[s.i].modUnix }
func (s *pollFakeSnap) Missing() bool   { return s.rows[s.i].missing }
func (s *pollFakeSnap) Err() error      { return nil }
func (s *pollFakeSnap) Close() error    { return nil }

type pollFakeClock struct {
	mu      sync.Mutex
	tickers []*pollFakeTicker
	asked   chan time.Duration
}

type pollFakeTicker struct{ c chan time.Time }

func (t *pollFakeTicker) C() <-chan time.Time { return t.c }
func (t *pollFakeTicker) Stop()               {}

func newPollFakeClock() *pollFakeClock { return &pollFakeClock{asked: make(chan time.Duration, 4)} }

func (c *pollFakeClock) NewTicker(d time.Duration) PollTicker {
	t := &pollFakeTicker{c: make(chan time.Time)}
	c.mu.Lock()
	c.tickers = append(c.tickers, t)
	c.mu.Unlock()
	c.asked <- d
	return t
}

func (c *pollFakeClock) tick(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	tk := c.tickers[0]
	c.mu.Unlock()
	select {
	case tk.c <- time.Now():
	case <-time.After(5 * time.Second):
		t.Fatal("poll loop did not accept tick")
	}
}

type pollEnv struct {
	dir   string
	res   *pathx.Resolver
	rows  []pollFakeRow
	rowMu sync.Mutex
}

func newPollEnv(t *testing.T) *pollEnv {
	t.Helper()
	dir := t.TempDir()
	res, err := pathx.New(dir, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	return &pollEnv{dir: res.RootPath(pathx.RootLibrary), res: res}
}

func (e *pollEnv) write(t *testing.T, sub, content string, mod int64) {
	t.Helper()
	p := filepath.Join(e.dir, sub)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, time.Unix(mod, 0), time.Unix(mod, 0)); err != nil {
		t.Fatal(err)
	}
}

func (e *pollEnv) opener(ctx context.Context, _ int64) (PollSnapshot, error) {
	e.rowMu.Lock()
	defer e.rowMu.Unlock()
	return newPollFakeSnap(e.rows), nil
}

func (e *pollEnv) backend(t *testing.T, clock PollClock) *PollBackend {
	t.Helper()
	b, err := NewPollBackend(PollConfig{
		LibraryID: 1, Resolver: e.res, Snapshots: e.opener,
		Interval: 60 * time.Second, Clock: clock,
		OnError: func(err error) { t.Errorf("unexpected poll error: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPollBackendImplementsBackend(t *testing.T) {
	var _ Backend = (*PollBackend)(nil)
	b, _ := NewPollBackend(PollConfig{Resolver: &pathx.Resolver{}, Snapshots: func(context.Context, int64) (PollSnapshot, error) { return nil, nil }, Interval: time.Minute})
	if b.Mechanism() != MechanismPoll {
		t.Fatalf("Mechanism = %q", b.Mechanism())
	}
}

func TestNewPollBackendValidation(t *testing.T) {
	e := newPollEnv(t)
	cases := map[string]PollConfig{
		"no resolver": {Snapshots: e.opener, Interval: time.Minute},
		"no snapshot": {Resolver: e.res, Interval: time.Minute},
		"too fast":    {Resolver: e.res, Snapshots: e.opener, Interval: 59 * time.Second},
	}
	for name, cfg := range cases {
		if _, err := NewPollBackend(cfg); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestPollOnceStabilityAcrossTwoPolls(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	e.write(t, "lib/new.epub", "aaa", 1000)
	e.write(t, "lib/same.epub", "bb", 1000)
	e.write(t, "lib/grow.epub", "cccc", 2000)
	e.write(t, "lib/notes.txt", "ignored", 1000)
	e.write(t, "lib/.hidden.epub", "ignored", 1000)
	e.rows = []pollFakeRow{
		{path: "lib/same.epub", size: 2, modUnix: 1000},
		{path: "lib/grow.epub", size: 1, modUnix: 1000},
		{path: "lib/gone.epub", size: 5, modUnix: 1000},
		{path: "lib/flagged.epub", size: 5, modUnix: 1000, missing: true},
	}
	b := e.backend(t, newPollFakeClock())
	roots := []string{"lib"}

	got, err := b.pollOnce(ctx, roots)
	if err != nil || len(got) != 0 {
		t.Fatalf("first poll = %v, %v; want primed, no changes (A21)", got, err)
	}
	got, err = b.pollOnce(ctx, roots)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Kind: ChangeDeleted, Path: "lib/gone.epub"},
		{Kind: ChangeModified, Path: "lib/grow.epub"},
		{Kind: ChangeCreated, Path: "lib/new.epub"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("second poll = %v, want %v", got, want)
	}
	// Already reported and index has not caught up: not re-emitted.
	got, _ = b.pollOnce(ctx, roots)
	if len(got) != 0 {
		t.Fatalf("third poll re-emitted %v", got)
	}
}

func TestPollOnceChangingFileIsNotStable(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	b := e.backend(t, newPollFakeClock())
	roots := []string{"lib"}
	e.write(t, "lib/copying.epub", "1", 1000)
	_, _ = b.pollOnce(ctx, roots)
	e.write(t, "lib/copying.epub", "12", 1000) // still being written
	if got, _ := b.pollOnce(ctx, roots); len(got) != 0 {
		t.Fatalf("changed between polls reported: %v", got)
	}
	got, _ := b.pollOnce(ctx, roots)
	if len(got) != 1 || got[0].Kind != ChangeCreated {
		t.Fatalf("after settling = %v, want one Created", got)
	}
}

func TestPollOnceByteOrderMergeWithNestedDirs(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	// Bare-name order (a, a-b.epub, a.epub) differs from full-path byte order
	// (a-b.epub, a.epub, a/x.epub); a mismatch would misreport these.
	e.write(t, "a-b.epub", "1", 1)
	e.write(t, "a.epub", "1", 1)
	e.write(t, "a/x.epub", "1", 1)
	e.rows = []pollFakeRow{
		{path: "a-b.epub", size: 1, modUnix: 1},
		{path: "a.epub", size: 1, modUnix: 1},
		{path: "a/x.epub", size: 1, modUnix: 1},
	}
	b := e.backend(t, newPollFakeClock())
	_, _ = b.pollOnce(ctx, []string{"."})
	if got, err := b.pollOnce(ctx, []string{"."}); err != nil || len(got) != 0 {
		t.Fatalf("in-sync library reported %v, %v", got, err)
	}
}

func TestPollOnceMultipleAndNestedRoots(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	e.write(t, "a/1.epub", "1", 1)
	e.write(t, "a-b/2.epub", "1", 1)
	e.write(t, "a/deep/3.epub", "1", 1)
	// "outside" is indexed but under no root: ignored, not deleted.
	e.rows = []pollFakeRow{{path: "outside/9.epub", size: 1, modUnix: 1}}
	b := e.backend(t, newPollFakeClock())
	roots := []string{"a", "a-b", "a/deep"} // a/deep nested in a
	_, _ = b.pollOnce(ctx, roots)
	got, err := b.pollOnce(ctx, roots)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range got {
		if c.Kind != ChangeCreated {
			t.Errorf("unexpected %v", c)
		}
		paths = append(paths, c.Path)
	}
	want := []string{"a-b/2.epub", "a/1.epub", "a/deep/3.epub"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}

func TestPollOnceUnreadableRootReportsNothing(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	e.write(t, "lib/x.epub", "1", 1)
	e.rows = []pollFakeRow{{path: "lib/x.epub", size: 1, modUnix: 1}}
	b := e.backend(t, newPollFakeClock())
	_, _ = b.pollOnce(ctx, []string{"lib"})
	if err := os.RemoveAll(filepath.Join(e.dir, "lib")); err != nil {
		t.Fatal(err)
	}
	// Vanished root (unmounted disk) must be an error, never "everything deleted".
	if got, err := b.pollOnce(ctx, []string{"lib"}); err == nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want error and no changes", got, err)
	}
}

func TestPollOnceRootEscapeRejected(t *testing.T) {
	e := newPollEnv(t)
	b := e.backend(t, newPollFakeClock())
	if _, err := b.pollOnce(context.Background(), []string{"../outside"}); err == nil {
		t.Fatal("want confinement error")
	}
}

// Drives the real loop with a fake clock at the 60 s interval.
func TestPollBackendLoopWithFakeClock(t *testing.T) {
	e := newPollEnv(t)
	e.write(t, "lib/new.epub", "1", 1000)
	clock := newPollFakeClock()
	b := e.backend(t, clock)

	ch, err := b.Start([]string{"lib"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if d := <-clock.asked; d != 60*time.Second {
		t.Fatalf("ticker interval = %s, want 60s", d)
	}
	if _, err := b.Start([]string{"lib"}); err == nil {
		t.Fatal("second Start should fail")
	}

	// Priming poll ran at Start: nothing yet, even after real time passes.
	select {
	case c := <-ch:
		t.Fatalf("change before second poll: %v", c)
	case <-time.After(50 * time.Millisecond):
	}

	clock.tick(t) // 60 s later: second observation, now stable
	select {
	case c := <-ch:
		if c.Kind != ChangeCreated || c.Path != "lib/new.epub" {
			t.Fatalf("change = %+v", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no change after second poll")
	}

	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("unexpected change after Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("channel not closed by Close")
	}
}
