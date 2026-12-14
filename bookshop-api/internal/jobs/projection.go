package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ProgressInterval is the minimum spacing between two progress writes for one
// task. Calls in between only remember the latest value; Finish flushes it.
const ProgressInterval = 500 * time.Millisecond

// Projection keeps the user-visible tasks row in step with the River job that
// does the work. River owns execution (retries, rescue, cancellation); the
// tasks row is the stable, wire-facing projection of it (data-model.md Task).
//
// Both directions are atomic: Submit inserts the River job and the task row in
// one transaction, and Finish writes the terminal task row and completes the
// River job in one transaction, so the two can never diverge.
//
// Safe for concurrent use.
type Projection struct {
	pool   *pgxpool.Pool
	tasks  *postgres.TaskStore
	client *river.Client[pgx.Tx] // insert-capable; need not be started

	now          func() time.Time
	beforeCommit func() error // test seam: runs after the writes, before Commit in Finish

	mu       sync.Mutex
	progress map[string]*progressState
	pub      TaskPublisher // nil: no push
}

// TaskPublisher announces a task resource to connected clients
// (/queue/task-progress, plus the library-scan alias). *push.Hub satisfies it
// via EmitTaskProgress; the hub coalesces per connection (last per task id
// wins within 500 ms) and delivers best-effort, so errors are ignored.
type TaskPublisher interface {
	EmitTaskProgress(taskID string, payload any) error
}

// SetPublisher wires push delivery. Call before workers start.
func (p *Projection) SetPublisher(pub TaskPublisher) {
	p.mu.Lock()
	p.pub = pub
	p.mu.Unlock()
}

// Publish announces the committed state of taskID (the unchanged REST task
// resource). It must only be called after the state it reports has committed;
// every Projection write calls it itself, so use it directly only for writes
// made elsewhere (e.g. SubmitTx callers, after their commit). A nil publisher
// or a lookup failure is a silent no-op: push is best-effort.
func (p *Projection) Publish(ctx context.Context, taskID string) {
	p.mu.Lock()
	pub := p.pub
	p.mu.Unlock()
	if pub == nil {
		return
	}
	t, err := p.tasks.ByID(ctx, taskID)
	if err != nil {
		return
	}
	_ = pub.EmitTaskProgress(taskID, TaskResource(t))
}

// TaskResource maps a task onto the wire resource, field-for-field the same
// as GET /tasks/{id} (handler.taskToDTO; guarded by TestTaskResourceMatchesREST).
func TaskResource(t *domain.Task) dto.Task {
	return dto.Task{
		ID: t.ID, Type: string(t.Type), Status: string(t.Status), LibraryID: t.LibraryID,
		Progress: dto.TaskProgress{
			Processed: t.Progress.Processed, Total: t.Progress.Total, CurrentFile: t.Progress.CurrentFile,
		},
		StartedAt: dto.NewTime(t.StartedAt), FinishedAt: dto.PtrTime(t.FinishedAt), Error: t.Error,
	}
}

type progressState struct {
	lastWrite time.Time
	written   bool
	pending   *progressValue // latest value not yet written, nil when flushed
}

type progressValue struct {
	processed, total int64
	currentFile      string
}

// NewProjection builds a Projection. client is only used for InsertTx, so an
// insert-only client (river.Config{}) or the service's started client both
// work.
func NewProjection(pool *pgxpool.Pool, tasks *postgres.TaskStore, client *river.Client[pgx.Tx]) *Projection {
	return &Projection{
		pool: pool, tasks: tasks, client: client,
		now:      time.Now,
		progress: map[string]*progressState{},
	}
}

// NewInsertClient returns an insert-only River client on the pool, for
// callers that need a Projection without running workers.
func NewInsertClient(pool *pgxpool.Pool) (*river.Client[pgx.Tx], error) {
	return river.NewClient(riverpgxv5.New(pool), &river.Config{})
}

