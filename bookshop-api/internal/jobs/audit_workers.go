package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// SystemActor is the actor snapshot of audit rows written by background jobs.
const SystemActor = "system"

// NewAuditRecorder adapts an audit.Store to AuditRecorder: every event is
// appended to the hash chain with actor "system" and attrs as its details.
func NewAuditRecorder(s audit.Store) AuditRecorder { return storeRecorder{s} }

type storeRecorder struct{ s audit.Store }

func (r storeRecorder) Record(ctx context.Context, action string, attrs map[string]any) error {
	_, err := r.s.Append(ctx, audit.Entry{Action: action, Actor: SystemActor, Details: attrs})
	return err
}

// ---- task rows of periodic jobs ----

// periodicTask is the task row of one run of a periodic job (BOOKS_PURGE,
// AUDIT_RETENTION_PURGE). The River job completes itself; the row is only
// history, so it is finished directly rather than through Projection.Finish.
// A nil *periodicTask is a no-op (no task store configured).
type periodicTask struct {
	tasks *postgres.TaskStore
	id    string
}

// beginPeriodicTask creates (or, after a crash/retry of the same River job,
// adopts) the task row and marks it RUNNING. ok is false when a run of the
// same type is already active: the caller skips the run.
func beginPeriodicTask(ctx context.Context, d Deps, t domain.TaskType, jobID int64, attempt int) (pt *periodicTask, ok bool, err error) {
	if d.Tasks == nil || d.Pool == nil {
		return nil, true, nil
	}
	var id string
	err = d.Pool.QueryRow(ctx,
		`SELECT id FROM tasks WHERE job_id = $1 AND type = $2 AND status IN ('QUEUED', 'RUNNING')`,
		jobID, string(t)).Scan(&id)
	switch {
	case err == nil:
		// The startup reconciler reset this row for the retry; reuse it.
	case errors.Is(err, pgx.ErrNoRows):
		if id, err = newTaskID(); err != nil {
			return nil, false, fmt.Errorf("task id: %w", err)
		}
		if err := d.Tasks.CreateTx(ctx, d.Pool, id, t, nil, jobID); err != nil {
			if errors.Is(err, postgres.ErrConflict) {
				return nil, false, nil
			}
			return nil, false, err
		}
	default:
		return nil, false, fmt.Errorf("find task of job %d: %w", jobID, err)
	}
	if attempt > 1 {
		if _, err := d.Pool.Exec(ctx, `UPDATE tasks SET attempt = $2 WHERE id = $1`, id, attempt); err != nil {
			return nil, false, fmt.Errorf("set task attempt: %w", err)
		}
	}
	if err := d.Tasks.Start(ctx, id); err != nil {
		return nil, false, fmt.Errorf("start task %s: %w", id, err)
	}
	return &periodicTask{tasks: d.Tasks, id: id}, true, nil
}

// finish writes the terminal status: COMPLETED with processed = n, or FAILED
// with runErr's message.
func (p *periodicTask) finish(ctx context.Context, n int64, runErr error) {
	if p == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if runErr != nil {
		msg := runErr.Error()
		_ = p.tasks.Finish(ctx, p.id, domain.TaskFailed, &msg)
		return
	}
	_ = p.tasks.Progress(ctx, p.id, n, n, "")
	_ = p.tasks.Finish(ctx, p.id, domain.TaskCompleted, nil)
}

// ---- AUDIT_VERIFY ----

// AuditVerifyArgsVersion is the current AuditVerifyArgs schema version.
const AuditVerifyArgsVersion = 1

// KindAuditVerify is the stable River kind for audit chain verification.
const KindAuditVerify = "audit_verify"

// AuditVerifyArgs are the arguments of an audit verification job (task-backed,
// domain.TaskTypeAuditVerify).
type AuditVerifyArgs struct {
	V      int    `json:"v"`
	TaskID string `json:"task_id"`
}

