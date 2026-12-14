package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

// River configuration. These are the values the service tests assert.
const (
	// MaxAttempts is the TOTAL number of attempts per job (A19): a job
	// interrupted by process death is tried at most 3 times in all.
	MaxAttempts = 3

	// RescueStuckJobsAfter is how long a job may stay "running" before
	// River's rescuer reclaims it (retry, or discard once attempts are
	// exhausted). River has no per-job heartbeat: the rescuer is purely
	// time-based, so this must exceed the longest legitimate run or a healthy
	// scan would be started a second time. Scans of very large libraries can
	// run for hours, hence 6h. It is deliberately NOT the crash-recovery
	// mechanism for a restarted single-instance server: a "running" job left
	// by a dead process is reclaimed by the startup reconcile step (T014)
	// long before this fires; the rescuer is the backstop for a wedged job
	// in a process that stays up.
	RescueStuckJobsAfter = 6 * time.Hour

	// JobTimeout is disabled (-1): River's default is 1 minute, which would
	// kill every real scan. Runs are bounded by cancellation and rescue only.
	JobTimeout = -1

	// QueueScan serves LIBRARY_SCAN with a single worker: the one-active-per-
	// type rule is also enforced by the tasks unique index, this makes the
	// executor match it. QueueDefault serves every other job kind.
	QueueScan    = "scan"
	QueueDefault = river.QueueDefault

	scanMaxWorkers    = 1
	defaultMaxWorkers = 4
)

// riverConfig is the River configuration the service runs with.
func riverConfig(workers *river.Workers, eh river.ErrorHandler, logger *slog.Logger) *river.Config {
	return &river.Config{
		Queues: map[string]river.QueueConfig{
			QueueScan:    {MaxWorkers: scanMaxWorkers},
			QueueDefault: {MaxWorkers: defaultMaxWorkers},
		},
		Workers:              workers,
		MaxAttempts:          MaxAttempts,
		JobTimeout:           JobTimeout,
		RescueStuckJobsAfter: RescueStuckJobsAfter,
		ErrorHandler:         eh,
		Logger:               logger,
	}
}

func newRiverClient(pool *pgxpool.Pool, cfg *river.Config) (*river.Client[pgx.Tx], error) {
	return river.NewClient(riverpgxv5.New(pool), cfg)
}

// OwnError marks a failure caused by the job's own work (bad input, scan
// error) as opposed to the process dying. Per A19 such a failure ends the
// task FAILED and is never retried. A worker should write FAILED through
// Finish (which also completes the River job in the same transaction) and
// return nil; returning an OwnError (or river.JobCancel of one) is the
// fallback — errorHandler then cancels the job and fails the task, so even a
// forgotten Finish cannot cause a retry.
//
// Anything else a worker returns (transient database error before anything
// was committed) is a plain error and follows River's normal retry, within
// MaxAttempts. Process death never reaches Work's return at all: the rescuer
// (or startup reconcile) retries it.
type OwnError struct{ Err error }

func (e *OwnError) Error() string { return e.Err.Error() }
func (e *OwnError) Unwrap() error { return e.Err }

// NewOwnError wraps err as an own-error failure. nil stays nil.
func NewOwnError(err error) error {
	if err == nil {
		return nil
	}
	return &OwnError{Err: err}
}

// errorHandler turns own-error failures and panics into terminal failures and
// logs everything through slog.
type errorHandler struct {
	log   *slog.Logger
	pool  *pgxpool.Pool
	notOK func(err error) bool // reports whether err must not be retried
}

var _ river.ErrorHandler = (*errorHandler)(nil)

func newErrorHandler(pool *pgxpool.Pool, log *slog.Logger) *errorHandler {
	return &errorHandler{log: log, pool: pool, notOK: isNonRetryable}
}

func (h *errorHandler) HandleError(ctx context.Context, job *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	if !h.notOK(err) {
		h.log.WarnContext(ctx, "job attempt failed; River will retry if attempts remain",
			"job_id", job.ID, "kind", job.Kind, "attempt", job.Attempt, "error", err)
		return nil
	}
	h.log.ErrorContext(ctx, "job failed with its own error; not retrying",
		"job_id", job.ID, "kind", job.Kind, "attempt", job.Attempt, "error", err)
	h.failTask(ctx, job, err.Error())
	return &river.ErrorHandlerResult{SetCancelled: true}
}

func (h *errorHandler) HandlePanic(ctx context.Context, job *rivertype.JobRow, panicVal any, trace string) *river.ErrorHandlerResult {
	h.log.ErrorContext(ctx, "job panicked; not retrying",
		"job_id", job.ID, "kind", job.Kind, "panic", fmt.Sprint(panicVal), "trace", trace)
	h.failTask(ctx, job, fmt.Sprintf("internal error: %v", panicVal))
	return &river.ErrorHandlerResult{SetCancelled: true}
}

func isNonRetryable(err error) bool {
	var own *OwnError
	var ver *VersionError
	return errors.As(err, &own) || errors.As(err, &ver)
}

// failTask best-effort marks the job's task FAILED (only if still active),
// using a detached context so a shutting-down client cannot skip the write.
func (h *errorHandler) failTask(ctx context.Context, job *rivertype.JobRow, msg string) {
	var a struct {
		TaskID string `json:"task_id"`
	}
	if json.Unmarshal(job.EncodedArgs, &a) != nil || a.TaskID == "" {
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := h.pool.Exec(dctx,
		`UPDATE tasks SET status = 'FAILED', error = $2, finished_at = now(), current_file = ''
		  WHERE id = $1 AND status IN ('QUEUED', 'RUNNING')`, a.TaskID, msg); err != nil {
		h.log.ErrorContext(ctx, "could not mark task FAILED", "task_id", a.TaskID, "error", err)
	}
}
