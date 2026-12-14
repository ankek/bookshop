package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

type fakeBackend struct {
	mech     string
	startErr error
	ch       chan Change
	fb       chan *FallbackError
	mu       sync.Mutex
	closed   bool
	started  bool
	roots    []string
}

func newFakeBackend(mech string) *fakeBackend {
	return &fakeBackend{mech: mech, ch: make(chan Change, 256), fb: make(chan *FallbackError, 1)}
}

func (f *fakeBackend) Mechanism() string               { return f.mech }
func (f *fakeBackend) Fallback() <-chan *FallbackError { return f.fb }
func (f *fakeBackend) Start(r []string) (<-chan Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.started, f.roots = true, r
	return f.ch, nil
}
func (f *fakeBackend) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		if f.started {
			close(f.ch)
		}
	}
	return nil
}
func (f *fakeBackend) isClosed() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.closed }
func (f *fakeBackend) isStarted() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started
}

// die simulates a runtime inotify failure: fallback value, then channel closes.
func (f *fakeBackend) die(reason string) {
	f.fb <- &FallbackError{Reason: reason}
	f.mu.Lock()
	f.closed = true
	close(f.ch)
	f.mu.Unlock()
}

type fakeGate struct {
	mu    sync.Mutex
	admit bool
	regs  map[int64]bool
}

func (g *fakeGate) Register(id int64, _ PendingResetter) {
	g.mu.Lock()
	g.regs[id] = true
	g.mu.Unlock()
}
func (g *fakeGate) Unregister(id int64) { g.mu.Lock(); delete(g.regs, id); g.mu.Unlock() }
func (g *fakeGate) Admit(int64) bool    { g.mu.Lock(); defer g.mu.Unlock(); return g.admit }
func (g *fakeGate) set(v bool)          { g.mu.Lock(); g.admit = v; g.mu.Unlock() }

type fakeLocker struct {
	mu       sync.Mutex
	busy     bool
	tries    int
	released int
}

func (l *fakeLocker) TryLock(context.Context, int64) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tries++
	if l.busy {
		return nil, false, nil
	}
	return func() { l.mu.Lock(); l.released++; l.mu.Unlock() }, true, nil
}
func (l *fakeLocker) setBusy(v bool) { l.mu.Lock(); l.busy = v; l.mu.Unlock() }
func (l *fakeLocker) counts() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tries, l.released
}

type applied struct {
	lib     int64
	changes []Change
}

type mgrEnv struct {
	t       *testing.T
	m       *Manager
	gate    *fakeGate
	lock    *fakeLocker
	known   int
	grace   time.Duration
	gap     time.Duration
	applies chan applied

	mu       sync.Mutex
	inotify  map[int64][]*fakeBackend
	poll     map[int64][]*fakeBackend
	inotifyN int
	pollIv   map[int64]time.Duration
	health   []LibraryHealth
	healthID []int64
	libs     []domain.Library
	errs     []error
	mkInot   func(lib domain.Library) *fakeBackend
}