// Version returns the args schema version.
func (a AuditVerifyArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (AuditVerifyArgs) Kind() string { return KindAuditVerify }

// WithTaskID returns a copy of the args carrying the service-generated task id.
func (a AuditVerifyArgs) WithTaskID(id string) Args {
	a.TaskID = id
	return a
}

// AuditVerifyWorker recomputes the audit chain. An intact chain completes the
// task; a broken one fails it with "audit chain broken at id N" and is never
// retried.
type AuditVerifyWorker struct {
	river.WorkerDefaults[AuditVerifyArgs]
	deps Deps
}

// NewAuditVerifyWorker builds the worker. d.AuditStore and d.Projection are required.
func NewAuditVerifyWorker(d Deps) *AuditVerifyWorker { return &AuditVerifyWorker{deps: d} }

// Work implements river.Worker.
func (w *AuditVerifyWorker) Work(ctx context.Context, job *river.Job[AuditVerifyArgs]) error {
	return DispatchVersion(job.Args, map[int]func(AuditVerifyArgs) error{
		1: func(a AuditVerifyArgs) error { return w.verifyV1(ctx, job, a) },
	})
}

func (w *AuditVerifyWorker) verifyV1(ctx context.Context, job *river.Job[AuditVerifyArgs], a AuditVerifyArgs) error {
	if a.TaskID == "" {
		return NewOwnError(errors.New("audit verify job has no task id"))
	}
	proj := w.deps.Projection
	if CancelRequested(ctx) {
		return FinishCancelled(ctx, proj, job, a.TaskID)
	}
	if err := proj.Start(ctx, a.TaskID); err != nil {
		return fmt.Errorf("start task %s: %w", a.TaskID, err)
	}

	brokenAt, err := w.deps.AuditStore.Verify(ctx)
	switch {
	case CancelRequested(ctx):
		return FinishCancelled(ctx, proj, job, a.TaskID)
	case ctx.Err() != nil:
		return ctx.Err() // shutdown: let River retry
	case brokenAt != nil:
		msg := fmt.Sprintf("audit chain broken at id %d", *brokenAt)
		if err != nil {
			msg = err.Error()
		}
		return Finish(ctx, proj, job, a.TaskID, domain.TaskFailed, &msg)
	case err != nil:
		return fmt.Errorf("verify audit chain: %w", err) // transient: retry
	}
	return Finish(ctx, proj, job, a.TaskID, domain.TaskCompleted, nil)
}

// ---- audit retention ----

// AuditRetentionArgsVersion is the current AuditRetentionArgs schema version.
const AuditRetentionArgsVersion = 1

// KindAuditRetention is the stable River kind for the audit retention purge.
const KindAuditRetention = "audit_retention"

// AuditRetentionArgs are the arguments of the retention purge. It is a
// periodic job, so it has no task row.
type AuditRetentionArgs struct {
	V int `json:"v"`
	// RetentionDays overrides the audit.retentionDays setting when > 0.
	RetentionDays int `json:"retention_days,omitempty"`
}

// Version returns the args schema version.
func (a AuditRetentionArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (AuditRetentionArgs) Kind() string { return KindAuditRetention }

// AuditRetentionWorker purges audit rows older than audit.retentionDays,
// writing the chain checkpoint (via audit.Store.Purge) and then an AUDIT_PURGE
// row. Nothing purged means nothing recorded.
type AuditRetentionWorker struct {
	river.WorkerDefaults[AuditRetentionArgs]
	deps Deps
	now  func() time.Time
}

// NewAuditRetentionWorker builds the worker. d.AuditStore is required;
// d.Settings (optional) supplies audit.retentionDays.
func NewAuditRetentionWorker(d Deps) *AuditRetentionWorker {
	return &AuditRetentionWorker{deps: d, now: time.Now}
}

// Work implements river.Worker.
func (w *AuditRetentionWorker) Work(ctx context.Context, job *river.Job[AuditRetentionArgs]) error {
	return DispatchVersion(job.Args, map[int]func(AuditRetentionArgs) error{
		1: func(a AuditRetentionArgs) error { return w.purgeV1(ctx, job, a) },
	})
}

func (w *AuditRetentionWorker) log() *slog.Logger {
	if w.deps.Logger != nil {
		return w.deps.Logger
	}
	return slog.Default()
}

func (w *AuditRetentionWorker) retentionDays(ctx context.Context, a AuditRetentionArgs) (int, error) {
	days := int(domain.DefaultAuditRetentionDays)
	switch {
	case a.RetentionDays > 0:
		days = a.RetentionDays
	case w.deps.Settings != nil:
		s, err := w.deps.Settings.Load(ctx)
		if err != nil {
			return 0, fmt.Errorf("load settings: %w", err)
		}
		days = int(s.Audit.RetentionDays)
	}
	return max(days, int(domain.MinAuditRetentionDays)), nil
}

func (w *AuditRetentionWorker) purgeV1(ctx context.Context, job *river.Job[AuditRetentionArgs], a AuditRetentionArgs) (err error) {
	days, err := w.retentionDays(ctx, a)
	if err != nil {
		return err
	}
	pt, ok, err := beginPeriodicTask(ctx, w.deps, domain.TaskTypeAuditRetentionPurge, job.ID, job.Attempt)
	if err != nil {
		return err
	}
	if !ok {
		w.log().InfoContext(ctx, "audit retention skipped: a run is already active")
		return nil
	}
	var n int64
	defer func() { pt.finish(ctx, n, err) }()

	cutoff := w.now().Add(-time.Duration(days) * 24 * time.Hour)
	n, err = w.deps.AuditStore.Purge(ctx, cutoff)
	if err != nil {
		return fmt.Errorf("purge audit log: %w", err)
	}
	if n == 0 {
		return nil
	}
	if err := NewAuditRecorder(w.deps.AuditStore).Record(ctx, audit.ActionAuditPurge, map[string]any{
		"count":         n,
		"retentionDays": days,
	}); err != nil {
		// The purge and its checkpoint are committed; retrying would only
		// purge nothing. Log and move on.
		w.log().WarnContext(ctx, "audit purge event failed", "error", err)
	}
	w.log().InfoContext(ctx, "purged audit log", "count", n, "retention_days", days)
	return nil
}

// ---- registration ----

// RegisterAuditWorkers adds the audit verify and retention workers.
func RegisterAuditWorkers(w *river.Workers, d Deps) error {
	if d.AuditStore == nil {
		return errors.New("jobs: audit workers need AuditStore")
	}
	if d.Projection == nil {
		return errors.New("jobs: AuditVerifyWorker needs Projection")
	}
	if err := river.AddWorkerSafely(w, NewAuditVerifyWorker(d)); err != nil {
		return err
	}
	return river.AddWorkerSafely(w, NewAuditRetentionWorker(d))
}

// AuditRetentionInterval is the fixed schedule of the retention purge: daily.
const AuditRetentionInterval = 24 * time.Hour

// BuildAuditRetentionJob returns the periodic retention job. The window is
// read from the settings at run time.
func BuildAuditRetentionJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(AuditRetentionInterval),
		func() (river.JobArgs, *river.InsertOpts) {
			return AuditRetentionArgs{V: AuditRetentionArgsVersion}, &river.InsertOpts{Queue: QueueDefault}
		},
		&river.PeriodicJobOpts{ID: PeriodicAuditRetentionID},
	)
}
