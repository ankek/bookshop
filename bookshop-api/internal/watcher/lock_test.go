package watcher_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// Compile-time: the lock satisfies the jobs-side interface.
var _ jobs.LibraryLocker = (*watcher.LibraryLock)(nil)

func TestLibraryLockContendsAcrossInstances(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	a, b := watcher.NewLibraryLock(pool), watcher.NewLibraryLock(pool) // two "processes"

	rel, ok, err := a.TryLock(ctx, 9001)
	if err != nil || !ok {
		t.Fatalf("a.TryLock = ok %v err %v", ok, err)
	}
	if !a.IsLocked(9001) || b.IsLocked(9001) {
		t.Fatal("IsLocked must be local to the holder")
	}
	if _, ok, err := a.TryLock(ctx, 9001); err != nil || ok {
		t.Fatalf("same-instance relock = ok %v err %v, want busy", ok, err)
	}
	if _, ok, err := b.TryLock(ctx, 9001); err != nil || ok {
		t.Fatalf("other-process lock = ok %v err %v, want busy", ok, err)
	}
	if held, err := b.IsLockedAnywhere(ctx, 9001); err != nil || !held {
		t.Fatalf("IsLockedAnywhere = %v %v, want true", held, err)
	}
	// A different library is independent.
	rel2, ok, err := b.TryLock(ctx, 9002)
	if err != nil || !ok {
		t.Fatalf("other library: ok %v err %v", ok, err)
	}
	rel2()

	rel()
	rel() // idempotent
	if a.IsLocked(9001) {
		t.Fatal("still locked after release")
	}
	rel3, ok, err := b.TryLock(ctx, 9001)
	if err != nil || !ok {
		t.Fatalf("lock after release: ok %v err %v", ok, err)
	}
	rel3()
	if held, _ := b.IsLockedAnywhere(ctx, 9001); held {
		t.Fatal("IsLockedAnywhere true after release")
	}
}

func TestLibraryLockReleaseReturnsCleanConnection(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	l, other := watcher.NewLibraryLock(pool), watcher.NewLibraryLock(pool)
	// Many cycles through the pool must never leak a session-held lock.
	for i := range 20 {
		rel, ok, err := l.TryLock(ctx, 9010)
		if err != nil || !ok {
			t.Fatalf("cycle %d: ok %v err %v", i, ok, err)
		}
		rel()
	}
	rel, ok, err := other.TryLock(ctx, 9010)
	if err != nil || !ok {
		t.Fatalf("lock leaked: ok %v err %v", ok, err)
	}
	rel()
}

func TestEventsDuringScanAreDiscardedAndPendingCleared(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	lock := watcher.NewLibraryLock(pool)
	gate := watcher.NewEventGate(lock)

	var mu sync.Mutex
	files := map[string]watcher.FileStat{}
	deb := watcher.NewDebouncer(watcher.DebouncerConfig{Stat: func(p string) (watcher.FileStat, error) {
		mu.Lock()
		defer mu.Unlock()
		if st, ok := files[p]; ok {
			return st, nil
		}
		return watcher.FileStat{}, errors.New("gone")
	}})
	const lib = int64(9020)
	gate.Register(lib, deb)

	now := time.Now()
	feed := func(p string) bool {
		if !gate.Admit(lib) {
			return false
		}
		mu.Lock()
		files[p] = watcher.FileStat{Size: 10, ModTime: now}
		mu.Unlock()
		deb.Add(watcher.Change{Kind: watcher.ChangeCreated, Path: p}, now)
		return true
	}

	// Before the scan: events are held.
	if !feed("a.epub") || !feed("b.epub") {
		t.Fatal("events before scan must be admitted")
	}
	if deb.Pending() != 2 {
		t.Fatalf("pending = %d, want 2", deb.Pending())
	}

	release, ok, err := lock.TryLock(ctx, lib)
	if err != nil || !ok {
		t.Fatalf("TryLock: ok %v err %v", ok, err)
	}
	if deb.Pending() != 0 {
		t.Fatalf("pending after lock = %d, want cleared", deb.Pending())
	}
	if feed("c.epub") || feed("d.epub") {
		t.Fatal("events during scan must be discarded")
	}
	if deb.Pending() != 0 || gate.Dropped(lib) != 2 {
		t.Fatalf("pending %d dropped %d, want 0 and 2", deb.Pending(), gate.Dropped(lib))
	}
	release()

	if !feed("e.epub") {
		t.Fatal("events after the scan must be admitted again")
	}
	if deb.Pending() != 1 {
		t.Fatalf("pending after scan = %d, want 1", deb.Pending())
	}
}

// scanFixture builds a ScanWorker over a real library row and task.
func scanFixture(t *testing.T, sc *scanner.Scanner, lk jobs.LibraryLocker) (*jobs.LibraryScanWorker, *river.Job[jobs.ScanArgs], int64) {
	t.Helper()
	pool := postgres.TestPool(t)
	ctx := context.Background()
	libs := postgres.NewLibraryStore(pool)
	id, err := libs.Create(ctx, postgres.CreateLibraryParams{
		Name: "Lock", Paths: []string{"books"}, OrganizationMode: domain.ModeAutoDetect,
		AllowedFormats: []domain.FileType{domain.FileTypePDF}, FormatPriority: []domain.FileType{domain.FileTypePDF},
	})
	if err != nil {
		t.Fatal(err)
	}
	tasks := postgres.NewTaskStore(pool)
	taskID := "lock-task-" + time.Now().Format("150405.000000")
	if err := tasks.Create(ctx, taskID, domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatal(err)
	}
	w := jobs.NewLibraryScanWorker(jobs.Deps{
		Pool: pool, Tasks: tasks, Scanner: sc, Libraries: libs,
		Projection: jobs.NewProjection(pool, tasks, nil),
	}, jobs.WithLibraryLocker(lk))
	job := &river.Job[jobs.ScanArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   jobs.ScanArgs{V: 1, TaskID: taskID, LibraryID: id},
	}
	return w, job, id
}

func TestScanWorkerHoldsLockAndReleasesOnPanic(t *testing.T) {
	pool := postgres.TestPool(t)
	lock := watcher.NewLibraryLock(pool)
	// A zero Scanner panics on its first dereference: the worst-case exit.
	w, job, id := scanFixture(t, &scanner.Scanner{}, lock)

	var heldDuring bool
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected the scanner to panic")
			}
		}()
		_ = w.Work(context.Background(), job)
	}()
	_ = heldDuring
	if lock.IsLocked(id) {
		t.Fatal("lock still held after panic")
	}
	other := watcher.NewLibraryLock(pool)
	rel, ok, err := other.TryLock(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("advisory lock leaked after panic: ok %v err %v", ok, err)
	}
	rel()
}

func TestScanWorkerSnoozesWhenLibraryBusyAndReleasesOnError(t *testing.T) {
	pool := postgres.TestPool(t)
	lock := watcher.NewLibraryLock(pool)
	w, job, id := scanFixture(t, &scanner.Scanner{}, lock)

	// Another process holds the library: the job snoozes, nothing runs.
	other := watcher.NewLibraryLock(pool)
	rel, ok, err := other.TryLock(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("setup lock: ok %v err %v", ok, err)
	}
	err = w.Work(context.Background(), job)
	var snooze *river.JobSnoozeError
	if !errors.As(err, &snooze) {
		t.Fatalf("busy library: err = %v, want snooze", err)
	}
	rel()

	// Error path: cancelled context makes the scan setup fail; lock must go.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = w.Work(ctx, job)
	if lock.IsLocked(id) {
		t.Fatal("lock still held after error return")
	}
}