func newMgrEnv(t *testing.T, libs ...domain.Library) *mgrEnv {
	t.Helper()
	e := &mgrEnv{t: t, libs: libs, known: 100, grace: 15 * time.Millisecond, gap: 5 * time.Millisecond, applies: make(chan applied, 16),
		gate: &fakeGate{admit: true, regs: map[int64]bool{}}, lock: &fakeLocker{},
		inotify: map[int64][]*fakeBackend{}, poll: map[int64][]*fakeBackend{}, pollIv: map[int64]time.Duration{}}
	root := t.TempDir()
	m, err := NewManager(ManagerConfig{
		Libraries: func(context.Context) ([]domain.Library, error) { return e.libs, nil },
		Roots: func(l domain.Library) ([]string, error) {
			if len(l.Paths) == 0 {
				return nil, errors.New("no paths")
			}
			dir := root + "/" + l.Paths[0].Path
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
			return []string{dir}, nil
		},
		KnownFiles: func(context.Context, int64) (int, error) { return e.known, nil },
		KnownUnder: func(context.Context, int64, string) ([]string, error) { return nil, nil },
		NewInotify: func(l domain.Library) FallbackBackend {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.inotifyN++
			b := newFakeBackend(MechanismInotify)
			if e.mkInot != nil {
				b = e.mkInot(l)
			}
			e.inotify[l.ID] = append(e.inotify[l.ID], b)
			return b
		},
		NewPoll: func(l domain.Library, iv time.Duration) (Backend, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			b := newFakeBackend(MechanismPoll)
			e.poll[l.ID] = append(e.poll[l.ID], b)
			e.pollIv[l.ID] = iv
			return b, nil
		},
		NewDebouncer: func(domain.Library) *Debouncer {
			return NewDebouncer(DebouncerConfig{
				Stat:      func(string) (FileStat, error) { return FileStat{Size: 1, ModTime: time.Unix(1, 0)}, nil },
				StableFor: 15 * time.Millisecond, MinCheckGap: e.gap, DeleteGrace: e.grace,
			})
		},
		Gate:   e.gate,
		Locker: e.lock,
		Apply: func(_ context.Context, id int64, c []Change) error {
			e.applies <- applied{id, c}
			return nil
		},
		Sink: func(id int64, h LibraryHealth) {
			e.mu.Lock()
			e.health, e.healthID = append(e.health, h), append(e.healthID, id)
			e.mu.Unlock()
		},
		OnError: func(_ int64, err error) { e.mu.Lock(); e.errs = append(e.errs, err); e.mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	e.m = m
	t.Cleanup(m.Stop)
	return e
}

func lib(id int64, watch bool, mode domain.WatchMode, path string) domain.Library {
	return domain.Library{ID: id, Name: fmt.Sprint("lib", id), Watch: watch, WatchMode: mode,
		PollIntervalSeconds: 120, Paths: []domain.LibraryPath{{ID: id, LibraryID: id, Path: path}}}
}

func (e *mgrEnv) inot(id int64, i int) *fakeBackend {
	e.mu.Lock()
	defer e.mu.Unlock()
	if i >= len(e.inotify[id]) {
		return nil
	}
	return e.inotify[id][i]
}
func (e *mgrEnv) pol(id int64, i int) *fakeBackend {
	e.mu.Lock()
	defer e.mu.Unlock()
	if i >= len(e.poll[id]) {
		return nil
	}
	return e.poll[id][i]
}
func (e *mgrEnv) sinkHealth() []LibraryHealth {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]LibraryHealth(nil), e.health...)
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (e *mgrEnv) waitApply() applied {
	e.t.Helper()
	select {
	case a := <-e.applies:
		return a
	case <-time.After(3 * time.Second):
		e.t.Fatal("no Apply")
		return applied{}
	}
}

func (e *mgrEnv) noApply() {
	e.t.Helper()
	select {
	case a := <-e.applies:
		e.t.Fatalf("unexpected Apply %+v", a)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestManagerBootStartsOnlyWatchedLibraries(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"), lib(2, false, domain.WatchModeAuto, "b"),
		lib(3, true, domain.WatchModePoll, "c"))
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.inot(1, 0) == nil || !e.inot(1, 0).isStarted() {
		t.Fatal("lib 1 inotify not started")
	}
	if e.inot(2, 0) != nil || e.pol(2, 0) != nil {
		t.Fatal("lib 2 (watch=false) started")
	}
	if e.pol(3, 0) == nil || e.inot(3, 0) != nil {
		t.Fatal("lib 3 should be poll only")
	}
	if h := e.m.Health(1); !h.Enabled || h.Mechanism != MechanismInotify || h.Mode != "AUTO" || !h.Reachable || h.FallbackReason != "" {
		t.Fatalf("lib1 health %+v", h)
	}
	if h := e.m.Health(2); h.Enabled || h.Mechanism != MechanismOff {
		t.Fatalf("lib2 health %+v", h)
	}
	if h := e.m.Health(3); !h.Enabled || h.Mechanism != MechanismPoll || h.Mode != "POLL" || h.FallbackReason != "" {
		t.Fatalf("lib3 health %+v", h)
	}
	if e.pollIv[3] != 120*time.Second {
		t.Fatalf("interval %v", e.pollIv[3])
	}
}

func TestManagerLifecycleCreateUpdateDeletePathChange(t *testing.T) {
	e := newMgrEnv(t)
	l := lib(1, true, domain.WatchModeAuto, "a")
	if err := e.m.Sync(l); err != nil { // create
		t.Fatal(err)
	}
	first := e.inot(1, 0)
	if !first.isStarted() {
		t.Fatal("not started")
	}
	if err := e.m.Sync(l); err != nil || e.inot(1, 1) != nil { // no-op update
		t.Fatalf("no-op sync restarted: %v", err)
	}
	l2 := l
	l2.Paths = []domain.LibraryPath{{ID: 1, LibraryID: 1, Path: "moved"}}
	if err := e.m.Sync(l2); err != nil { // path change
		t.Fatal(err)
	}
	if !first.isClosed() || e.inot(1, 1) == nil || !e.inot(1, 1).isStarted() {
		t.Fatal("path change must restart on the new root")
	}
	l3 := l2
	l3.WatchMode, l3.PollIntervalSeconds = domain.WatchModePoll, 600 // mode change
	if err := e.m.Sync(l3); err != nil {
		t.Fatal(err)
	}
	if !e.inot(1, 1).isClosed() || e.pol(1, 0) == nil || e.pollIv[1] != 600*time.Second {
		t.Fatal("mode change must restart as poll")
	}
	l4 := l3
	l4.Watch = false // update: watch off
	if err := e.m.Sync(l4); err != nil {
		t.Fatal(err)
	}
	if !e.pol(1, 0).isClosed() {
		t.Fatal("watch=false must stop")
	}
	if h := e.m.Health(1); h.Enabled || h.Mechanism != MechanismOff {
		t.Fatalf("health %+v", h)
	}
	if err := e.m.Sync(l); err != nil { // watch back on
		t.Fatal(err)
	}
	cur := e.inot(1, 2)
	if cur == nil || !cur.isStarted() {
		t.Fatal("re-enable must start")
	}
	e.m.Remove(1) // delete
	if !cur.isClosed() {
		t.Fatal("delete must stop")
	}
	e.gate.mu.Lock()
	n := len(e.gate.regs)
	e.gate.mu.Unlock()
	if n != 0 {
		t.Fatal("gate registration leaked")
	}
}

func TestManagerInotifyStartFailureFallsBackOnlyThatLibrary(t *testing.T) {
	e := newMgrEnv(t)
	e.mkInot = func(l domain.Library) *fakeBackend {
		b := newFakeBackend(MechanismInotify)
		if l.ID == 1 {
			b.startErr = &FallbackError{Reason: ReasonInotifyLimit}
		}
		return b
	}
	for _, l := range []domain.Library{lib(1, true, domain.WatchModeAuto, "a"), lib(2, true, domain.WatchModeAuto, "b")} {
		if err := e.m.Sync(l); err != nil {
			t.Fatal(err)
		}
	}
	h1, h2 := e.m.Health(1), e.m.Health(2)
	if h1.Mechanism != MechanismPoll || h1.FallbackReason != ReasonInotifyLimit || !h1.Enabled || !h1.Reachable {
		t.Fatalf("lib1 %+v", h1)
	}
	if h2.Mechanism != MechanismInotify || h2.FallbackReason != "" {
		t.Fatalf("lib2 %+v", h2)
	}
	if e.pol(1, 0) == nil || !e.pol(1, 0).isStarted() || e.pol(2, 0) != nil {
		t.Fatal("only lib1 should poll")
	}
}

func TestManagerRuntimeFailureFallsBackToPoll(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"), lib(2, true, domain.WatchModeAuto, "b"))
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).die(ReasonUnsupportedFS)
	eventually(t, "lib1 poll", func() bool { p := e.pol(1, 0); return p != nil && p.isStarted() })
	eventually(t, "health", func() bool {
		h := e.m.Health(1)
		return h.Mechanism == MechanismPoll && h.FallbackReason == ReasonUnsupportedFS
	})
	if h := e.m.Health(2); h.Mechanism != MechanismInotify || e.pol(2, 0) != nil {
		t.Fatalf("lib2 affected: %+v", h)
	}
	// Changes now flow from the poll backend.
	e.pol(1, 0).ch <- Change{Kind: ChangeCreated, Path: "x/new.epub"}
	a := e.waitApply()
	if a.lib != 1 || len(a.changes) != 1 || a.changes[0].Path != "x/new.epub" {
		t.Fatalf("apply %+v", a)
	}
	var saw bool
	for _, h := range e.sinkHealth() {
		if h.Mechanism == MechanismPoll && h.FallbackReason == ReasonUnsupportedFS {
			saw = true
		}
	}
	if !saw {
		t.Fatal("sink never saw the fallback transition")
	}
}

func TestManagerForcedPollNeverTriesInotify(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModePoll, "a"))
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	n := e.inotifyN
	e.mu.Unlock()
	if n != 0 {
		t.Fatalf("inotify factory called %d times", n)
	}
	if h := e.m.Health(1); h.Mechanism != MechanismPoll || h.FallbackReason != "" || h.Mode != "POLL" {
		t.Fatalf("%+v", h)
	}
}

