package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/domain"
)

const cancelTimeout = 15 * time.Second

// Cancel requests cancellation of the task's job. It reports whether an active
// (QUEUED/RUNNING) task was found and the cancel was applied or signalled.
//
//   - Job not running (available, scheduled, retryable): River cancels it
//     inside our transaction and the task is marked CANCELLED in that same
//     transaction, so the two cannot diverge.
//   - Job running: River marks it and notifies the producer; the worker's
//     context is cancelled (context.Cause == river.ErrJobCancelledRemotely,
//     see CancelRequested) and the worker writes CANCELLED itself through
//     FinishCancelled. River never retries a job whose cancel was signalled.
//
// The database work runs on a context detached from ctx (bounded by
// cancelTimeout): an HTTP request abandoned mid-cancel must not leave the job
// cancelled and the task row non-terminal.
func (s *RiverService) Cancel(ctx context.Context, taskID string) bool {
	dctx, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer stop()

	task, err := s.tasks.ByID(dctx, taskID)
	if err != nil || task.Status.Terminal() || task.JobID == nil {
		return false
	}

	tx, err := s.pool.Begin(dctx)
	if err != nil {
		s.log.Error("cancel: begin", "task_id", taskID, "error", err)
		return false
	}
	defer func() { _ = tx.Rollback(dctx) }()

	job, err := s.client.JobCancelTx(dctx, tx, *task.JobID)
	if err != nil {
		if !errors.Is(err, rivertype.ErrNotFound) {
			s.log.Error("cancel: river", "task_id", taskID, "job_id", *task.JobID, "error", err)
		}
		return false
	}

	switch job.State {
	case rivertype.JobStateCancelled:
		// Cancelled before it started (or by an earlier call): finish the task
		// here, in the same transaction.
		if _, err := tx.Exec(dctx,
			`UPDATE tasks SET status = $2, finished_at = now(), current_file = ''
			  WHERE id = $1 AND status IN ('QUEUED', 'RUNNING')`,
			taskID, string(domain.TaskCancelled)); err != nil {
			s.log.Error("cancel: task write", "task_id", taskID, "error", err)
			return false
		}
	case rivertype.JobStateRunning:
		// Signal only; the worker writes the terminal row.
	default:
		// completed / discarded: nothing left to cancel.
		return false
	}
	if err := tx.Commit(dctx); err != nil {
		s.log.Error("cancel: commit", "task_id", taskID, "error", err)
		return false
	}
	return true
}

// CancelRequested reports whether ctx (a worker's context) was cancelled by
// Service.Cancel, as opposed to a shutdown hard stop.
func CancelRequested(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), river.ErrJobCancelledRemotely)
}

// FinishCancelled writes the terminal CANCELLED row and completes the River
// job (Finish) on a context detached from the worker's already-cancelled one.
// Without WithoutCancel the write would fail with context.Canceled and the
// task would stay RUNNING. Call it from Work when CancelRequested(ctx), then
// return nil.
func FinishCancelled[A river.JobArgs](ctx context.Context, p *Projection, job *river.Job[A], taskID string) error {
	dctx, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer stop()
	return Finish(dctx, p, job, taskID, domain.TaskCancelled, nil)
}
