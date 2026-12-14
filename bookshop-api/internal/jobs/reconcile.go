package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ReconcileMessage is the task error written for a run that was interrupted
// and has no River job left to retry it (A53; research.md).
const ReconcileMessage = "interrupted; no pending retry"

// reconcileLockKey is the Postgres advisory-lock key serialising reconcile
// runs ("bkshpRCN" as an int64). The deployment is single-instance (A62); the
// lock is purely defensive so two processes starting at once cannot both
// reclaim the same jobs.
const reconcileLockKey int64 = 0x626b736870524e43

// Reconcile is the startup reconciler. Run it BEFORE the River client starts.
//
// Single-instance assumption (A62): at startup no worker of a previous
// process is alive, so every River job still in state "running" belongs to a
// dead process. River's own rescuer would only reclaim it after
// RescueStuckJobsAfter (6h), so this does it immediately:
//
//  1. Stale running jobs. attempt < max_attempts: the job goes back to
//     "available" (scheduled now) and its active task is reset for retry
//     (QUEUED, attempt+1, counters cleared; A47) in the same transaction.
//     attempt >= max_attempts: the job is "discarded" and the task FAILED
//     with ReconcileMessage. The job row is updated the way River's rescuer
//     does (JobRescueMany): an AttemptError is appended to errors, the
//     river:rescue_count metadata counter is bumped, finalized_at is set only
//     when discarding.
//  2. Orphan tasks. A QUEUED/RUNNING task whose job_id is NULL, or whose job
//     is missing or not available/running/retryable/scheduled/pending, is
//     marked FAILED with ReconcileMessage.
//
// Everything runs in one transaction under a transaction-level advisory lock.
func Reconcile(ctx context.Context, d Deps) error {
	if d.Pool == nil || d.Tasks == nil {
		return errors.New("jobs.Reconcile: Pool and Tasks are required")
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin reconcile: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, reconcileLockKey); err != nil {
		return fmt.Errorf("reconcile lock: %w", err)
	}
	retried, discarded, err := reclaimStaleRunning(ctx, tx, d.Tasks)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tasks SET status = 'FAILED', error = $1, finished_at = now(), current_file = ''
		  WHERE status IN ('QUEUED', 'RUNNING')
		    AND NOT EXISTS (SELECT 1 FROM river_job j
		                     WHERE j.id = tasks.job_id
		                       AND j.state IN ('available', 'running', 'retryable', 'scheduled', 'pending'))`,
		ReconcileMessage)
	if err != nil {
		return fmt.Errorf("fail orphan tasks: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit reconcile: %w", err)
	}
	if d.Logger != nil && (retried+discarded > 0 || tag.RowsAffected() > 0) {
		d.Logger.WarnContext(ctx, "jobs: startup reconcile",
			"jobs_requeued", retried, "jobs_discarded", discarded, "orphan_tasks_failed", tag.RowsAffected())
	}
	return nil
}

func reclaimStaleRunning(ctx context.Context, tx pgx.Tx, tasks *postgres.TaskStore) (retried, discarded int, err error) {
	type stale struct {
		id                   int64
		attempt, maxAttempts int
	}
	rows, err := tx.Query(ctx,
		`SELECT id, attempt, max_attempts FROM river_job WHERE state = 'running' ORDER BY id FOR UPDATE`)
	if err != nil {
		return 0, 0, fmt.Errorf("list stale running jobs: %w", err)
	}
	var jobs []stale
	for rows.Next() {
		var s stale
		if err := rows.Scan(&s.id, &s.attempt, &s.maxAttempts); err != nil {
			rows.Close()
			return 0, 0, fmt.Errorf("scan stale job: %w", err)
		}
		jobs = append(jobs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, fmt.Errorf("list stale running jobs: %w", err)
	}

	for _, j := range jobs {
		errJSON, err := json.Marshal(rivertype.AttemptError{
			At: time.Now().UTC(), Attempt: max(j.attempt, 0), Error: "interrupted by process restart",
		})
		if err != nil {
			return 0, 0, fmt.Errorf("marshal attempt error: %w", err)
		}
		var taskID *string
		if err := tx.QueryRow(ctx,
			`SELECT id FROM tasks WHERE job_id = $1 AND status IN ('QUEUED', 'RUNNING')`, j.id).Scan(&taskID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, fmt.Errorf("find task of job %d: %w", j.id, err)
		}

		state, finalized := "available", "NULL"
		if j.attempt >= j.maxAttempts {
			state, finalized = "discarded", "now()"
		}
		// state and finalized come from the two literals above, never input.
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE river_job SET
			     state = '%s'::river_job_state, finalized_at = %s, scheduled_at = now(),
			     errors = array_append(errors, $2::jsonb),
			     metadata = metadata || jsonb_build_object('river:rescue_count',
			         coalesce(CASE WHEN jsonb_typeof(metadata -> 'river:rescue_count') = 'number'
			                       THEN (metadata ->> 'river:rescue_count')::int END, 0) + 1)
			   WHERE id = $1 AND state = 'running'`, state, finalized), j.id, errJSON); err != nil {
			return 0, 0, fmt.Errorf("reclaim job %d: %w", j.id, err)
		}

		if state == "discarded" {
			discarded++
			if taskID != nil {
				if err := tasks.FinishTx(ctx, tx, *taskID, "FAILED", new(ReconcileMessage)); err != nil {
					return 0, 0, fmt.Errorf("fail task %s: %w", *taskID, err)
				}
			}
			continue
		}
		retried++
		if taskID != nil {
			if err := tasks.ResetForRetryTx(ctx, tx, *taskID); err != nil {
				return 0, 0, fmt.Errorf("reset task %s: %w", *taskID, err)
			}
		}
	}
	return retried, discarded, nil
}

//go:fix inline
func strPtr(s string) *string { return new(s) }
