package jobs_test

// T007 (TDD red): job semantics that the River-backed jobs.Service must keep.
//
//   - a second LIBRARY_SCAN while one is active -> jobs.ErrAlreadyRunning
//   - Cancel of a RUNNING job and of a job waiting for retry -> CANCELLED,
//     with no further attempts afterwards
//   - an args version this build does not know -> task FAILED
//     "job version N not supported by this build", scan body never executed
//   - the task row and the job's completion cannot diverge: a process killed
//     between a book commit and the task update leaves, after restart, a
//     terminal task consistent with the books (never COMPLETED with missing
//     books, never stuck RUNNING/QUEUED)
//
// Wiring is shared with T006: newCrashService (crash_child_test.go) is the
// single place the green step adapts. Fixtures (epubBytes, syncBuf,
// crashChild) come from crash_test.go. The reconciler tests live in
// reconcile_test.go and use the helpers defined here.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	semWait      = 60 * time.Second
	semPoll      = 50 * time.Millisecond
	semQuiet     = 3 * time.Second // "no further attempts" observation window
	envSemChild  = "BOOKSHOP_SEM_CHILD"
	envSemKillAt = "BOOKSHOP_SEM_KILL_AT_BOOKS"
)

// ---- shared helpers (also used by reconcile_test.go) ----

// semLibrary writes n minimal EPUBs under a fresh root and registers a
// BOOK_PER_FILE library over it.
func semLibrary(t *testing.T, pool *pgxpool.Pool, n int) (libID int64, root string) {
	t.Helper()
	root = t.TempDir()
	for i := range n {
		dir := filepath.Join(root, fmt.Sprintf("d%02d", i/100))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("book-%04d.epub", i)),
			epubBytes(fmt.Sprintf("Sem Book %04d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	libID, err := postgres.NewLibraryStore(pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name:             "Semantics",
		Paths:            []string{"."},
		OrganizationMode: domain.ModeBookPerFile,
		AllowedFormats:   []domain.FileType{domain.FileTypeEPUB},
		FormatPriority:   []domain.FileType{domain.FileTypeEPUB},
	})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	return libID, root
}

// semStart builds the service through the shared wiring helper and starts it.
// Start failing is fatal, so while the package is a stub every test that gets
// this far fails with "jobs: not implemented".
func semStart(t *testing.T, pool *pgxpool.Pool, root string) jobs.Service {
	t.Helper()
	svc, err := newCrashService(pool, root)
	if err != nil {
		t.Fatalf("build service: %v", err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = svc.Shutdown(ctx)
	})
	return svc
}

func semTask(t *testing.T, pool *pgxpool.Pool, id string) *domain.Task {
	t.Helper()
	task, err := postgres.NewTaskStore(pool).ByID(context.Background(), id)
	if err != nil {
		t.Fatalf("task %s: %v", id, err)
	}
	return task
}

// semWaitTask polls until cond holds for the task row.
func semWaitTask(t *testing.T, pool *pgxpool.Pool, id, what string, cond func(*domain.Task) bool) *domain.Task {
	t.Helper()
	deadline := time.Now().Add(semWait)
	var last *domain.Task
	for time.Now().Before(deadline) {
		task, err := postgres.NewTaskStore(pool).ByID(context.Background(), id)
		if err == nil {
			last = task
			if cond(task) {
				return task
			}
		}
		time.Sleep(semPoll)
	}
	if last == nil {
		t.Fatalf("timed out waiting for %s: task %s never readable", what, id)
	}
	t.Fatalf("timed out waiting for %s: status=%s attempt=%d processed=%d", what, last.Status, last.Attempt, last.Progress.Processed)
	return nil
}

