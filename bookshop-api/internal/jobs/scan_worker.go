package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// LibraryScanWorker runs LIBRARY_SCAN jobs on top of the existing scanner.
//
// The scanner is reused unchanged, so its zero-file guard (zero files found
// where books already exist -> ErrLibraryUnreachable, nothing touched) and
// unreachable-path guard still apply; that error is an own error and ends the
// task FAILED without a retry (A19).
type LibraryScanWorker struct {
	river.WorkerDefaults[ScanArgs]
	deps   Deps
	locker LibraryLocker
	// onSuccess is called after a scan completed without error (see
	// WithScanSucceeded).
	onSuccess func(libraryID int64)
}

// LibraryLocker serialises scans against the watcher and against scans in
// other processes. watcher.LibraryLock satisfies it. TryLock must not block:
// ok=false means another holder owns the library.
type LibraryLocker interface {
	TryLock(ctx context.Context, libraryID int64) (release func(), ok bool, err error)
}

// ScanWorkerOption customises NewLibraryScanWorker.
type ScanWorkerOption func(*LibraryScanWorker)

// WithLibraryLocker makes the worker hold l for the duration of each scan.
// nil keeps the unlocked behavior.
func WithLibraryLocker(l LibraryLocker) ScanWorkerOption {
	return func(w *LibraryScanWorker) { w.locker = l }
}

// WithScanSucceeded registers f to be called with the library id after each
// scan that completed without error. The watcher uses it to clear the
// mass-disappearance latch (FR-W-08: the latch holds until a full scan
// succeeds). f runs after the lock is still held and must not block.
func WithScanSucceeded(f func(libraryID int64)) ScanWorkerOption {
	return func(w *LibraryScanWorker) { w.onSuccess = f }
}

// scanBusyRetry is how long a scan waits before retrying when the library is
// locked by another scan or process.
const scanBusyRetry = 5 * time.Second

// NewLibraryScanWorker builds the worker. d.Scanner, d.Libraries and
// d.Projection must be set.
func NewLibraryScanWorker(d Deps, opts ...ScanWorkerOption) *LibraryScanWorker {
	w := &LibraryScanWorker{deps: d}
	for _, o := range opts {
		o(w)
	}
	return w
}

// RegisterDefaultWorkers registers the built-in workers: LibraryScanWorker, plus the cleanup
// worker when d.Books is set and the rescan worker when d.Submitter is set.
// jobs.New calls it when Config.RegisterWorkers is nil and both Scanner and
// Libraries are provided.
func RegisterDefaultWorkers(w *river.Workers, d Deps) error {
	return registerDefaultWorkers(w, d, nil)
}

// RegisterWorkersWithLock is RegisterDefaultWorkers plus the LibrarySyncWorker
// (watcher change sets, FR-W-13), with the scan and sync workers both holding
// l per library (A73) so they serialise against each other and against the
// watcher's event gate. It is a Config.RegisterWorkers hook body.
func RegisterWorkersWithLock(w *river.Workers, d Deps, l LibraryLocker, scanOpts ...ScanWorkerOption) error {
	if err := registerDefaultWorkers(w, d, l, scanOpts...); err != nil {
		return err
	}
	// The sync worker must not look like a scan to the watcher's event gate
	// (it would drop the events that arrive while it runs). A locker that
	// offers TryLockQuiet (watcher.LibraryLock) is used through it.
	sl := l
	if q, ok := l.(interface {
		TryLockQuiet(ctx context.Context, libraryID int64) (func(), bool, error)
	}); ok {
		sl = quietLocker{q}
	}
	return RegisterLibrarySyncWorker(w, d, WithSyncLocker(sl))
}

// quietLocker adapts TryLockQuiet to LibraryLocker.
type quietLocker struct {
	q interface {
		TryLockQuiet(ctx context.Context, libraryID int64) (func(), bool, error)
	}
}

func (k quietLocker) TryLock(ctx context.Context, libraryID int64) (func(), bool, error) {
	return k.q.TryLockQuiet(ctx, libraryID)
}

func registerDefaultWorkers(w *river.Workers, d Deps, l LibraryLocker, scanOpts ...ScanWorkerOption) error {
	if d.Scanner == nil || d.Libraries == nil {
		return errors.New("jobs: LibraryScanWorker needs Scanner and Libraries")
	}
	if err := river.AddWorkerSafely(w, NewLibraryScanWorker(d, append([]ScanWorkerOption{WithLibraryLocker(l)}, scanOpts...)...)); err != nil {
		return err
	}
	if d.Books != nil {
		if err := RegisterCleanupWorker(w, d); err != nil {
			return err
		}
	}
	if d.Submitter != nil {
		if err := RegisterRescanWorker(w, d); err != nil {
			return err
		}
	}
	if d.AuditStore != nil {
		return RegisterAuditWorkers(w, d)
	}
	return nil
}

