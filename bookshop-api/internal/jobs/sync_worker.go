package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// LIBRARY_SYNC (FR-W-13, A27): the watcher's debounced change sets applied to
// the index. It is a plain River job, unique per library, with NO tasks row
// (and so no Projection calls): it is invisible to the task list/UI, like the
// periodic jobs.
//
// Merge strategy. River's own unique insert SKIPS a duplicate, which would drop
// the second change set. Instead SubmitLibrarySync, in one transaction under a
// per-library advisory lock, looks for a pending job of the library (state
// available, scheduled -- which includes snoozed -- or retryable) and rewrites
// its args with the merged change list; only when there is none does it insert.
// River's UniqueOpts is deliberately NOT used: it requires the "running" state
// in ByState, so a submit during a run would be dropped as a duplicate. The
// advisory lock gives the same at-most-one-pending guarantee. A running job is
// never touched: changes submitted while it runs create the next job, which
// then waits on the library lock.

// SyncArgsVersion is the current LibrarySyncArgs schema version.
const SyncArgsVersion = 1

// KindLibrarySync is the stable River kind for watcher change-set jobs.
const KindLibrarySync = "library_sync"

// Sync change kinds (persisted in job args; keep stable).
const (
	SyncCreated  = "created"
	SyncModified = "modified"
	SyncDeleted  = "deleted"
	SyncRenamed  = "renamed"
)

// SyncChange is one filesystem change. It mirrors watcher.Change (Kind by
// name, Path, OldPath) without importing the watcher; Path/OldPath are in the
// book_files.file_sub_path form.
type SyncChange struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"`
}

// LibrarySyncArgs are the arguments of a LIBRARY_SYNC job.
type LibrarySyncArgs struct {
	V         int          `json:"v"`
	LibraryID int64        `json:"library_id"`
	Changes   []SyncChange `json:"changes"`
}

// Version returns the args schema version.
func (a LibrarySyncArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (LibrarySyncArgs) Kind() string { return KindLibrarySync }

// InsertOpts sets the retry budget. Uniqueness is handled by SubmitLibrarySync.
func (LibrarySyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: MaxAttempts}
}

// FileChange converts to the scanner's form (Path -> SubPath, OldPath ->
// OldSubPath). An unknown kind reports ok=false.
func (c SyncChange) FileChange() (scanner.FileChange, bool) {
	var k scanner.ChangeKind
	switch c.Kind {
	case SyncCreated:
		k = scanner.ChangeCreated
	case SyncModified:
		k = scanner.ChangeModified
	case SyncDeleted:
		k = scanner.ChangeDeleted
	case SyncRenamed:
		k = scanner.ChangeRenamed
	default:
		return scanner.FileChange{}, false
	}
	return scanner.FileChange{Kind: k, SubPath: c.Path, OldSubPath: c.OldPath}, true
}

// MergeSyncChanges merges later onto earlier into one list: one entry per
// Path, the later change winning, in first-seen order, with these refinements
// so that merging never loses information a separate run would have had:
//   - Created/Modified after a Renamed of the same path keeps the rename (the
//     book keeps its identity, A74);
//   - Renamed(b->c) after Renamed(a->b) collapses to Renamed(a->c);
//   - Deleted after a Renamed of the same path also deletes the rename's
//     source path.
//
// Reconcile treats disk as the truth, so any residual ordering imprecision
// is harmless.
func MergeSyncChanges(earlier, later []SyncChange) []SyncChange {
	out := make([]SyncChange, 0, len(earlier)+len(later))
	idx := map[string]int{} // path -> index in out, -1 once removed
	put := func(c SyncChange) {
		if i, ok := idx[c.Path]; ok && i >= 0 {
			out[i] = c
			return
		}
		idx[c.Path] = len(out)
		out = append(out, c)
	}
	drop := func(path string) {
		if i, ok := idx[path]; ok && i >= 0 {
			out[i].Kind = "" // tombstone, filtered below
			idx[path] = -1
		}
	}
	for _, c := range append(append([]SyncChange(nil), earlier...), later...) {
		if c.Path == "" {
			continue
		}
		prev, had := SyncChange{}, false
		if i, ok := idx[c.Path]; ok && i >= 0 {
			prev, had = out[i], true
		}
		switch c.Kind {
		case SyncCreated, SyncModified:
			if had && prev.Kind == SyncRenamed {
				continue
			}
			put(c)
		case SyncDeleted:
			if had && prev.Kind == SyncRenamed && prev.OldPath != "" {
				put(c)
				put(SyncChange{Kind: SyncDeleted, Path: prev.OldPath})
				continue
			}
			put(c)
		case SyncRenamed:
			if i, ok := idx[c.OldPath]; ok && i >= 0 && out[i].Kind == SyncRenamed && out[i].OldPath != "" {
				c.OldPath = out[i].OldPath // a->b then b->c == a->c
				drop(out[i].Path)
			}
			put(c)
		default:
			put(c)
		}
	}
	res := out[:0]
	for _, c := range out {
		if c.Kind != "" {
			res = append(res, c)
		}
	}
	return res
}