func TestManagerSettledBatchPassesGuardThenApply(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/b.epub"}
	a := e.waitApply()
	if a.lib != 1 || len(a.changes) != 1 || a.changes[0].Kind != ChangeCreated || a.changes[0].Path != "a/b.epub" {
		t.Fatalf("apply %+v", a)
	}
	eventually(t, "lock released", func() bool { tr, rel := e.lock.counts(); return tr >= 1 && rel == tr })
}

func TestManagerMassDeletionDroppedByGuard(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.grace, e.gap = 50*time.Millisecond, 400*time.Millisecond // one tick sees all 60 deletions
	// Wire the Guard sink through the Manager the way production does.
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: fmt.Sprintf("a/f%02d.epub", i)}
	}
	e.noApply()
	eventually(t, "latched health", func() bool {
		h := e.m.Health(1)
		return !h.Reachable && h.FallbackReason == ReasonMassDisappearance
	})
	var saw bool
	for _, h := range e.sinkHealth() {
		if !h.Reachable && h.FallbackReason == ReasonMassDisappearance {
			saw = true
		}
	}
	if !saw {
		t.Fatal("sink missed the guard transition")
	}
	// Still latched: even a harmless change is refused until a full scan.
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/ok.epub"}
	e.noApply()
	time.Sleep(e.gap + 200*time.Millisecond) // let its window reach the latched guard
	e.noApply()
	if err := e.m.FullScanSucceeded(1); err != nil {
		t.Fatal(err)
	}
	if h := e.m.Health(1); !h.Reachable || h.FallbackReason != "" {
		t.Fatalf("after scan %+v", h)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/ok2.epub"}
	if a := e.waitApply(); a.changes[0].Path != "a/ok2.epub" {
		t.Fatalf("%+v", a)
	}
}