// SubmitTx inserts the River job and the QUEUED task row (attempt 1) inside
// the caller's transaction and returns the job id. If a run of the same type
// is already queued or running it returns ErrAlreadyRunning; the failed
// statement has aborted the transaction, so the caller must roll back (which
// also removes the just-inserted River job).
func (p *Projection) SubmitTx(ctx context.Context, tx pgx.Tx, taskID string, t domain.TaskType,
	libraryID *int64, args river.JobArgs, opts *river.InsertOpts) (int64, error) {
	res, err := p.client.InsertTx(ctx, tx, args, opts)
	if err != nil {
		return 0, fmt.Errorf("insert %s job: %w", args.Kind(), err)
	}
	if err := p.tasks.CreateTx(ctx, tx, taskID, t, libraryID, res.Job.ID); err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			return 0, ErrAlreadyRunning
		}
		return 0, err
	}
	return res.Job.ID, nil
}

// Submit runs SubmitTx in its own transaction and returns the committed task.
func (p *Projection) Submit(ctx context.Context, taskID string, t domain.TaskType,
	libraryID *int64, args river.JobArgs, opts *river.InsertOpts) (*domain.Task, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin submit: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := p.SubmitTx(ctx, tx, taskID, t, libraryID, args, opts); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit submit: %w", err)
	}
	p.Publish(ctx, taskID) // after commit
	return p.tasks.ByID(ctx, taskID)
}

// Start marks the task RUNNING (and stamps started_at) and resets the
// progress throttle for it.
func (p *Projection) Start(ctx context.Context, taskID string) error {
	p.mu.Lock()
	delete(p.progress, taskID)
	p.mu.Unlock()
	if err := p.tasks.Start(ctx, taskID); err != nil {
		return err
	}
	p.Publish(ctx, taskID)
	return nil
}

// Progress records live counters, writing to the database at most once per
// ProgressInterval per task. Skipped values are remembered and flushed by
// Finish, so the final counters are always exact.
func (p *Projection) Progress(ctx context.Context, taskID string, processed, total int64, currentFile string) error {
	v := progressValue{processed, total, currentFile}
	now := p.now()

	p.mu.Lock()
	st := p.progress[taskID]
	if st == nil {
		st = &progressState{}
		p.progress[taskID] = st
	}
	if st.written && now.Sub(st.lastWrite) < ProgressInterval {
		st.pending = &v
		p.mu.Unlock()
		return nil
	}
	// Claim the slot before releasing the lock so concurrent callers throttle.
	st.written, st.lastWrite, st.pending = true, now, nil
	p.mu.Unlock()

	if err := p.tasks.Progress(ctx, taskID, v.processed, v.total, v.currentFile); err != nil {
		p.mu.Lock()
		st.pending = &v // not persisted; let Finish retry it
		p.mu.Unlock()
		return err
	}
	p.Publish(ctx, taskID)
	return nil
}

// takePending removes the task's throttle state and returns its unflushed value.
func (p *Projection) takePending(taskID string) *progressValue {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.progress[taskID]
	delete(p.progress, taskID)
	if st == nil {
		return nil
	}
	return st.pending
}

// Finish flushes any throttled progress, writes the terminal task status and
// completes the River job, all in one transaction. status must be terminal.
// Call it from inside a River worker's Work (JobCompleteTx needs the worker
// context); the worker should then return nil.
//
// On error nothing is committed: the task stays as it was and the River job
// stays running, so River's normal retry/rescue applies.
func Finish[A river.JobArgs](ctx context.Context, p *Projection, job *river.Job[A],
	taskID string, status domain.TaskStatus, errMsg *string) error {
	if !status.Terminal() {
		return fmt.Errorf("finish task %s: %q is not terminal", taskID, status)
	}
	pending := p.takePending(taskID)

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin finish: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if pending != nil {
		if _, err := tx.Exec(ctx,
			`UPDATE tasks SET processed = $2, total = $3, current_file = $4 WHERE id = $1`,
			taskID, pending.processed, pending.total, pending.currentFile); err != nil {
			return fmt.Errorf("flush progress: %w", err)
		}
	}
	if err := p.tasks.FinishTx(ctx, tx, taskID, status, errMsg); err != nil {
		return fmt.Errorf("finish task %s: %w", taskID, err)
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return fmt.Errorf("complete job %d: %w", job.ID, err)
	}
	if p.beforeCommit != nil {
		if err := p.beforeCommit(); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit finish: %w", err)
	}
	p.Publish(ctx, taskID) // after commit: the terminal state is never lost to coalescing
	return nil
}
