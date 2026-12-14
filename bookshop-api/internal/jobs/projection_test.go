package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func projNew(t *testing.T) (*pgxpool.Pool, *Projection) {
	t.Helper()
	pool := postgres.TestPool(t)
	if _, err := pool.Exec(context.Background(), `TRUNCATE river_job RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate river_job: %v", err)
	}
	client, err := NewInsertClient(pool)
	if err != nil {
		t.Fatal(err)
	}
	return pool, NewProjection(pool, postgres.NewTaskStore(pool), client)
}

func projCount(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestProjectionSubmitCommitsBothRows(t *testing.T) {
	pool, p := projNew(t)
	ctx := context.Background()

	task, err := p.Submit(ctx, "task-1", domain.TaskTypeLibraryScan, nil,
		ScanArgs{V: ScanArgsVersion, TaskID: "task-1"}, &river.InsertOpts{MaxAttempts: 3})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if task.Status != domain.TaskQueued || task.Attempt != 1 || task.JobID == nil {
		t.Fatalf("task = %+v", task)
	}
	var kind string
	var state string
	if err := pool.QueryRow(ctx, `SELECT kind, state FROM river_job WHERE id = $1`, *task.JobID).Scan(&kind, &state); err != nil {
		t.Fatalf("river job %d not found: %v", *task.JobID, err)
	}
	if kind != KindLibraryScan || state != "available" {
		t.Fatalf("river job kind=%s state=%s", kind, state)
	}
}

func TestProjectionSecondSubmitIsAlreadyRunningWithoutOrphanJob(t *testing.T) {
	pool, p := projNew(t)
	ctx := context.Background()

	if _, err := p.Submit(ctx, "task-1", domain.TaskTypeLibraryScan, nil,
		ScanArgs{V: ScanArgsVersion, TaskID: "task-1"}, nil); err != nil {
		t.Fatal(err)
	}
	_, err := p.Submit(ctx, "task-2", domain.TaskTypeLibraryScan, nil,
		ScanArgs{V: ScanArgsVersion, TaskID: "task-2"}, nil)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Submit err = %v, want ErrAlreadyRunning", err)
	}
	if n := projCount(t, pool, "river_job"); n != 1 {
		t.Fatalf("river_job rows = %d, want 1 (orphan left behind)", n)
	}
	if n := projCount(t, pool, "tasks"); n != 1 {
		t.Fatalf("tasks rows = %d, want 1", n)
	}
}

func TestProjectionSubmitTxRollbackLeavesNeither(t *testing.T) {
	pool, p := projNew(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitTx(ctx, tx, "task-1", domain.TaskTypeLibraryScan, nil,
		ScanArgs{V: ScanArgsVersion, TaskID: "task-1"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if projCount(t, pool, "river_job") != 0 || projCount(t, pool, "tasks") != 0 {
		t.Fatal("rollback left rows behind")
	}
}

func TestProjectionProgressThrottle(t *testing.T) {
	pool, p := projNew(t)
	ctx := context.Background()
	if err := postgres.NewTaskStore(pool).Create(ctx, "task-1", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return clock }
	if err := p.Start(ctx, "task-1"); err != nil {
		t.Fatal(err)
	}

	read := func() (int64, int64, string) {
		var pr, tot int64
		var cf string
		if err := pool.QueryRow(ctx, `SELECT processed, total, current_file FROM tasks WHERE id='task-1'`).Scan(&pr, &tot, &cf); err != nil {
			t.Fatal(err)
		}
		return pr, tot, cf
	}

	for i := int64(1); i <= 100; i++ { // all inside one 500 ms window
		clock = clock.Add(2 * time.Millisecond)
		if err := p.Progress(ctx, "task-1", i, 1000, "f"); err != nil {
			t.Fatal(err)
		}
	}
	if pr, _, _ := read(); pr != 1 {
		t.Fatalf("processed = %d after burst, want 1 (only the first write)", pr)
	}
	clock = clock.Add(ProgressInterval)
	if err := p.Progress(ctx, "task-1", 101, 1000, "g"); err != nil {
		t.Fatal(err)
	}
	if pr, tot, cf := read(); pr != 101 || tot != 1000 || cf != "g" {
		t.Fatalf("after interval: %d/%d %q, want 101/1000 g", pr, tot, cf)
	}
}

// projWorker runs fn inside a River worker so JobCompleteTx has its context.
type projWorker struct {
	river.WorkerDefaults[ScanArgs]
	fn func(ctx context.Context, job *river.Job[ScanArgs])
}

func (w *projWorker) Work(ctx context.Context, job *river.Job[ScanArgs]) error {
	w.fn(ctx, job)
	return nil
}

// projRun starts a real River client whose single worker runs fn once.
func projRun(t *testing.T, pool *pgxpool.Pool, p *Projection, fn func(ctx context.Context, job *river.Job[ScanArgs])) {
	t.Helper()
	workers := river.NewWorkers()
	river.AddWorker(workers, &projWorker{fn: fn})
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:  map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 2}},
		Workers: workers,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Insert before starting so the fetch sees it (Submit uses p.client).
	if _, err := p.Submit(context.Background(), "task-1", domain.TaskTypeLibraryScan, nil,
		ScanArgs{V: ScanArgsVersion, TaskID: "task-1"}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	if err := client.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = client.Stop(ctx)
	})
}

func TestProjectionFinishWritesTerminalAndCompletesJobAtomically(t *testing.T) {
	pool, p := projNew(t)
	ctx := context.Background()
	type result struct {
		failErr, okErr error
	}
	done := make(chan result, 1)
	var midTask string
	var midJob string
	store := postgres.NewTaskStore(pool)

	projRun(t, pool, p, func(wctx context.Context, job *river.Job[ScanArgs]) {
		var r result
		if r.okErr = p.Start(wctx, "task-1"); r.okErr != nil {
			done <- r
			return
		}
		_ = p.Progress(wctx, "task-1", 1, 10, "a")
		_ = p.Progress(wctx, "task-1", 10, 10, "z") // throttled; must be flushed by Finish

		// Simulated failure after both writes, before commit.
		p.beforeCommit = func() error { return errors.New("boom") }
		r.failErr = Finish(wctx, p, job, "task-1", domain.TaskCompleted, nil)
		p.beforeCommit = nil

		tk, _ := store.ByID(wctx, "task-1")
		midTask = string(tk.Status)
		_ = pool.QueryRow(wctx, `SELECT state::text FROM river_job WHERE id=$1`, job.ID).Scan(&midJob)

		// Re-seed the throttled value (takePending consumed it) and finish for real.
		p.progress["task-1"] = &progressState{pending: &progressValue{10, 10, "z"}}
		r.okErr = Finish(wctx, p, job, "task-1", domain.TaskCompleted, nil)
		done <- r
	})

	var r result
	select {
	case r = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("worker did not run")
	}
	if r.failErr == nil {
		t.Fatal("simulated failure: Finish returned nil")
	}
	if midTask != string(domain.TaskRunning) || midJob != "running" {
		t.Fatalf("after failed Finish: task=%s job=%s, want RUNNING/running", midTask, midJob)
	}
	if r.okErr != nil {
		t.Fatalf("Finish: %v", r.okErr)
	}
	tk, err := store.ByID(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if tk.Status != domain.TaskCompleted || tk.FinishedAt == nil || tk.Progress.Processed != 10 || tk.Progress.Total != 10 {
		t.Fatalf("task = %+v", tk)
	}
	var state string
	if err := pool.QueryRow(ctx, `SELECT state::text FROM river_job WHERE id=$1`, *tk.JobID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "completed" {
		t.Fatalf("river job state = %s, want completed", state)
	}
}

func TestProjectionFinishRejectsNonTerminalStatus(t *testing.T) {
	_, p := projNew(t)
	err := Finish[ScanArgs](context.Background(), p, &river.Job[ScanArgs]{}, "x", domain.TaskRunning, nil)
	if err == nil {
		t.Fatal("want error for non-terminal status")
	}
}
