package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// blockingWorker is a stand-in LIBRARY_SCAN worker: it marks the task RUNNING,
// signals started, then waits until its context is cancelled and finishes the
// task CANCELLED the way a real worker must (FinishCancelled).
type blockingWorker struct {
	river.WorkerDefaults[ScanArgs]
	proj    *Projection
	started chan struct{}
}

func (w *blockingWorker) Work(ctx context.Context, job *river.Job[ScanArgs]) error {
	if err := w.proj.Start(ctx, job.Args.TaskID); err != nil {
		return err
	}
	close(w.started)
	<-ctx.Done()
	if CancelRequested(ctx) {
		return FinishCancelled(ctx, w.proj, job, job.Args.TaskID)
	}
	return ctx.Err()
}

// svcNew builds a service with the blocking worker registered. An unregistered
// kind cannot be inserted, so even the "queued" tests register one; they just
// never Start the client.
func svcNew(t *testing.T) (*RiverService, *pgxpool.Pool, chan struct{}) {
	t.Helper()
	pool := postgres.TestPool(t)
	if _, err := pool.Exec(context.Background(), `TRUNCATE river_job RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	svc, err := New(Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool),
		RegisterWorkers: func(w *river.Workers, d Deps) error {
			return river.AddWorkerSafely(w, &blockingWorker{proj: d.Projection, started: started})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, c := context.WithTimeout(context.Background(), 15*time.Second)
		defer c()
		_ = svc.Shutdown(ctx)
	})
	return svc, pool, started
}

// svcLibrary creates a library so tasks.library_id satisfies its foreign key.
func svcLibrary(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	id, err := postgres.NewLibraryStore(pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: "Svc", Paths: []string{"."}, OrganizationMode: domain.ModeBookPerFile,
		AllowedFormats: []domain.FileType{domain.FileTypeEPUB}, FormatPriority: []domain.FileType{domain.FileTypeEPUB},
	})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	return id
}

func TestServiceStartShutdownClean(t *testing.T) {
	reconciled := false
	pool := postgres.TestPool(t)
	svc, err := New(Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool),
		RegisterWorkers: func(w *river.Workers, d Deps) error { // River refuses to start with no worker
			return river.AddWorkerSafely(w, &blockingWorker{proj: d.Projection, started: make(chan struct{})})
		},
		Reconcile: func(context.Context, Deps) error { reconciled = true; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	// Start with a context that is cancelled right after: must not stop River.
	sctx, cancel := context.WithCancel(context.Background())
	if err := svc.Start(sctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cancel()
	if !reconciled {
		t.Error("reconcile hook did not run before Start returned")
	}
	select {
	case <-svc.Client().Stopped():
		t.Fatal("client stopped when the Start ctx was cancelled")
	case <-time.After(300 * time.Millisecond):
	}
	ctx, c := context.WithTimeout(context.Background(), 10*time.Second)
	defer c()
	if err := svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := svc.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
}

func TestServiceReconcileFailureAbortsStart(t *testing.T) {
	pool := postgres.TestPool(t)
	boom := errors.New("boom")
	svc, err := New(Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool),
		Reconcile: func(context.Context, Deps) error { return boom },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("Start err = %v, want boom", err)
	}
	select {
	case <-svc.Client().Stopped():
		t.Fatal("client must not have started")
	default:
	}
}

func TestServiceSubmitSecondIsAlreadyRunning(t *testing.T) {
	svc, pool, _ := svcNew(t)
	ctx := context.Background()
	lib := svcLibrary(t, pool)

	task, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &lib, ScanArgs{V: ScanArgsVersion, LibraryID: lib})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if task.ID == "" || task.Status != domain.TaskQueued || task.Attempt != 1 || task.JobID == nil {
		t.Fatalf("task = %+v", task)
	}
	var args, queue string
	var maxAttempts int
	if err := pool.QueryRow(ctx, `SELECT args::text, queue, max_attempts FROM river_job WHERE id=$1`, *task.JobID).
		Scan(&args, &queue, &maxAttempts); err != nil {
		t.Fatal(err)
	}
	if maxAttempts != 3 || queue != QueueScan {
		t.Errorf("job max_attempts=%d queue=%s", maxAttempts, queue)
	}
	if !strings.Contains(args, task.ID) {
		t.Errorf("job args %s do not carry task id %s", args, task.ID)
	}

	_, err = svc.Submit(ctx, domain.TaskTypeLibraryScan, &lib, ScanArgs{V: ScanArgsVersion, LibraryID: lib})
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Submit err = %v, want ErrAlreadyRunning", err)
	}
	var jobsN int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM river_job`).Scan(&jobsN)
	if jobsN != 1 {
		t.Errorf("river jobs = %d, want 1 (rejected submit must leave no job)", jobsN)
	}
}