func TestManagerEventsDuringHeldLockAreDropped(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Gate refuses (a scan holds the lock in this process): never reaches Apply.
	e.gate.set(false)
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/one.epub"}
	e.noApply()
	e.gate.set(true)

	// Lock taken (by another process) between admit and apply: window dropped.
	e.lock.setBusy(true)
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/two.epub"}
	eventually(t, "TryLock attempted", func() bool { tr, _ := e.lock.counts(); return tr > 0 })
	e.noApply()
	e.lock.setBusy(false)
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/three.epub"}
	if a := e.waitApply(); len(a.changes) != 1 || a.changes[0].Path != "a/three.epub" {
		t.Fatalf("%+v", a)
	}
}

func TestManagerSuppressedChangesNeverReachApply(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.m.cfg.Suppressor = denyPath{"a/mine.epub"}
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/mine.epub"}
	e.noApply()
}

type denyPath struct{ p string }

func (d denyPath) Allow(_ int64, c Change) bool { return c.Path != d.p }

func TestManagerStopLeavesNoGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"), lib(2, true, domain.WatchModePoll, "b"))
	e.m.cfg.LoadKnown = func(ctx context.Context, _ int64, remember func(string, int64, time.Time)) error {
		remember("a/x.epub", 5, time.Time{})
		<-ctx.Done()
		return ctx.Err()
	}
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/x.epub"}
	e.m.Stop()
	if !e.inot(1, 0).isClosed() || !e.pol(2, 0).isClosed() {
		t.Fatal("backends not closed")
	}
	eventually(t, "goroutines to exit", func() bool { return runtime.NumGoroutine() <= before })
	if err := e.m.Sync(lib(3, true, domain.WatchModeAuto, "c")); err == nil {
		t.Fatal("Sync after Stop must fail")
	}
}

