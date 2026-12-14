package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// CoverRemover deletes a book's cover file under DATA_DIR (*cover.Store).
type CoverRemover interface {
	Remove(bookID int64) error
}

// SettingsLoader reads the administrator settings (*postgres.SettingStore).
type SettingsLoader interface {
	Load(ctx context.Context) (domain.Settings, error)
}

// AuditRecorder records a system audit event (actor "system"). Deps.Audit nil
// means NopAuditRecorder; NewAuditRecorder adapts an audit.Store.
type AuditRecorder interface {
	Record(ctx context.Context, action string, attrs map[string]any) error
}

// NopAuditRecorder discards every event.
type NopAuditRecorder struct{}

// Record implements AuditRecorder.
func (NopAuditRecorder) Record(context.Context, string, map[string]any) error { return nil }

// ActionBooksPurge is the audit action name passed to the recorder.
const ActionBooksPurge = audit.ActionBooksPurge

// DeletedBooksCleanupWorker hard-deletes books that have been soft-deleted for
// longer than the retention period and removes their cover files.
//
// It never touches a library: book files under /library are not read, written
// or removed; only database rows and cover files under DATA_DIR are. Periodic
// registration (enabled by default: no) is the job service's concern.
type DeletedBooksCleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	deps Deps
}

// NewDeletedBooksCleanupWorker builds the worker. d.Books is required;
// d.Covers, d.Settings and d.Audit are optional (see Work).
func NewDeletedBooksCleanupWorker(d Deps) *DeletedBooksCleanupWorker {
	return &DeletedBooksCleanupWorker{deps: d}
}

// RegisterCleanupWorker adds the cleanup worker to the River registry. It is
// the entry point for a Config.RegisterWorkers hook (alongside
// RegisterDefaultWorkers) and for the periodic registration.
func RegisterCleanupWorker(w *river.Workers, d Deps) error {
	if d.Books == nil {
		return errors.New("jobs: DeletedBooksCleanupWorker needs Books")
	}
	return river.AddWorkerSafely(w, NewDeletedBooksCleanupWorker(d))
}

// Work implements river.Worker.
func (w *DeletedBooksCleanupWorker) Work(ctx context.Context, job *river.Job[CleanupArgs]) error {
	return DispatchVersion(job.Args, map[int]func(CleanupArgs) error{
		1: func(a CleanupArgs) error { return w.cleanupV1(ctx, job, a) },
	})
}

func (w *DeletedBooksCleanupWorker) log() *slog.Logger {
	if w.deps.Logger != nil {
		return w.deps.Logger
	}
	return slog.Default()
}

// retention resolves the retention period: the job arg when set, otherwise the
// setting. When it comes from the settings and the job is disabled there, ok is
// false and the run is a no-op (the feature is off by default).
func (w *DeletedBooksCleanupWorker) retention(ctx context.Context, a CleanupArgs) (days int, ok bool, err error) {
	if a.RetentionDays > 0 {
		return a.RetentionDays, true, nil
	}
	if w.deps.Settings == nil {
		return 0, false, errors.New("no retention in args and no settings loader")
	}
	s, err := w.deps.Settings.Load(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("load settings: %w", err)
	}
	c := s.Jobs.DeletedBooksCleanup
	if !c.Enabled {
		return 0, false, nil
	}
	if c.RetentionDays < domain.MinDeletedBooksRetentionDays {
		return int(domain.MinDeletedBooksRetentionDays), true, nil
	}
	return int(c.RetentionDays), true, nil
}

func (w *DeletedBooksCleanupWorker) cleanupV1(ctx context.Context, job *river.Job[CleanupArgs], a CleanupArgs) (err error) {
	days, ok, err := w.retention(ctx, a)
	if err != nil {
		return err
	}
	if !ok {
		w.log().DebugContext(ctx, "deleted-books cleanup disabled; skipping")
		return nil
	}
	// Past the enabled check: this run is recorded in the task history.
	pt, ok, err := beginPeriodicTask(ctx, w.deps, domain.TaskTypeBooksPurge, job.ID, job.Attempt)
	if err != nil {
		return err
	}
	if !ok {
		w.log().InfoContext(ctx, "deleted-books cleanup skipped: a run is already active")
		return nil
	}
	var purged int64
	defer func() { pt.finish(ctx, purged, err) }()

	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)

	// Database rows first: a failed cover removal leaves an orphan file, which
	// is harmless; the reverse would leave a book whose cover is gone.
	ids, promotions, err := w.deps.Books.PurgeDeletedBefore(ctx, cutoff)
	if err != nil {
		return err
	}
	purged = int64(len(ids))
	if len(ids) == 0 {
		return nil
	}
	// A purged keeper handed over to its best live copy inside the purge
	// transaction (FR-028); each handover is audited with the system actor.
	// Audit only: Deps carries no push events (A45).
	w.auditPromotions(ctx, promotions)

	removed := 0
	if w.deps.Covers != nil {
		for _, id := range ids {
			if err := w.deps.Covers.Remove(id); err != nil {
				w.log().WarnContext(ctx, "remove cover of purged book", "book_id", id, "error", err)
				continue
			}
			removed++
		}
	}

	rec := w.deps.Audit
	if rec == nil {
		rec = NopAuditRecorder{}
	}
	if err := rec.Record(ctx, ActionBooksPurge, map[string]any{
		"count":         len(ids),
		"retentionDays": days,
	}); err != nil {
		w.log().WarnContext(ctx, "audit purge event failed", "error", err)
	}
	w.log().InfoContext(ctx, "purged deleted books", "count", len(ids), "covers_removed", removed, "retention_days", days)
	return nil
}

// auditPromotions appends one system BOOK_DUPLICATE_KEEPER_CHANGE row per
// promotion. A failed append is logged and never fails the purge.
func (w *DeletedBooksCleanupWorker) auditPromotions(ctx context.Context, promotions []postgres.Promotion) {
	rec := w.deps.Audit
	if rec == nil {
		rec = NopAuditRecorder{}
	}
	for _, p := range promotions {
		if err := rec.Record(ctx, audit.ActionBookDuplicateKeeperChange,
			audit.KeeperLostDetails(p.OldKeeper, p.NewKeeper, p.Repointed)); err != nil {
			w.log().WarnContext(ctx, "audit keeper promotion failed", "old_keeper", p.OldKeeper, "new_keeper", p.NewKeeper, "error", err)
		}
	}
}