func semBooks(t *testing.T, pool *pgxpool.Pool, libID int64) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM books WHERE library_id = $1`, libID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// semInject puts a LIBRARY_SCAN job with the given RAW args into River and the
// matching tasks row (via the store's CreateTx), atomically. It is the single
// injection point for jobs the public Submit cannot produce (unknown version,
// a retryable job). prepare, if non-nil, may adjust the inserted river_job in
// the same transaction. The job is inserted scheduled an hour out so no worker
// can pick it up before prepare runs; pass scheduled=false for an immediately
// available job.
func semInject(t *testing.T, pool *pgxpool.Pool, args jobs.ScanArgs, scheduled bool, prepare func(ctx context.Context, tx pgx.Tx, jobID int64) error) (taskID string) {
	t.Helper()
	ctx := context.Background()
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{}) // insert-only
	if err != nil {
		t.Fatalf("river insert client: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	opts := &river.InsertOpts{MaxAttempts: 3}
	if scheduled {
		opts.ScheduledAt = time.Now().Add(time.Hour)
	}
	res, err := client.InsertTx(ctx, tx, args, opts)
	if err != nil {
		t.Fatalf("insert river job: %v", err)
	}
	if prepare != nil {
		if err := prepare(ctx, tx, res.Job.ID); err != nil {
			t.Fatalf("prepare river job: %v", err)
		}
	}
	lib := args.LibraryID
	if err := postgres.NewTaskStore(pool).CreateTx(ctx, tx, args.TaskID,
		domain.TaskTypeLibraryScan, &lib, res.Job.ID); err != nil {
		t.Fatalf("create task row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return args.TaskID
}

// ---- tests ----

func TestSemanticsSecondScanWhileActiveIsRejected(t *testing.T) {
	pool := postgres.TestPool(t)
	libID, root := semLibrary(t, pool, 1500)
	svc := semStart(t, pool, root)
	ctx := context.Background()

	args := jobs.ScanArgs{V: jobs.ScanArgsVersion, LibraryID: libID}
	first, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &libID, args)
	if err != nil {
		t.Fatalf("first Submit: %v", err)
	}
	// While the first is still queued or running, a second must be refused.
	_, err = svc.Submit(ctx, domain.TaskTypeLibraryScan, &libID, args)
	if !errors.Is(err, jobs.ErrAlreadyRunning) {
		t.Fatalf("second Submit err = %v, want errors.Is jobs.ErrAlreadyRunning", err)
	}
	svc.Cancel(ctx, first.ID) // do not leave a long scan running
}

func TestSemanticsCancelRunningJob(t *testing.T) {
	pool := postgres.TestPool(t)
	libID, root := semLibrary(t, pool, 1500)
	svc := semStart(t, pool, root)
	ctx := context.Background()

	task, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &libID,
		jobs.ScanArgs{V: jobs.ScanArgsVersion, LibraryID: libID})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	semWaitTask(t, pool, task.ID, "RUNNING with progress", func(x *domain.Task) bool {
		return x.Status == domain.TaskRunning && x.Progress.Processed > 0
	})

	if !svc.Cancel(ctx, task.ID) {
		t.Fatal("Cancel of a RUNNING task reported not found")
	}
	cancelled := semWaitTask(t, pool, task.ID, "CANCELLED", func(x *domain.Task) bool {
		return x.Status.Terminal()
	})
	if cancelled.Status != domain.TaskCancelled {
		t.Fatalf("status = %s, want CANCELLED", cancelled.Status)
	}
	semAssertNoFurtherAttempts(t, pool, task.ID, cancelled.Attempt)
}

func TestSemanticsCancelRetryableJob(t *testing.T) {
	pool := postgres.TestPool(t)
	libID, root := semLibrary(t, pool, 3)
	svc := semStart(t, pool, root)
	ctx := context.Background()

	// A job that died once and now waits for its retry: river state
	// 'retryable', scheduled far in the future; task row mid-run.
	taskID := "00000000-0000-4000-8000-0000000000a1"
	semInject(t, pool,
		jobs.ScanArgs{V: jobs.ScanArgsVersion, TaskID: taskID, LibraryID: libID}, true,
		func(ctx context.Context, tx pgx.Tx, jobID int64) error {
			_, err := tx.Exec(ctx,
				`UPDATE river_job SET state = 'retryable', attempt = 1,
				        scheduled_at = now() + interval '1 hour' WHERE id = $1`, jobID)
			return err
		})
	if err := postgres.NewTaskStore(pool).Start(ctx, taskID); err != nil {
		t.Fatalf("mark task RUNNING: %v", err)
	}

	svc.Cancel(ctx, taskID) // the bool is not asserted for a not-running job
	cancelled := semWaitTask(t, pool, taskID, "CANCELLED", func(x *domain.Task) bool {
		return x.Status.Terminal()
	})
	if cancelled.Status != domain.TaskCancelled {
		t.Fatalf("status = %s, want CANCELLED", cancelled.Status)
	}
	semAssertNoFurtherAttempts(t, pool, taskID, cancelled.Attempt)
	if n := semBooks(t, pool, libID); n != 0 {
		t.Errorf("books = %d, want 0 (cancelled job must not run)", n)
	}
}

// semAssertNoFurtherAttempts watches the task for a bounded time: it must stay
// CANCELLED and its attempt counter must not move.
func semAssertNoFurtherAttempts(t *testing.T, pool *pgxpool.Pool, id string, attempt int) {
	t.Helper()
	deadline := time.Now().Add(semQuiet)
	for time.Now().Before(deadline) {
		got := semTask(t, pool, id)
		if got.Status != domain.TaskCancelled || got.Attempt != attempt {
			t.Fatalf("after cancel: status=%s attempt=%d, want CANCELLED attempt=%d (no further attempts)",
				got.Status, got.Attempt, attempt)
		}
		time.Sleep(semPoll)
	}
}

func TestSemanticsUnknownArgsVersionFailsTask(t *testing.T) {
	pool := postgres.TestPool(t)
	libID, root := semLibrary(t, pool, 5)
	svc := semStart(t, pool, root)
	_ = svc

	const badVersion = 999
	taskID := "00000000-0000-4000-8000-0000000000b1"
	semInject(t, pool,
		jobs.ScanArgs{V: badVersion, TaskID: taskID, LibraryID: libID}, false, nil)

	failed := semWaitTask(t, pool, taskID, "FAILED", func(x *domain.Task) bool {
		return x.Status.Terminal()
	})
	if failed.Status != domain.TaskFailed {
		t.Fatalf("status = %s, want FAILED", failed.Status)
	}
	want := fmt.Sprintf("job version %d not supported by this build", badVersion)
	if failed.Error == nil || *failed.Error != want {
		got := "<nil>"
		if failed.Error != nil {
			got = *failed.Error
		}
		t.Errorf("error = %q, want %q", got, want)
	}
	if n := semBooks(t, pool, libID); n != 0 {
		t.Errorf("books = %d, want 0: the scan body must never execute for an unknown version", n)
	}
}

// ---- no divergence between task row and job completion ----

// TestSemanticsChild is the child half of the divergence test. It runs a scan
// and SIGKILLs itself the moment the book count reaches envSemKillAt, i.e.
// after a book commit but before the task row can have caught up.
func TestSemanticsChild(t *testing.T) {
	if os.Getenv(envSemChild) != "1" {
		t.Skip("only runs as the re-exec'd child of TestSemanticsNoDivergenceAfterKill")
	}
	fatal := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "CHILD ERROR: "+format+"\n", args...)
		os.Exit(2)
	}
	ctx := context.Background()
	pool, err := postgres.Connect(ctx, postgres.Options{
		URL: os.Getenv("TEST_DATABASE_URL"), MaxConns: 8, MinConns: 1,
		StatementTimeout: 30 * time.Second,
	})
	if err != nil {
		fatal("connect: %v", err)
	}
	defer pool.Close()
	if err := postgres.Migrate(ctx, pool); err != nil {
		fatal("migrate: %v", err)
	}
	svc, err := newCrashService(pool, os.Getenv(envRoot))
	if err != nil {
		fatal("build service: %v", err)
	}
	if err := svc.Start(ctx); err != nil {
		fatal("Start: %v", err)
	}
	libID, _ := strconv.ParseInt(os.Getenv(envLibraryID), 10, 64)
	killAt, _ := strconv.ParseInt(os.Getenv(envSemKillAt), 10, 64)
	go func() { // deterministic kill point: by committed books, not by task progress
		for {
			var n int64
			if err := pool.QueryRow(ctx,
				`SELECT count(*) FROM books WHERE library_id = $1`, libID).Scan(&n); err == nil && n >= killAt {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	if _, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &libID,
		jobs.ScanArgs{V: jobs.ScanArgsVersion, LibraryID: libID}); err != nil {
		fatal("Submit: %v", err)
	}
	fmt.Fprintln(os.Stderr, "CHILD READY")
	time.Sleep(10 * time.Minute) // safety net; the kill goroutine ends us
}

func TestSemanticsNoDivergenceAfterKill(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a server process and scans several hundred files")
	}
	const files, killAt = 600, 40
	pool := postgres.TestPool(t)
	libID, root := semLibrary(t, pool, files)

	cmd := exec.Command(os.Args[0], "-test.run=^TestSemanticsChild$", "-test.v", "-test.timeout=15m")
	cmd.Env = append(os.Environ(),
		envSemChild+"=1",
		envLibraryID+"="+strconv.FormatInt(libID, 10),
		envRoot+"="+root,
		envSemKillAt+"="+strconv.Itoa(killAt),
	)
	child := &crashChild{cmd: cmd, done: make(chan struct{}), stderr: &syncBuf{}}
	cmd.Stderr, cmd.Stdout = child.stderr, child.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	go func() { _ = cmd.Wait(); close(child.done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-child.done })

	select {
	case <-child.done:
	case <-time.After(semWait):
		t.Fatalf("child never reached the kill point; output:\n%s", child.stderr.String())
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("child did not die at the kill point (%v); output:\n%s", cmd.ProcessState, child.stderr.String())
	}
	committed := semBooks(t, pool, libID)
	if committed == 0 || committed >= files {
		t.Fatalf("books at kill = %d, want 0 < n < %d (kill point not mid-scan)", committed, files)
	}

	// Restart in-process. The task must reach a terminal state consistent with
	// the books: never stuck RUNNING/QUEUED, never COMPLETED with books missing.
	semStart(t, pool, root)
	var taskID string
	if err := pool.QueryRow(context.Background(),
		`SELECT id FROM tasks WHERE type = 'LIBRARY_SCAN' AND library_id = $1
		  ORDER BY started_at DESC LIMIT 1`, libID).Scan(&taskID); err != nil {
		t.Fatalf("scan task row missing after kill: %v", err)
	}
	final := semWaitTask(t, pool, taskID, "terminal task after restart", func(x *domain.Task) bool {
		return x.Status.Terminal()
	})
	books := semBooks(t, pool, libID)
	switch final.Status {
	case domain.TaskCompleted:
		if books != files {
			t.Errorf("task COMPLETED but books = %d, want %d (diverged)", books, files)
		}
	case domain.TaskFailed, domain.TaskCancelled:
		if final.Error == nil && final.Status == domain.TaskFailed {
			t.Error("FAILED task without an error text")
		}
	}
}