func TestManagerRootsErrorReportsWatcherError(t *testing.T) {
	e := newMgrEnv(t)
	bad := lib(1, true, domain.WatchModeAuto, "a")
	bad.Paths = nil
	if err := e.m.Sync(bad); err == nil {
		t.Fatal("want error")
	}
	if h := e.m.Health(1); !h.Enabled || h.Mechanism != MechanismOff || h.FallbackReason != ReasonWatcherError {
		t.Fatalf("%+v", h)
	}
}

// knownTree is a fake index: KnownUnder matches on "/" boundaries.
func knownTree(files []string, err error) func(context.Context, int64, string) ([]string, error) {
	return func(_ context.Context, _ int64, prefix string) ([]string, error) {
		if err != nil {
			return nil, err
		}
		var out []string
		for _, f := range files {
			if len(f) > len(prefix)+1 && f[:len(prefix)+1] == prefix+"/" {
				out = append(out, f)
			}
		}
		return out, nil
	}
}

func treeFiles(dir string, n int) []string {
	var fs []string
	for i := range n {
		fs = append(fs, fmt.Sprintf("%s/f%03d.epub", dir, i))
	}
	return fs
}

func TestManagerDirectoryDeletionMassDroppedByGuard(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.known = 200
	e.m.cfg.KnownUnder = knownTree(treeFiles("Inbox/Sub", 60), nil)
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Inbox/Sub"}
	e.noApply()
	eventually(t, "latch", func() bool {
		h := e.m.Health(1)
		return !h.Reachable && h.FallbackReason == ReasonMassDisappearance
	})
}

func TestManagerSmallDirectoryDeletionAppliesFileLevel(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.known = 200
	e.m.cfg.KnownUnder = knownTree(treeFiles("Inbox/Sub", 5), nil)
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Inbox/Sub"}
	a := e.waitApply()
	if len(a.changes) != 5 {
		t.Fatalf("want 5 changes, got %+v", a.changes)
	}
	for _, c := range a.changes {
		if c.Kind != ChangeDeleted || c.Path == "Inbox/Sub" {
			t.Fatalf("bad change %+v", c)
		}
	}
}

func TestManagerDirectoryExpansionRespectsSlashBoundary(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.known = 200
	e.m.cfg.KnownUnder = knownTree(treeFiles("Inbox/Subway", 60), nil)
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Inbox/Sub"}
	a := e.waitApply()
	if len(a.changes) != 1 || a.changes[0].Path != "Inbox/Sub" {
		t.Fatalf("sibling must not expand: %+v", a.changes)
	}
}

func TestManagerKnownUnderErrorDropsBatch(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.m.cfg.KnownUnder = knownTree(nil, errors.New("db down"))
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Inbox/Sub"}
	e.noApply()
	eventually(t, "OnError", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.errs) > 0 })
	eventually(t, "lock released", func() bool { tr, rel := e.lock.counts(); return tr >= 1 && rel == tr })
}

func TestNewManagerRejectsNilKnownUnder(t *testing.T) {
	e := newMgrEnv(t)
	cfg := e.m.cfg
	cfg.KnownUnder = nil
	if _, err := NewManager(cfg); err == nil {
		t.Fatal("NewManager must reject a nil KnownUnder")
	}
}

