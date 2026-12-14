package enrich

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ErrAutoEnrichActive: a METADATA_AUTO_ENRICH task is already queued or
// running (the one-active-per-type index refused a second one).
var ErrAutoEnrichActive = errors.New("enrich: an auto-enrich run is already active")

// AutoEnrichQueue enqueues the METADATA_AUTO_ENRICH job and task row in the
// caller's transaction. *jobs.MetadataRefreshQueue satisfies it.
type AutoEnrichQueue interface {
	SubmitAutoEnrichTx(ctx context.Context, tx pgx.Tx, run RefreshRun) (taskID string, err error)
}

// autoTaskPublisher is optionally implemented by an AutoEnrichQueue.
type autoTaskPublisher interface {
	PublishTask(ctx context.Context, taskID string)
}

// AutoEnrichRun is the fixed run snapshot of an auto-enrich task (A13):
// FILL_GAPS, no review, default auto-apply threshold.
func AutoEnrichRun() RefreshRun {
	return RefreshRun{Mode: metadata.ModeFillGaps, Review: false, AutoApplyThreshold: DefaultAutoApplyThreshold}
}

// activeAutoTaskSQL locks the active auto-enrich task, if any, so a concurrent
// completion cannot slip between the lookup and the ledger append.
const activeAutoTaskSQL = `SELECT id FROM tasks WHERE type = $1 AND status IN ('QUEUED', 'RUNNING') FOR UPDATE`

// QueueAutoEnrich (FR-036, A13) adds the new book ids to the active
// METADATA_AUTO_ENRICH task's ledger, or creates the task when none is active.
// Rows are inserted ON CONFLICT DO NOTHING; the actor is the system (nil user,
// no visibility filter). It never touches a METADATA_REFRESH task, so a user
// refresh is never blocked, and writes no audit row (the START audit entry
// belongs to the user-facing handler). The caller decides whether the
// autoEnrichNewBooks setting is on; this method makes no provider call.
func (s *Service) QueueAutoEnrich(ctx context.Context, bookIDs []int64) error {
	if len(bookIDs) == 0 {
		return nil
	}
	aq, ok := s.AutoQueue, s.AutoQueue != nil
	if !ok || s.Ledger == nil {
		return errors.New("enrich: auto-enrich queue and ledger are not configured")
	}
	scope := postgres.RefreshScope{BookIDs: bookIDs}
	// A second attempt covers the race where the active task finished between
	// the lookup and the insert of a new one (or two creators raced).
	for range 3 {
		var newTask string
		err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
			var id string
			err := tx.Tx.QueryRow(ctx, activeAutoTaskSQL, string(domain.TaskTypeMetadataAutoEnrich)).Scan(&id)
			switch {
			case err == nil:
			case errors.Is(err, pgx.ErrNoRows):
				if id, err = aq.SubmitAutoEnrichTx(ctx, tx.Tx, AutoEnrichRun()); err != nil {
					return err
				}
				newTask = id
			default:
				return fmt.Errorf("find active auto-enrich task: %w", err)
			}
			if _, err := s.Ledger.InsertRefreshItemsTx(ctx, tx.Tx, id, nil, scope); err != nil {
				return err
			}
			if newTask != "" {
				if p, ok := aq.(autoTaskPublisher); ok {
					tx.AfterCommit(func() { p.PublishTask(context.WithoutCancel(ctx), newTask) })
				}
			}
			return nil
		})
		if errors.Is(err, ErrAutoEnrichActive) {
			continue // lost the creation race: append to the winner
		}
		if err != nil {
			return err
		}
		if newTask != "" {
			slog.DebugContext(ctx, "auto-enrich run queued", "task_id", newTask, "books", len(bookIDs))
		}
		return nil
	}
	return ErrAutoEnrichActive
}
