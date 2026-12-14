package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type syncEvents struct {
	mu                      sync.Mutex
	added, updated, removed []int64
}

func (e *syncEvents) BooksAdded(_ context.Context, _ int64, ids ...int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.added = append(e.added, ids...)
}
func (e *syncEvents) BooksUpdated(_ context.Context, _ int64, ids ...int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.updated = append(e.updated, ids...)
}
func (e *syncEvents) BooksRemoved(_ context.Context, _ int64, ids ...int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.removed = append(e.removed, ids...)
}
func (e *syncEvents) CoverUpdated(context.Context, int64, int64, time.Time) {}

func (e *syncEvents) addedCopy() []int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]int64(nil), e.added...)
}

type syncLocker struct {
	busy     bool
	acquired int
	released int
}

func (l *syncLocker) TryLock(context.Context, int64) (func(), bool, error) {
	if l.busy {
		return nil, false, nil
	}
	l.acquired++
	return func() { l.released++ }, true, nil
}

type syncEnv struct {
	pool   *pgxpool.Pool
	libID  int64
	root   string
	sc     *scanner.Scanner
	events *syncEvents
	deps   jobs.Deps
}

func newSyncEnv(t *testing.T) *syncEnv {
	t.Helper()
	pool := postgres.TestPool(t)
	if _, err := pool.Exec(context.Background(), `TRUNCATE river_job RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	libID, root := semLibrary(t, pool, 0)
	resolver, err := pathx.New(root, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	ev := &syncEvents{}
	sc := &scanner.Scanner{
		Paths:      resolver,
		Books:      postgres.NewBookStore(pool),
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}),
		Events:     ev,
	}
	return &syncEnv{pool: pool, libID: libID, root: root, sc: sc, events: ev,
		deps: jobs.Deps{Pool: pool, Scanner: sc, Libraries: postgres.NewLibraryStore(pool)}}
}

func (e *syncEnv) writeBook(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.root, name), epubBytes(name), 0o644); err != nil {
		t.Fatal(err)
	}
}

func syncJob(libID int64, ch ...jobs.SyncChange) *river.Job[jobs.LibrarySyncArgs] {
	return &river.Job[jobs.LibrarySyncArgs]{JobRow: &rivertype.JobRow{},
		Args: jobs.LibrarySyncArgs{V: jobs.SyncArgsVersion, LibraryID: libID, Changes: ch}}
}

func created(p string) jobs.SyncChange { return jobs.SyncChange{Kind: jobs.SyncCreated, Path: p} }

func (e *syncEnv) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSyncSubmitMergesPendingJobs(t *testing.T) {
	e := newSyncEnv(t)
	ctx := context.Background()
	client, err := jobs.NewInsertClient(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	sub := jobs.NewSyncSubmitter(e.pool, client)
	tasksBefore := e.count(t, `SELECT count(*) FROM tasks`)

	if err := sub.Submit(ctx, e.libID, []jobs.SyncChange{created("a.epub"), created("b.epub")}); err != nil {
		t.Fatal(err)
	}
	if err := sub.Submit(ctx, e.libID, []jobs.SyncChange{
		{Kind: jobs.SyncDeleted, Path: "a.epub"}, created("c.epub"),
	}); err != nil {
		t.Fatal(err)
	}
	// Another library gets its own job.
	if err := sub.Submit(ctx, e.libID+1000, []jobs.SyncChange{created("z.epub")}); err != nil {
		t.Fatal(err)
	}

	if n := e.count(t, `SELECT count(*) FROM river_job WHERE kind = 'library_sync'`); n != 2 {
		t.Fatalf("jobs = %d, want 2 (one per library)", n)
	}
	var raw []byte
	if err := e.pool.QueryRow(ctx,
		`SELECT args FROM river_job WHERE kind = 'library_sync' AND (args->>'library_id')::bigint = $1`,
		e.libID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got jobs.LibrarySyncArgs
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := []jobs.SyncChange{
		{Kind: jobs.SyncDeleted, Path: "a.epub"}, // later change wins
		created("b.epub"),
		created("c.epub"),
	}
	if !reflect.DeepEqual(got.Changes, want) {
		t.Fatalf("merged = %+v, want %+v", got.Changes, want)
	}
	if n := e.count(t, `SELECT count(*) FROM tasks`); n != tasksBefore {
		t.Fatalf("tasks rows %d -> %d: LIBRARY_SYNC must not write one", tasksBefore, n)
	}
}

func TestSyncSubmitConcurrentIsOneJob(t *testing.T) {
	e := newSyncEnv(t)
	client, err := jobs.NewInsertClient(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	sub := jobs.NewSyncSubmitter(e.pool, client)
	var wg sync.WaitGroup
	for _, p := range []string{"1", "2", "3", "4", "5", "6"} {
		wg.Go(func() {
			if err := sub.Submit(context.Background(), e.libID, []jobs.SyncChange{created(p + ".epub")}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := e.count(t, `SELECT count(*) FROM river_job WHERE kind = 'library_sync'`); n != 1 {
		t.Fatalf("jobs = %d, want 1", n)
	}
	if n := e.count(t, `SELECT jsonb_array_length(args->'changes') FROM river_job WHERE kind = 'library_sync'`); n != 6 {
		t.Fatalf("merged changes = %d, want 6", n)
	}
}

func TestSyncMergeKeepsRenameInformation(t *testing.T) {
	ren := func(o, n string) jobs.SyncChange { return jobs.SyncChange{Kind: jobs.SyncRenamed, Path: n, OldPath: o} }
	mod := func(p string) jobs.SyncChange { return jobs.SyncChange{Kind: jobs.SyncModified, Path: p} }

	if got := jobs.MergeSyncChanges([]jobs.SyncChange{ren("a", "b")}, []jobs.SyncChange{mod("b")}); !reflect.DeepEqual(got, []jobs.SyncChange{ren("a", "b")}) {
		t.Fatalf("rename then modify = %+v", got)
	}
	if got := jobs.MergeSyncChanges([]jobs.SyncChange{ren("a", "b")}, []jobs.SyncChange{ren("b", "c")}); !reflect.DeepEqual(got, []jobs.SyncChange{ren("a", "c")}) {
		t.Fatalf("rename chain = %+v", got)
	}
	got := jobs.MergeSyncChanges([]jobs.SyncChange{ren("a", "b")}, []jobs.SyncChange{{Kind: jobs.SyncDeleted, Path: "b"}})
	want := []jobs.SyncChange{{Kind: jobs.SyncDeleted, Path: "b"}, {Kind: jobs.SyncDeleted, Path: "a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rename then delete = %+v, want %+v", got, want)
	}
}

func TestSyncWorkerRunsThroughRiverAndUpdatesStore(t *testing.T) {
	e := newSyncEnv(t)
	ctx := context.Background()
	e.writeBook(t, "Dune.epub")
	e.writeBook(t, "Emma.epub")
	lock := &syncLocker{}

	svc, err := jobs.New(jobs.Config{
		Pool: e.pool, Tasks: postgres.NewTaskStore(e.pool), Scanner: e.sc, Libraries: e.deps.Libraries,
		RegisterWorkers: func(w *river.Workers, d jobs.Deps) error {
			return jobs.RegisterLibrarySyncWorker(w, d, jobs.WithSyncLocker(lock))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tasksBefore := e.count(t, `SELECT count(*) FROM tasks`)
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = svc.Shutdown(c)
	})

	sub := jobs.NewSyncSubmitter(e.pool, svc.Client())
	if err := sub.Submit(ctx, e.libID, []jobs.SyncChange{created("Dune.epub"), created("Emma.epub")}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for semBooks(t, e.pool, e.libID) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("books = %d, want 2", semBooks(t, e.pool, e.libID))
		}
		time.Sleep(50 * time.Millisecond)
	}
	for e.count(t, `SELECT count(*) FROM river_job WHERE kind = 'library_sync' AND state = 'completed'`) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("job did not complete")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := e.count(t, `SELECT count(*) FROM tasks`); n != tasksBefore {
		t.Fatalf("tasks rows %d -> %d, want none written", tasksBefore, n)
	}
	if lock.acquired != 1 || lock.released != 1 {
		t.Fatalf("lock acquired/released = %d/%d, want 1/1", lock.acquired, lock.released)
	}
	if got := len(e.events.addedCopy()); got != 2 {
		t.Fatalf("book-add events = %d, want 2", got)
	}
}

func TestSyncWorkerEmitsPushEventsOncePerBook(t *testing.T) {
	e := newSyncEnv(t)
	e.writeBook(t, "A.epub")
	e.writeBook(t, "B.epub")
	w := jobs.NewLibrarySyncWorker(e.deps)

	// A duplicate path in the change set must not double-announce.
	if err := w.Work(context.Background(), syncJob(e.libID, created("A.epub"), created("B.epub"), created("A.epub"))); err != nil {
		t.Fatal(err)
	}
	added := e.events.addedCopy()
	if len(added) != 2 || added[0] == added[1] {
		t.Fatalf("added = %v, want two distinct books, once each", added)
	}
}

func TestSyncWorkerBusyLockSnoozes(t *testing.T) {
	e := newSyncEnv(t)
	e.writeBook(t, "A.epub")
	w := jobs.NewLibrarySyncWorker(e.deps, jobs.WithSyncLocker(&syncLocker{busy: true}))

	err := w.Work(context.Background(), syncJob(e.libID, created("A.epub")))
	var snooze *river.JobSnoozeError
	if !errors.As(err, &snooze) {
		t.Fatalf("err = %v, want JobSnooze", err)
	}
	if semBooks(t, e.pool, e.libID) != 0 {
		t.Fatal("busy library must not be touched")
	}
}

type panicReconciler struct{}

func (panicReconciler) ReconcileChanges(context.Context, *domain.Library, []scanner.FileChange) (scanner.Result, error) {
	panic("boom")
}

type errReconciler struct{ err error }

func (r errReconciler) ReconcileChanges(context.Context, *domain.Library, []scanner.FileChange) (scanner.Result, error) {
	return scanner.Result{}, r.err
}

func TestSyncWorkerPanicReleasesLock(t *testing.T) {
	e := newSyncEnv(t)
	lock := &syncLocker{}
	w := jobs.NewLibrarySyncWorker(e.deps, jobs.WithSyncLocker(lock), jobs.WithSyncReconciler(panicReconciler{}))

	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected the panic to propagate to River")
			}
		}()
		_ = w.Work(context.Background(), syncJob(e.libID, created("A.epub")))
	}()
	if lock.acquired != 1 || lock.released != 1 {
		t.Fatalf("lock acquired/released = %d/%d, want 1/1", lock.acquired, lock.released)
	}
}

func TestSyncWorkerErrorsAndMissingLibrary(t *testing.T) {
	e := newSyncEnv(t)
	lock := &syncLocker{}

	// Unreachable library: error so River retries; lock still released.
	w := jobs.NewLibrarySyncWorker(e.deps, jobs.WithSyncLocker(lock), jobs.WithSyncReconciler(errReconciler{scanner.ErrLibraryUnreachable}))
	if err := w.Work(context.Background(), syncJob(e.libID, created("A.epub"))); !errors.Is(err, scanner.ErrLibraryUnreachable) {
		t.Fatalf("err = %v, want ErrLibraryUnreachable", err)
	}
	if lock.released != 1 {
		t.Fatalf("released = %d, want 1", lock.released)
	}

	// Deleted library: completes without error and without reconciling.
	w = jobs.NewLibrarySyncWorker(e.deps, jobs.WithSyncReconciler(panicReconciler{}))
	if err := w.Work(context.Background(), syncJob(e.libID+987654, created("A.epub"))); err != nil {
		t.Fatalf("missing library: err = %v, want nil", err)
	}

	// Unknown args version is the standard non-retryable VersionError.
	j := syncJob(e.libID)
	j.Args.V = 99
	var ve *jobs.VersionError
	if err := w.Work(context.Background(), j); !errors.As(err, &ve) {
		t.Fatalf("err = %v, want VersionError", err)
	}
}