// SyncSubmitter submits LIBRARY_SYNC jobs, merging into a pending one.
type SyncSubmitter struct {
	pool   *pgxpool.Pool
	client *river.Client[pgx.Tx]
}

// NewSyncSubmitter builds a submitter. client may be the service's client
// (RiverService.Client()) or an insert-only one (NewInsertClient).
func NewSyncSubmitter(pool *pgxpool.Pool, client *river.Client[pgx.Tx]) *SyncSubmitter {
	return &SyncSubmitter{pool: pool, client: client}
}

// Submit queues changes for libraryID. If a job for the library is pending
// its change list is replaced by the merge of both; otherwise a new job is
// inserted. Empty change sets are a no-op. It is the body of the watcher
// Manager's ApplyFunc.
func (s *SyncSubmitter) Submit(ctx context.Context, libraryID int64, changes []SyncChange) error {
	if len(changes) == 0 {
		return nil
	}
	return s.submitOnce(ctx, libraryID, changes)
}

func (s *SyncSubmitter) submitOnce(ctx context.Context, libraryID int64, changes []SyncChange) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialise submitters of one library so two concurrent submits cannot
	// both miss each other's pending job.
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('library_sync:' || $1::text, 0))`, strconv.FormatInt(libraryID, 10)); err != nil {
		return fmt.Errorf("lock library sync submit: %w", err)
	}

	// FOR UPDATE: a worker fetching the job concurrently either wins (state
	// becomes running, the re-checked predicate no longer matches and we
	// insert a fresh job) or waits for our commit.
	var (
		jobID int64
		raw   []byte
	)
	err = tx.QueryRow(ctx,
		`SELECT id, args FROM river_job
		  WHERE kind = $1 AND (args->>'library_id')::bigint = $2
		    AND state IN ('available', 'pending', 'retryable', 'scheduled')
		  ORDER BY id LIMIT 1 FOR UPDATE`, KindLibrarySync, libraryID).Scan(&jobID, &raw)
	switch {
	case err == nil:
		var cur LibrarySyncArgs
		if err := json.Unmarshal(raw, &cur); err != nil {
			return fmt.Errorf("decode pending sync job %d: %w", jobID, err)
		}
		cur.Changes = MergeSyncChanges(cur.Changes, changes)
		merged, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE river_job SET args = $2 WHERE id = $1`, jobID, merged); err != nil {
			return fmt.Errorf("merge into sync job %d: %w", jobID, err)
		}
	case errors.Is(err, pgx.ErrNoRows):
		_, err := s.client.InsertTx(ctx, tx, LibrarySyncArgs{
			V: SyncArgsVersion, LibraryID: libraryID, Changes: MergeSyncChanges(nil, changes),
		}, nil)
		if err != nil {
			return fmt.Errorf("insert sync job: %w", err)
		}
	default:
		return fmt.Errorf("find pending sync job: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return nil
}

// SyncReconciler applies a change set; *scanner.Scanner satisfies it. The
// scanner must be the one with Events set so book add/update/remove pushes
// go out exactly as for scans (ReconcileChanges emits them itself).
type SyncReconciler interface {
	ReconcileChanges(ctx context.Context, lib *domain.Library, changes []scanner.FileChange) (scanner.Result, error)
}

// LibraryGetter loads a library; *postgres.LibraryStore satisfies it.
type LibraryGetter interface {
	ByID(ctx context.Context, id int64) (*domain.Library, error)
}

// LibrarySyncWorker runs LIBRARY_SYNC jobs.
type LibrarySyncWorker struct {
	river.WorkerDefaults[LibrarySyncArgs]
	reconciler SyncReconciler
	libraries  LibraryGetter
	locker     LibraryLocker
	log        *slog.Logger
}