func TestServiceCancelQueuedJob(t *testing.T) {
	svc, pool, _ := svcNew(t) // client not started: the job stays 'available'
	ctx := context.Background()
	lib := svcLibrary(t, pool)
	task, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &lib, ScanArgs{V: ScanArgsVersion, LibraryID: lib})
	if err != nil {
		t.Fatal(err)
	}

	if !svc.Cancel(ctx, task.ID) {
		t.Fatal("Cancel returned false for a queued task")
	}
	got, err := postgres.NewTaskStore(pool).ByID(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskCancelled || got.FinishedAt == nil || got.Attempt != 1 {
		t.Fatalf("task = %+v, want CANCELLED attempt 1 finished", got)
	}
	var state string
	if err := pool.QueryRow(ctx, `SELECT state FROM river_job WHERE id=$1`, *got.JobID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != string(rivertype.JobStateCancelled) {
		t.Errorf("job state = %s, want cancelled", state)
	}
	if svc.Cancel(ctx, task.ID) {
		t.Error("second Cancel of a terminal task returned true")
	}
	if svc.Cancel(ctx, "no-such-task") {
		t.Error("Cancel of an unknown task returned true")
	}
	if _, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &lib, ScanArgs{V: ScanArgsVersion, LibraryID: lib}); err != nil {
		t.Fatalf("Submit after cancel (slot must be free): %v", err)
	}
}

func TestServiceCancelRunningJobIsCooperative(t *testing.T) {
	svc, pool, started := svcNew(t)
	ctx := context.Background()
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	lib := svcLibrary(t, pool)
	task, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &lib, ScanArgs{V: ScanArgsVersion, LibraryID: lib})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("worker did not start")
	}

	// An already-cancelled request context must not stop the cancel landing.
	rctx, cancel := context.WithCancel(ctx)
	cancel()
	if !svc.Cancel(rctx, task.ID) {
		t.Fatal("Cancel of a running task returned false")
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		got, err := postgres.NewTaskStore(pool).ByID(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status.Terminal() {
			if got.Status != domain.TaskCancelled || got.Attempt != 1 {
				t.Fatalf("task = %+v, want CANCELLED attempt 1", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task never became terminal: %+v", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestServiceConfig(t *testing.T) {
	if MaxAttempts != 3 {
		t.Errorf("MaxAttempts = %d, want 3 (A19)", MaxAttempts)
	}
	svc, _, _ := svcNew(t)
	cfg := svc.RiverConfig()
	if cfg.MaxAttempts != 3 || cfg.RescueStuckJobsAfter != 6*time.Hour {
		t.Errorf("client config attempts=%d rescue=%s", cfg.MaxAttempts, cfg.RescueStuckJobsAfter)
	}
	if cfg.JobTimeout != -1 {
		t.Errorf("JobTimeout = %s, want disabled (-1)", cfg.JobTimeout)
	}
	if q := cfg.Queues[QueueScan]; q.MaxWorkers != 1 {
		t.Errorf("scan queue MaxWorkers = %d, want 1", q.MaxWorkers)
	}
	if cfg.ErrorHandler == nil {
		t.Error("ErrorHandler not wired")
	}
}

func TestServiceDispatchVersion(t *testing.T) {
	var got int
	h := map[int]func(ScanArgs) error{1: func(a ScanArgs) error { got = a.V; return nil }}

	if err := DispatchVersion(ScanArgs{V: 1}, h); err != nil || got != 1 {
		t.Fatalf("v1: err=%v got=%d", err, got)
	}
	err := DispatchVersion(ScanArgs{V: 99}, h)
	var ve *VersionError
	if !errors.As(err, &ve) || ve.Version != 99 {
		t.Fatalf("v99 err = %v, want *VersionError{99}", err)
	}
	if want := "job version 99 not supported by this build"; err.Error() != want {
		t.Fatalf("message = %q, want %q", err.Error(), want)
	}
	if !isNonRetryable(err) || !isNonRetryable(NewOwnError(errors.New("x"))) || isNonRetryable(errors.New("transient")) {
		t.Error("isNonRetryable classification wrong")
	}
	boom := errors.New("handler failed")
	if err := DispatchVersion(ScanArgs{V: 1}, map[int]func(ScanArgs) error{1: func(ScanArgs) error { return boom }}); !errors.Is(err, boom) {
		t.Errorf("handler error not propagated: %v", err)
	}
}
