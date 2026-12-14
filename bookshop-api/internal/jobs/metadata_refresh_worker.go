package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// MetadataRefreshArgsVersion is the current MetadataRefreshArgs schema version.
const MetadataRefreshArgsVersion = 1

// KindMetadataRefresh is the stable River kind of a METADATA_REFRESH job.
const KindMetadataRefresh = "metadata_refresh"

// MetadataRefreshArgs are the arguments of a refresh job: the run option
// snapshot (A38). The books to process live in the ledger, not here.
type MetadataRefreshArgs struct {
	V      int               `json:"v"`
	TaskID string            `json:"task_id"`
	Run    enrich.RefreshRun `json:"run"`
}

// Version returns the args schema version.
func (a MetadataRefreshArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (MetadataRefreshArgs) Kind() string { return KindMetadataRefresh }

// WithTaskID returns a copy of the args carrying the generated task id.
func (a MetadataRefreshArgs) WithTaskID(id string) Args {
	a.TaskID = id
	return a
}

// MetadataRefreshQueue is the enrich.RefreshQueue over the task projection.
type MetadataRefreshQueue struct{ proj *Projection }

// NewMetadataRefreshQueue binds the queue to the service's projection
// (RiverService.Projection()).
func NewMetadataRefreshQueue(p *Projection) *MetadataRefreshQueue {
	return &MetadataRefreshQueue{proj: p}
}

var _ enrich.RefreshQueue = (*MetadataRefreshQueue)(nil)

// SubmitRefreshTx inserts the METADATA_REFRESH River job and QUEUED task row in
// tx (Projection.SubmitTx) and returns the task id. A one-active-per-type
// violation is enrich.ErrRefreshAlreadyRunning.
func (q *MetadataRefreshQueue) SubmitRefreshTx(ctx context.Context, tx pgx.Tx, libraryID *int64, run enrich.RefreshRun) (string, error) {
	id, err := newTaskID()
	if err != nil {
		return "", fmt.Errorf("task id: %w", err)
	}
	args := MetadataRefreshArgs{V: MetadataRefreshArgsVersion, TaskID: id, Run: run}
	_, err = q.proj.SubmitTx(ctx, tx, id, domain.TaskTypeMetadataRefresh, libraryID, args,
		&river.InsertOpts{MaxAttempts: MaxAttempts, Queue: QueueDefault})
	switch {
	case errors.Is(err, ErrAlreadyRunning):
		return "", enrich.ErrRefreshAlreadyRunning
	case err != nil:
		return "", err
	}
	return id, nil
}

// PublishTask announces the committed task to push clients (enrich.StartRefresh
// calls it after the enqueue transaction commits).
func (q *MetadataRefreshQueue) PublishTask(ctx context.Context, taskID string) {
	q.proj.Publish(ctx, taskID)
}

// MetadataRefreshDeps are the collaborators of the refresh worker beyond Deps.
type MetadataRefreshDeps struct {
	// Service runs each item (ProcessItem); Service.Providers is the registry
	// source read once per run (A38).
	Service   *enrich.Service
	Ledger    *postgres.RefreshLedger
	Proposals *postgres.ProposalStore
	// Events receives one batched BooksUpdated per library after the items
	// that applied changes; nil disables the announcements.
	Events enrich.BookEvents
	// Clock is the time seam for the open-breaker wait (A41); nil is the system
	// clock. Tests pass the same fake clock as their provider Manager.
	Clock provider.Clock
	// BatchSize is the PENDING pull size; 0 means 50.
	BatchSize int
}

// MetadataRefreshWorker runs METADATA_REFRESH jobs over the resume ledger.
type MetadataRefreshWorker struct {
	river.WorkerDefaults[MetadataRefreshArgs]
	deps Deps
	md   MetadataRefreshDeps
}

// NewMetadataRefreshWorker builds the worker. d.Projection and d.Pool are
// required.
func NewMetadataRefreshWorker(d Deps, md MetadataRefreshDeps) *MetadataRefreshWorker {
	return &MetadataRefreshWorker{deps: d, md: md}
}

// RegisterMetadataRefreshWorker adds the worker to the River registry.
func RegisterMetadataRefreshWorker(w *river.Workers, d Deps, md MetadataRefreshDeps) error {
	if d.Projection == nil || d.Pool == nil {
		return errors.New("jobs: MetadataRefreshWorker needs Projection and Pool")
	}
	if md.Service == nil || md.Ledger == nil {
		return errors.New("jobs: MetadataRefreshWorker needs Service and Ledger")
	}
	rw := NewMetadataRefreshWorker(d, md)
	if err := river.AddWorkerSafely(w, rw); err != nil {
		return err
	}
	return river.AddWorkerSafely(w, &MetadataAutoEnrichWorker{inner: rw})
}

// maxBreakerWaits is the number of consecutive full-open waits without a
// single answering provider after which the rest of the run ends (A41).
const maxBreakerWaits = 3

// minBreakerWait is the shortest open-breaker wait (A74).
const minBreakerWait = time.Minute

// Work implements river.Worker: purge expired proposals, resume the ledger
// (PENDING rows in book order, 50 at a time), process each book, report
// progress through the projection, announce applied books in batches and
// finish the task. Cancel stops between items and keeps the PENDING rows
// (A15); a shutdown hands the job back to River, which resumes from the ledger.
func (w *MetadataRefreshWorker) Work(ctx context.Context, job *river.Job[MetadataRefreshArgs]) error {
	return DispatchVersion(job.Args, map[int]func(MetadataRefreshArgs) error{
		1: func(a MetadataRefreshArgs) error { return w.runV1(ctx, job, a) },
	})
}

func (w *MetadataRefreshWorker) log() *slog.Logger {
	if w.deps.Logger != nil {
		return w.deps.Logger
	}
	return slog.Default()
}

func (w *MetadataRefreshWorker) clock() provider.Clock {
	if w.md.Clock != nil {
		return w.md.Clock
	}
	return provider.SystemClock
}

// refreshRun holds the mutable state of one Work call.
type refreshRun struct {
	w      *MetadataRefreshWorker
	ctx    context.Context
	taskID string
	// finish ends the task with a terminal status; cancelled ends it
	// CANCELLED. Closures keep the loop independent of the River args type
	// (METADATA_REFRESH and METADATA_AUTO_ENRICH share it).
	finish    func(ctx context.Context, status domain.TaskStatus) error
	cancelled func() error
	total     int64
	processed int64
	// announce collects applied book ids per library until the next flush.
	announce map[int64][]int64
}

func (r *refreshRun) progress() {
	if err := r.w.deps.Projection.Progress(r.ctx, r.taskID, r.processed, r.total, ""); err != nil {
		r.w.log().DebugContext(r.ctx, "refresh progress update failed", "task_id", r.taskID, "error", err)
	}
}

// flush sends the collected BooksUpdated pushes, one call per library. It runs
// after the items committed and on a context that survives a cancel.
func (r *refreshRun) flush() {
	if r.w.md.Events != nil {
		ctx := context.WithoutCancel(r.ctx)
		libs := make([]int64, 0, len(r.announce))
		for lib := range r.announce {
			libs = append(libs, lib)
		}
		slices.Sort(libs)
		for _, lib := range libs {
			r.w.md.Events.BooksUpdated(ctx, lib, r.announce[lib]...)
		}
	}
	clear(r.announce)
}

// stop is the exit for a done context: cancel finishes the task CANCELLED, a
// shutdown returns the context error so River retries and the ledger resumes.
func (r *refreshRun) stop() error {
	r.flush()
	if CancelRequested(r.ctx) {
		return r.cancelled()
	}
	return r.ctx.Err()
}

func (w *MetadataRefreshWorker) runV1(ctx context.Context, job *river.Job[MetadataRefreshArgs], a MetadataRefreshArgs) error {
	proj := w.deps.Projection
	return w.runLedger(ctx, job.Attempt, a.TaskID, a.Run, &refreshRun{
		w: w, ctx: ctx, taskID: a.TaskID,
		finish: func(c context.Context, st domain.TaskStatus) error {
			return Finish(c, proj, job, a.TaskID, st, nil)
		},
		cancelled: func() error { return FinishCancelled(ctx, proj, job, a.TaskID) },
	})
}

// runLedger is the shared run loop over the resume ledger of taskID.
func (w *MetadataRefreshWorker) runLedger(ctx context.Context, attempt int, taskID string, run enrich.RefreshRun, r *refreshRun) error {
	if taskID == "" {
		return NewOwnError(errors.New("metadata refresh job has no task id"))
	}
	proj := w.deps.Projection
	r.announce = map[int64][]int64{}

	// A retry after a crash: the task row describes THIS attempt. Counters are
	// kept (they are rewritten from the ledger below).
	if attempt > 1 {
		if _, err := w.deps.Pool.Exec(ctx,
			`UPDATE tasks SET attempt = $2, status = 'RUNNING', error = NULL, finished_at = NULL
			  WHERE id = $1 AND status IN ('QUEUED', 'RUNNING')`, taskID, attempt); err != nil {
			return fmt.Errorf("reset task %s for attempt %d: %w", taskID, attempt, err)
		}
	}
	if CancelRequested(ctx) {
		return r.cancelled()
	}
	if err := proj.Start(ctx, taskID); err != nil {
		return fmt.Errorf("start task %s: %w", taskID, err)
	}

	if w.md.Proposals != nil {
		// Wall clock on purpose: proposal expiry is a database timestamp.
		if _, err := w.md.Proposals.PurgeExpiredProposals(ctx, time.Now()); err != nil {
			if ctx.Err() != nil {
				return r.stop()
			}
			return fmt.Errorf("purge expired proposals: %w", err)
		}
	}

	// One provider snapshot for the whole run (A38).
	var reg *provider.Registry
	if w.md.Service != nil && w.md.Service.Providers != nil {
		var err error
		if reg, err = w.md.Service.Providers.Registry(ctx); err != nil {
			if ctx.Err() != nil {
				return r.stop()
			}
			return fmt.Errorf("provider registry: %w", err)
		}
	}

	total, done, err := w.md.Ledger.CountRefreshItems(ctx, taskID)
	if err != nil {
		if ctx.Err() != nil {
			return r.stop()
		}
		return err
	}
	r.total, r.processed = total, done
	r.progress()

	batch := w.md.BatchSize
	if batch <= 0 {
		batch = 50
	}
	waits := 0
	for {
		ids, err := w.md.Ledger.PendingRefreshItems(ctx, taskID, batch)
		if err != nil {
			if ctx.Err() != nil {
				return r.stop()
			}
			return err
		}
		if len(ids) == 0 {
			break
		}
		// An auto-enrich run can grow while it runs (rows appended by
		// QueueAutoEnrich), so the total is re-read per batch.
		if total, _, err := w.md.Ledger.CountRefreshItems(ctx, taskID); err == nil && total > r.total {
			r.total = total
			r.progress()
		}
		for _, id := range ids {
			if ctx.Err() != nil {
				return r.stop()
			}

			// A41: with every enabled provider's breaker open, wait for the
			// earliest half-open; after three waits without any answer the rest
			// of the run ends PROVIDER_UNAVAILABLE.
			if reg != nil {
				if earliest, open := reg.AllOpen(w.clock().Now()); open {
					if waits >= maxBreakerWaits {
						n, err := w.md.Ledger.FinishPendingRefreshItems(ctx, taskID, domain.RefreshProviderUnavailable)
						if err != nil {
							if ctx.Err() != nil {
								return r.stop()
							}
							return err
						}
						r.processed += n
						r.progress()
						return w.complete(r)
					}
					d := max(earliest.Sub(w.clock().Now()), minBreakerWait)
					select {
					case <-w.clock().After(d):
					case <-ctx.Done():
						return r.stop()
					}
					waits++
				}
			}

			res, err := w.md.Service.ProcessItem(ctx, enrich.ItemInput{TaskID: taskID, BookID: id, Run: run, Registry: reg})
			switch {
			case err == nil:
			case ctx.Err() != nil:
				return r.stop()
			case errors.Is(err, enrich.ErrItemNotPending):
				continue // another delivery already finished this row
			default:
				// The item transaction rolled back. Record FAILED so the run
				// moves on instead of retrying one book forever.
				w.log().ErrorContext(ctx, "metadata refresh item failed", "task_id", taskID, "book_id", id, "error", err)
				if ferr := w.md.Ledger.FinishRefreshItem(ctx, taskID, id, domain.RefreshFailed); ferr != nil && !errors.Is(ferr, postgres.ErrNotFound) {
					if ctx.Err() != nil {
						return r.stop()
					}
					return ferr
				}
				res = enrich.ItemResult{Outcome: domain.RefreshFailed}
			}

			r.processed++
			if res.Outcome != domain.RefreshProviderUnavailable {
				waits = 0
			}
			if res.Outcome == domain.RefreshApplied && res.LibraryID != 0 {
				r.announce[res.LibraryID] = append(r.announce[res.LibraryID], id)
			}
			r.progress()
		}
		r.flush()
	}
	return w.complete(r)
}

// complete flushes the pushes and finishes the task COMPLETED.
func (w *MetadataRefreshWorker) complete(r *refreshRun) error {
	r.flush()
	if err := r.finish(r.ctx, domain.TaskCompleted); err != nil {
		if r.ctx.Err() != nil {
			return r.stop()
		}
		return err
	}
	return nil
}

// KindMetadataAutoEnrich is the stable River kind of a METADATA_AUTO_ENRICH job.
const KindMetadataAutoEnrich = "metadata_auto_enrich"

// MetadataAutoEnrichArgsVersion is the current MetadataAutoEnrichArgs version.
const MetadataAutoEnrichArgsVersion = 1

// MetadataAutoEnrichArgs are the arguments of an auto-enrich job (A13): the run
// snapshot, like a refresh. The books live in the ledger and grow while the
// run is active.
type MetadataAutoEnrichArgs struct {
	V      int               `json:"v"`
	TaskID string            `json:"task_id"`
	Run    enrich.RefreshRun `json:"run"`
}

// Version returns the args schema version.
func (a MetadataAutoEnrichArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (MetadataAutoEnrichArgs) Kind() string { return KindMetadataAutoEnrich }

// WithTaskID returns a copy of the args carrying the generated task id.
func (a MetadataAutoEnrichArgs) WithTaskID(id string) Args {
	a.TaskID = id
	return a
}

var _ enrich.AutoEnrichQueue = (*MetadataRefreshQueue)(nil)

// SubmitAutoEnrichTx inserts the METADATA_AUTO_ENRICH job and QUEUED task row
// in tx. The one-active-per-type index makes a second active auto run
// enrich.ErrAutoEnrichActive; it never conflicts with METADATA_REFRESH (A13).
func (q *MetadataRefreshQueue) SubmitAutoEnrichTx(ctx context.Context, tx pgx.Tx, run enrich.RefreshRun) (string, error) {
	id, err := newTaskID()
	if err != nil {
		return "", fmt.Errorf("task id: %w", err)
	}
	args := MetadataAutoEnrichArgs{V: MetadataAutoEnrichArgsVersion, TaskID: id, Run: run}
	_, err = q.proj.SubmitTx(ctx, tx, id, domain.TaskTypeMetadataAutoEnrich, nil, args,
		&river.InsertOpts{MaxAttempts: MaxAttempts, Queue: QueueDefault})
	switch {
	case errors.Is(err, ErrAlreadyRunning):
		return "", enrich.ErrAutoEnrichActive
	case err != nil:
		return "", err
	}
	return id, nil
}

// MetadataAutoEnrichWorker runs METADATA_AUTO_ENRICH jobs. It is the refresh
// worker's loop over its own task, so it shares the process-wide provider
// manager (limiters, breakers) through the same enrich.Service.
type MetadataAutoEnrichWorker struct {
	river.WorkerDefaults[MetadataAutoEnrichArgs]
	inner *MetadataRefreshWorker
}

// Work implements river.Worker.
func (w *MetadataAutoEnrichWorker) Work(ctx context.Context, job *river.Job[MetadataAutoEnrichArgs]) error {
	return DispatchVersion(job.Args, map[int]func(MetadataAutoEnrichArgs) error{
		1: func(a MetadataAutoEnrichArgs) error {
			proj := w.inner.deps.Projection
			return w.inner.runLedger(ctx, job.Attempt, a.TaskID, a.Run, &refreshRun{
				w: w.inner, ctx: ctx, taskID: a.TaskID,
				finish: func(c context.Context, st domain.TaskStatus) error {
					return Finish(c, proj, job, a.TaskID, st, nil)
				},
				cancelled: func() error { return FinishCancelled(ctx, proj, job, a.TaskID) },
			})
		},
	})
}