// Work implements river.Worker.
func (w *LibraryScanWorker) Work(ctx context.Context, job *river.Job[ScanArgs]) error {
	args := job.Args
	return DispatchVersion(args, map[int]func(ScanArgs) error{
		1: func(a ScanArgs) error { return w.scanV1(ctx, job, a) },
	})
}

func (w *LibraryScanWorker) log() *slog.Logger {
	if w.deps.Logger != nil {
		return w.deps.Logger
	}
	return slog.Default()
}

func (w *LibraryScanWorker) fail(ctx context.Context, job *river.Job[ScanArgs], taskID, msg string) error {
	return Finish(ctx, w.deps.Projection, job, taskID, domain.TaskFailed, &msg)
}

func (w *LibraryScanWorker) scanV1(ctx context.Context, job *river.Job[ScanArgs], a ScanArgs) error {
	taskID := a.TaskID
	if taskID == "" {
		// Nothing to project onto; retrying cannot help.
		return NewOwnError(errors.New("scan job has no task id"))
	}
	proj := w.deps.Projection

	// Hold the library lock for the whole scan (released on return, error or
	// panic). A busy library is not a failure: snooze and try again.
	if w.locker != nil {
		release, ok, err := w.locker.TryLock(ctx, a.LibraryID)
		if err != nil {
			return fmt.Errorf("lock library %d: %w", a.LibraryID, err)
		}
		if !ok {
			return river.JobSnooze(scanBusyRetry)
		}
		defer release()
	}

	// Retry after a crash or a transient error: the task row must describe
	// THIS attempt (attempt == River attempt, RUNNING, counters zeroed). This
	// is ResetForRetryTx semantics, but it sets the attempt from River rather
	// than incrementing, so it is idempotent with the startup reconciler.
	if job.Attempt > 1 {
		if _, err := w.deps.Pool.Exec(ctx,
			`UPDATE tasks SET attempt = $2, status = 'RUNNING', processed = 0, total = 0,
			        current_file = '', error = NULL, finished_at = NULL
			  WHERE id = $1 AND status IN ('QUEUED', 'RUNNING')`, taskID, job.Attempt); err != nil {
			return fmt.Errorf("reset task %s for attempt %d: %w", taskID, job.Attempt, err)
		}
	}

	if CancelRequested(ctx) {
		return FinishCancelled(ctx, proj, job, taskID)
	}
	if err := proj.Start(ctx, taskID); err != nil {
		return fmt.Errorf("start task %s: %w", taskID, err)
	}

	lib, err := w.deps.Libraries.ByID(ctx, a.LibraryID)
	if err != nil {
		if errors.Is(err, postgres.ErrNotFound) {
			return w.fail(ctx, job, taskID, fmt.Sprintf("library %d not found", a.LibraryID))
		}
		if CancelRequested(ctx) {
			return FinishCancelled(ctx, proj, job, taskID)
		}
		return fmt.Errorf("load library %d: %w", a.LibraryID, err)
	}

	progress := func(processed, total int64, currentFile string) {
		if err := proj.Progress(ctx, taskID, processed, total, currentFile); err != nil {
			w.log().DebugContext(ctx, "progress update failed", "task_id", taskID, "error", err)
		}
	}
	_, err = w.deps.Scanner.Scan(ctx, lib, scanner.Progress(progress))

	switch {
	case CancelRequested(ctx):
		return FinishCancelled(ctx, proj, job, taskID)
	case ctx.Err() != nil:
		// Shutdown hard stop: not the job's fault. Let River retry it.
		return ctx.Err()
	case errors.Is(err, scanner.ErrLibraryUnreachable):
		// The unmounted-NAS guard fired: the scan changed nothing. The task's
		// error field is what tells the operator to check the mount rather
		// than to re-run the scan (reverse-engineering.md §6.1, §19).
		w.log().WarnContext(ctx, "library scan skipped", "task_id", taskID, "library_id", a.LibraryID, "error", err)
		return w.fail(ctx, job, taskID, "library path is not accessible; nothing was changed")
	case err != nil:
		w.log().ErrorContext(ctx, "library scan failed", "task_id", taskID, "library_id", a.LibraryID, "error", err)
		return w.fail(ctx, job, taskID, err.Error())
	}
	if err := Finish(ctx, proj, job, taskID, domain.TaskCompleted, nil); err != nil {
		return err
	}
	if w.onSuccess != nil {
		w.onSuccess(a.LibraryID)
	}
	return nil
}