// SyncWorkerOption customises NewLibrarySyncWorker.
type SyncWorkerOption func(*LibrarySyncWorker)

// WithSyncLocker makes the worker hold l (the same lock the scan worker and
// the watcher use) while applying changes. A busy library snoozes the job.
func WithSyncLocker(l LibraryLocker) SyncWorkerOption {
	return func(w *LibrarySyncWorker) { w.locker = l }
}

// WithSyncReconciler overrides d.Scanner (tests).
func WithSyncReconciler(r SyncReconciler) SyncWorkerOption {
	return func(w *LibrarySyncWorker) { w.reconciler = r }
}

// syncBusyRetry is how long a sync waits when the library is locked. Shorter
// than a scan's: change sets are small and latency is visible to users. While
// snoozed the job is 'scheduled', so new submits still merge into it.
const syncBusyRetry = 2 * time.Second

// NewLibrarySyncWorker builds the worker from d.Scanner and d.Libraries.
func NewLibrarySyncWorker(d Deps, opts ...SyncWorkerOption) *LibrarySyncWorker {
	w := &LibrarySyncWorker{libraries: d.Libraries, log: d.Logger}
	if d.Scanner != nil {
		w.reconciler = d.Scanner
	}
	for _, o := range opts {
		o(w)
	}
	if w.log == nil {
		w.log = slog.Default()
	}
	return w
}

// RegisterLibrarySyncWorker is a Config.RegisterWorkers building block (call
// it alongside RegisterDefaultWorkers from the hook).
func RegisterLibrarySyncWorker(w *river.Workers, d Deps, opts ...SyncWorkerOption) error {
	if d.Scanner == nil || d.Libraries == nil {
		return errors.New("jobs: LibrarySyncWorker needs Scanner and Libraries")
	}
	return river.AddWorkerSafely(w, NewLibrarySyncWorker(d, opts...))
}

// Work implements river.Worker.
func (w *LibrarySyncWorker) Work(ctx context.Context, job *river.Job[LibrarySyncArgs]) error {
	return DispatchVersion(job.Args, map[int]func(LibrarySyncArgs) error{
		1: func(a LibrarySyncArgs) error { return w.syncV1(ctx, a) },
	})
}

func (w *LibrarySyncWorker) syncV1(ctx context.Context, a LibrarySyncArgs) error {
	if w.locker != nil {
		release, ok, err := w.locker.TryLock(ctx, a.LibraryID)
		if err != nil {
			return fmt.Errorf("lock library %d: %w", a.LibraryID, err)
		}
		if !ok {
			return river.JobSnooze(syncBusyRetry)
		}
		defer release() // also on error and panic
	}

	lib, err := w.libraries.ByID(ctx, a.LibraryID)
	if err != nil {
		if errors.Is(err, postgres.ErrNotFound) {
			// Deleted since the changes were queued: nothing to do.
			w.log.InfoContext(ctx, "library sync skipped: library gone", "library_id", a.LibraryID)
			return nil
		}
		return fmt.Errorf("load library %d: %w", a.LibraryID, err)
	}

	changes := make([]scanner.FileChange, 0, len(a.Changes))
	for _, c := range a.Changes {
		fc, ok := c.FileChange()
		if !ok {
			w.log.WarnContext(ctx, "library sync: unknown change kind ignored", "kind", c.Kind, "path", c.Path)
			continue
		}
		changes = append(changes, fc)
	}

	// Pushes (book-add/update/remove) are emitted by ReconcileChanges after
	// each store commit; do not emit again here.
	res, err := w.reconciler.ReconcileChanges(ctx, lib, changes)
	switch {
	case ctx.Err() != nil:
		return ctx.Err() // shutdown: River retries
	case errors.Is(err, scanner.ErrLibraryUnreachable):
		// Unmounted/missing path: nothing was touched. Return the error so
		// River retries with backoff for MaxAttempts; if the mount is still
		// away the job is discarded and the next scan reconciles. Snoozing
		// instead would keep a job pending forever for a dead library.
		w.log.WarnContext(ctx, "library sync: library path not accessible", "library_id", a.LibraryID, "error", err)
		return err
	case err != nil:
		return fmt.Errorf("reconcile library %d: %w", a.LibraryID, err)
	}
	w.log.DebugContext(ctx, "library sync applied", "library_id", a.LibraryID,
		"changes", len(changes), "booksCreated", res.BooksCreated)
	return nil
}