// A small library whose only directory is deleted: expansion yields every
// known file, so the zero-files rule latches although 8 < MassMinFiles.
func TestManagerSmallLibraryDirectoryDeletionLatches(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.known = 8
	e.m.cfg.KnownUnder = knownTree(treeFiles("Shelf", 8), nil)
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Shelf"}
	e.noApply()
	eventually(t, "latch", func() bool {
		h := e.m.Health(1)
		return !h.Reachable && h.FallbackReason == ReasonMassDisappearance
	})
}

// knownAmong fakes the index: of the asked sub-paths, only those in indexed.
func knownAmong(indexed ...string) func(context.Context, int64, []string) ([]string, error) {
	return func(_ context.Context, _ int64, paths []string) ([]string, error) {
		var out []string
		for _, p := range paths {
			for _, k := range indexed {
				if p == k {
					out = append(out, p)
				}
			}
		}
		return out, nil
	}
}

// The write-check probe the API drops into a library folder (and removes at
// once) reaches the Manager as a Deleted change for an unindexed path. In a
// library of one or two books it must neither latch the Guard nor keep the
// dropped file out of Apply.
func TestManagerStrayUnindexedDeleteDoesNotLatchSmallLibrary(t *testing.T) {
	for _, known := range []int{1, 2} {
		t.Run(fmt.Sprint(known, " known"), func(t *testing.T) {
			e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
			e.known = known
			e.m.cfg.KnownAmong = knownAmong("a/old.epub")
			if err := e.m.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			// Fed back to back so all land in one window; as many strays as known
			// files, the count at which the zero-files rule used to trip.
			for i := range known {
				e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: fmt.Sprintf("a/.bookshop-write-check-%d", i)}
			}
			e.inot(1, 0).ch <- Change{Kind: ChangeCreated, Path: "a/new.epub"}
			// The strays and the drop may settle in separate windows; either way
			// every window must apply, and the guard must never latch.
			var seen []Change
			for created := false; !created; {
				a := e.waitApply()
				seen = append(seen, a.changes...)
				for _, c := range a.changes {
					if c.Kind == ChangeCreated && c.Path == "a/new.epub" {
						created = true
					}
				}
				if h := e.m.Health(1); !h.Reachable || h.FallbackReason != "" {
					t.Fatalf("health %+v after applying %+v, want reachable and not latched", h, seen)
				}
			}
		})
	}
}

// Constitution I still holds: deleting the last indexed file latches.
func TestManagerLastIndexedFileDeleteStillLatches(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.known = 1
	e.m.cfg.KnownAmong = knownAmong("a/only.epub")
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "a/only.epub"}
	e.noApply()
	eventually(t, "latch", func() bool {
		h := e.m.Health(1)
		return !h.Reachable && h.FallbackReason == ReasonMassDisappearance
	})
}

// A stray delete beside the last indexed file's deletion does not unlatch it.
func TestManagerLastIndexedFileDeleteWithStrayStillLatches(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.known = 1
	e.m.cfg.KnownAmong = knownAmong("a/only.epub")
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "a/.bookshop-write-check-9"}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "a/only.epub"}
	e.noApply()
	eventually(t, "latch", func() bool { return !e.m.Health(1).Reachable })
}

func TestManagerKnownAmongErrorDropsBatch(t *testing.T) {
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.m.cfg.KnownAmong = func(context.Context, int64, []string) ([]string, error) { return nil, errors.New("db down") }
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "a/x.epub"}
	e.noApply()
	eventually(t, "OnError", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.errs) > 0 })
}

func TestSignatureIncludesScanArchives(t *testing.T) {
	a := lib(1, true, domain.WatchModePoll, "a")
	b := a
	b.ScanArchives = true
	if signature(a, []string{"a"}) == signature(b, []string{"a"}) {
		t.Fatal("flipping scanArchives must change the watch signature so Sync rebuilds the poll backend")
	}
}
