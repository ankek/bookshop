package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func TestTaskLifecycle(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	ctx := context.Background()

	libID := insertLibrary(t, pool, "Fiction")

	if err := tasks.Create(ctx, "task-1", domain.TaskTypeLibraryScan, &libID); err != nil {
		t.Fatal(err)
	}

	got, err := tasks.ByID(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskQueued {
		t.Errorf("status = %q, want QUEUED", got.Status)
	}
	if got.LibraryID == nil || *got.LibraryID != libID {
		t.Errorf("libraryId = %v, want %d", got.LibraryID, libID)
	}

	if err := tasks.Start(ctx, "task-1"); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Progress(ctx, "task-1", 412, 1502, "fiction/Dune.epub"); err != nil {
		t.Fatal(err)
	}

	got, _ = tasks.ByID(ctx, "task-1")
	if got.Status != domain.TaskRunning {
		t.Errorf("status = %q, want RUNNING", got.Status)
	}
	if got.Progress.Processed != 412 || got.Progress.Total != 1502 {
		t.Errorf("progress = %+v, want 412/1502", got.Progress)
	}

	if err := tasks.Finish(ctx, "task-1", domain.TaskCompleted, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = tasks.ByID(ctx, "task-1")
	if got.Status != domain.TaskCompleted {
		t.Errorf("status = %q, want COMPLETED", got.Status)
	}
	if got.FinishedAt == nil {
		t.Error("finishedAt is null on a completed task")
	}
	if got.Progress.CurrentFile != "" {
		t.Errorf("currentFile = %q on a finished task, want empty", got.Progress.CurrentFile)
	}
}

// The schema test proves the partial unique index refuses a second active run;
// this proves the store surfaces that as ErrConflict, which is what the scan
// endpoint turns into 409 SCAN_ALREADY_RUNNING rather than a 500.
func TestSecondActiveTaskMapsToErrConflict(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	ctx := context.Background()

	if err := tasks.Create(ctx, "first", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Create(ctx, "second", domain.TaskTypeLibraryScan, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("second create returned %v, want ErrConflict", err)
	}

	// Once the first finishes, the type is free again.
	if err := tasks.Finish(ctx, "first", domain.TaskCompleted, nil); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Create(ctx, "second", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatalf("create after the previous run finished: %v", err)
	}
}

// A non-terminal status would leave the type held on the index forever.
func TestFinishRejectsANonTerminalStatus(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	ctx := context.Background()

	if err := tasks.Create(ctx, "task-1", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Finish(ctx, "task-1", domain.TaskRunning, nil); err == nil {
		t.Fatal("Finish accepted RUNNING as terminal")
	}
}

// A task left RUNNING by a previous process is not running now: the thin MVP's
// runner is in-process. Without reaping, the one-active-per-type index would
// reject every later scan with 409 while nothing was actually running.
func TestReapOrphansReleasesTheTypeAfterARestart(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	ctx := context.Background()

	if err := tasks.Create(ctx, "interrupted", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Start(ctx, "interrupted"); err != nil {
		t.Fatal(err)
	}

	n, err := tasks.ReapOrphans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("reaped %d tasks, want 1", n)
	}

	got, _ := tasks.ByID(ctx, "interrupted")
	if got.Status != domain.TaskFailed {
		t.Errorf("status = %q, want FAILED", got.Status)
	}
	if got.Error == nil {
		t.Error("a reaped task carries no explanation")
	}

	if err := tasks.Create(ctx, "fresh", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatalf("a new scan after reaping: %v", err)
	}
}

func TestTaskListIsNewestFirst(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	ctx := context.Background()

	for _, id := range []string{"one", "two", "three"} {
		if err := tasks.Create(ctx, id, domain.TaskTypeLibraryScan, nil); err != nil {
			t.Fatal(err)
		}
		if err := tasks.Finish(ctx, id, domain.TaskCompleted, nil); err != nil {
			t.Fatal(err)
		}
	}

	got, total, err := tasks.List(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Errorf("total = %d, want 3", total)
	}
	if len(got) != 2 {
		t.Fatalf("page holds %d tasks, want 2", len(got))
	}
	if !got[0].StartedAt.After(got[1].StartedAt) && got[0].StartedAt != got[1].StartedAt {
		t.Error("task history is not newest-first")
	}
}

func TestUnknownTaskIsNotFound(t *testing.T) {
	tasks := NewTaskStore(TestPool(t))
	if _, err := tasks.ByID(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ByID returned %v, want ErrNotFound", err)
	}
}

func TestCreateTxCommitPersistsAttemptAndJobID(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	db := NewDB(pool)
	ctx := context.Background()

	err := db.WithTx(ctx, func(tx Tx) error {
		return tasks.CreateTx(ctx, tx, "tx-1", domain.TaskTypeLibraryScan, nil, 42)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := tasks.ByID(ctx, "tx-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskQueued || got.Attempt != 1 {
		t.Errorf("status/attempt = %q/%d, want QUEUED/1", got.Status, got.Attempt)
	}
	if got.JobID == nil || *got.JobID != 42 {
		t.Errorf("jobID = %v, want 42", got.JobID)
	}
}

func TestCreateTxRollbackLeavesNothing(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	db := NewDB(pool)
	ctx := context.Background()

	boom := errors.New("boom")
	err := db.WithTx(ctx, func(tx Tx) error {
		if err := tasks.CreateTx(ctx, tx, "tx-rb", domain.TaskTypeLibraryScan, nil, 1); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTx returned %v, want boom", err)
	}
	if _, err := tasks.ByID(ctx, "tx-rb"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ByID after rollback returned %v, want ErrNotFound", err)
	}
}

func TestCreateTxSecondActiveIsErrConflict(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	db := NewDB(pool)
	ctx := context.Background()

	if err := db.WithTx(ctx, func(tx Tx) error {
		return tasks.CreateTx(ctx, tx, "a", domain.TaskTypeLibraryScan, nil, 1)
	}); err != nil {
		t.Fatal(err)
	}
	err := db.WithTx(ctx, func(tx Tx) error {
		return tasks.CreateTx(ctx, tx, "b", domain.TaskTypeLibraryScan, nil, 2)
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("second active CreateTx returned %v, want ErrConflict", err)
	}
}

func TestFinishTxSetsTerminalState(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	db := NewDB(pool)
	ctx := context.Background()

	if err := tasks.Create(ctx, "f", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Progress(ctx, "f", 1, 2, "x.epub"); err != nil {
		t.Fatal(err)
	}
	msg := "scan failed"
	if err := db.WithTx(ctx, func(tx Tx) error {
		return tasks.FinishTx(ctx, tx, "f", domain.TaskFailed, &msg)
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := tasks.ByID(ctx, "f")
	if got.Status != domain.TaskFailed || got.FinishedAt == nil || got.Progress.CurrentFile != "" {
		t.Errorf("task after FinishTx = %+v", got)
	}
	if got.Error == nil || *got.Error != msg {
		t.Errorf("error = %v, want %q", got.Error, msg)
	}

	err := db.WithTx(ctx, func(tx Tx) error {
		return tasks.FinishTx(ctx, tx, "f", domain.TaskRunning, nil)
	})
	if err == nil {
		t.Error("FinishTx accepted a non-terminal status")
	}
}

func TestResetForRetryTxIncrementsAttemptAndRequeues(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	db := NewDB(pool)
	ctx := context.Background()

	if err := db.WithTx(ctx, func(tx Tx) error {
		return tasks.CreateTx(ctx, tx, "r", domain.TaskTypeLibraryScan, nil, 7)
	}); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Start(ctx, "r"); err != nil {
		t.Fatal(err)
	}
	if err := tasks.Progress(ctx, "r", 5, 10, "a.epub"); err != nil {
		t.Fatal(err)
	}

	if err := db.WithTx(ctx, func(tx Tx) error {
		return tasks.ResetForRetryTx(ctx, tx, "r")
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := tasks.ByID(ctx, "r")
	if got.Attempt != 2 || got.Status != domain.TaskQueued {
		t.Errorf("attempt/status = %d/%q, want 2/QUEUED", got.Attempt, got.Status)
	}
	if got.Progress != (domain.TaskProgress{}) || got.Error != nil || got.FinishedAt != nil {
		t.Errorf("reset left stale state: %+v", got)
	}
	if got.JobID == nil || *got.JobID != 7 {
		t.Errorf("jobID = %v, want 7 kept", got.JobID)
	}

	// A terminal run is not reset.
	if err := tasks.Finish(ctx, "r", domain.TaskCompleted, nil); err != nil {
		t.Fatal(err)
	}
	err := db.WithTx(ctx, func(tx Tx) error { return tasks.ResetForRetryTx(ctx, tx, "r") })
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("reset of a terminal task returned %v, want ErrNotFound", err)
	}
}

// Rows written by the legacy Create path read back with attempt 1 and no job.
func TestLegacyCreateReadsDefaultAttemptAndNoJob(t *testing.T) {
	pool := TestPool(t)
	tasks := NewTaskStore(pool)
	ctx := context.Background()
	if err := tasks.Create(ctx, "legacy", domain.TaskTypeLibraryScan, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := tasks.ByID(ctx, "legacy")
	if got.Attempt != 1 || got.JobID != nil {
		t.Errorf("attempt/jobID = %d/%v, want 1/nil", got.Attempt, got.JobID)
	}
}
