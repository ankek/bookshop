package jobs_test

// T014: reclaim specifics of the startup reconciler (A62), tested by calling
// jobs.Reconcile directly against rows seeded in known states.

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// recSeed inserts a scan job with its QUEUED task, then forces the river job
// into state with the given attempt (running jobs get attempted_at).
func recSeed(t *testing.T, pool *pgxpool.Pool, taskID string, libID int64, state string, attempt int) int64 {
	t.Helper()
	ctx := context.Background()
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	res, err := client.InsertTx(ctx, tx, jobs.ScanArgs{V: 1, TaskID: taskID, LibraryID: libID},
		&river.InsertOpts{MaxAttempts: jobs.MaxAttempts})
	if err != nil {
		t.Fatal(err)
	}
	if err := postgres.NewTaskStore(pool).CreateTx(ctx, tx, taskID, domain.TaskTypeLibraryScan, &libID, res.Job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE river_job SET state = $2::river_job_state, attempt = $3, attempted_at = now(),
		        attempted_by = ARRAY['dead-client'],
		        finalized_at = CASE WHEN $2 IN ('completed', 'discarded', 'cancelled') THEN now() END
		  WHERE id = $1`, res.Job.ID, state, attempt); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return res.Job.ID
}

func recReconcile(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	d := jobs.Deps{Pool: pool, Tasks: postgres.NewTaskStore(pool)}
	if err := jobs.Reconcile(context.Background(), d); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

type recJob struct {
	state       string
	finalized   bool
	nErrors     int
	rescueCnt   int
	scheduledOK bool
}

func recJobRow(t *testing.T, pool *pgxpool.Pool, id int64) recJob {
	t.Helper()
	var j recJob
	err := pool.QueryRow(context.Background(),
		`SELECT state::text, finalized_at IS NOT NULL, coalesce(array_length(errors, 1), 0),
		        coalesce((metadata ->> 'river:rescue_count')::int, 0), scheduled_at <= now()
		   FROM river_job WHERE id = $1`, id).
		Scan(&j.state, &j.finalized, &j.nErrors, &j.rescueCnt, &j.scheduledOK)
	if err != nil {
		t.Fatalf("job %d: %v", id, err)
	}
	return j
}

func TestReconcileReclaimsStaleRunningJob(t *testing.T) {
	pool := postgres.TestPool(t)
	libID, _ := semLibrary(t, pool, 1)
	const id = "00000000-0000-4000-8000-0000000000d1"
	jobID := recSeed(t, pool, id, libID, "running", 1)
	store := postgres.NewTaskStore(pool)
	if err := store.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE tasks SET processed = 5, total = 9, current_file = 'x.epub' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	recReconcile(t, pool)

	j := recJobRow(t, pool, jobID)
	if j.state != "available" || j.finalized || j.nErrors != 1 || j.rescueCnt != 1 || !j.scheduledOK {
		t.Errorf("job = %+v, want available, not finalized, 1 error, rescue_count 1, scheduled <= now", j)
	}
	got, err := store.ByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskQueued || got.Attempt != 2 || got.Progress.Processed != 0 ||
		got.Progress.Total != 0 || got.Progress.CurrentFile != "" || got.Error != nil || got.FinishedAt != nil {
		t.Errorf("task = %+v, want QUEUED attempt 2 with counters cleared", got)
	}
	// Idempotent: a second pass finds nothing running and changes nothing.
	recReconcile(t, pool)
	if again, _ := store.ByID(context.Background(), id); again.Attempt != 2 || again.Status != domain.TaskQueued {
		t.Errorf("second pass changed the task: %+v", again)
	}
}

func TestReconcileDiscardsStaleRunningJobAtMaxAttempts(t *testing.T) {
	pool := postgres.TestPool(t)
	libID, _ := semLibrary(t, pool, 1)
	const id = "00000000-0000-4000-8000-0000000000d2"
	jobID := recSeed(t, pool, id, libID, "running", jobs.MaxAttempts)
	store := postgres.NewTaskStore(pool)
	if err := store.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}

	recReconcile(t, pool)

	j := recJobRow(t, pool, jobID)
	if j.state != "discarded" || !j.finalized || j.nErrors != 1 {
		t.Errorf("job = %+v, want discarded, finalized, 1 error", j)
	}
	got, _ := store.ByID(context.Background(), id)
	if got.Status != domain.TaskFailed || got.Error == nil || *got.Error != jobs.ReconcileMessage || got.FinishedAt == nil {
		t.Errorf("task = %+v, want FAILED %q", got, jobs.ReconcileMessage)
	}
}

func TestReconcileOrphanCases(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	store := postgres.NewTaskStore(pool)

	// A different task type per case would be needed for several active rows
	// of one type, so each case runs in its own pass on a clean table.
	for i, tc := range []struct {
		name     string
		jobState string // "" = job_id NULL, "missing" = dangling job_id
		wantFail bool
	}{
		{"null job_id", "", true},
		{"missing job", "missing", true},
		{"completed job", "completed", true},
		{"discarded job", "discarded", true},
		{"cancelled job", "cancelled", true},
		{"available job", "available", false},
		{"scheduled job", "scheduled", false},
		{"retryable job", "retryable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			postgres.Truncate(t, pool)
			if _, err := pool.Exec(ctx, `TRUNCATE river_job`); err != nil {
				t.Fatal(err)
			}
			libID, _ := semLibrary(t, pool, 1)
			id := fmt.Sprintf("00000000-0000-4000-8000-0000000001%02d", i)
			switch tc.jobState {
			case "":
				if _, err := pool.Exec(ctx,
					`INSERT INTO tasks (id, type, status, library_id, attempt) VALUES ($1, 'LIBRARY_SCAN', 'QUEUED', $2, 1)`,
					id, libID); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := store.CreateTx(ctx, pool, id, domain.TaskTypeLibraryScan, &libID, 987654321); err != nil {
					t.Fatal(err)
				}
			default:
				recSeed(t, pool, id, libID, tc.jobState, 1)
			}
			recReconcile(t, pool)
			got, err := store.ByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			failed := got.Status == domain.TaskFailed
			if failed != tc.wantFail {
				t.Fatalf("status = %s, want failed=%v", got.Status, tc.wantFail)
			}
			if failed && (got.Error == nil || *got.Error != jobs.ReconcileMessage || got.FinishedAt == nil) {
				t.Errorf("task = %+v, want error %q and finished_at set", got, jobs.ReconcileMessage)
			}
		})
	}
}
