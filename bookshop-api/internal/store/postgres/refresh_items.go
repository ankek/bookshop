package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// RefreshScope selects the books of a refresh run: explicit ids or a whole
// library (exactly one is set). Deleted books and books the user cannot see
// are never selected.
type RefreshScope struct {
	BookIDs   []int64
	LibraryID *int64
}

// RefreshLedger is the metadata_refresh_items resume ledger (R-10).
type RefreshLedger struct{ pool *pgxpool.Pool }

// NewRefreshLedger wraps the pool.
func NewRefreshLedger(pool *pgxpool.Pool) *RefreshLedger { return &RefreshLedger{pool: pool} }

// InsertRefreshItemsTx writes one PENDING ledger row per visible, non-deleted
// book of scope (INSERT ... SELECT) inside tx and returns how many rows were
// written. A nil user is the system actor and sees every library. Rows that
// already exist for (taskID, book) are left alone (ON CONFLICT DO NOTHING).
func (s *RefreshLedger) InsertRefreshItemsTx(ctx context.Context, tx pgx.Tx, taskID string, user *domain.User, scope RefreshScope) (int64, error) {
	qb := newQueryBuilder()
	qb.where(ActiveBookPred)
	if user != nil && !user.Admin {
		qb.where("b.library_id = ANY(" + qb.arg(user.LibraryIDs) + ")")
	}
	switch {
	case scope.LibraryID != nil:
		qb.where("b.library_id = " + qb.arg(*scope.LibraryID))
	case len(scope.BookIDs) > 0:
		qb.where("b.id = ANY(" + qb.arg(scope.BookIDs) + ")")
	default:
		return 0, nil
	}
	task := qb.arg(taskID)
	tag, err := tx.Exec(ctx,
		`INSERT INTO metadata_refresh_items (task_id, book_id)
		 SELECT `+task+`, b.id FROM books b`+qb.whereClause()+`
		 ON CONFLICT (task_id, book_id) DO NOTHING`, qb.args()...)
	if err != nil {
		return 0, fmt.Errorf("insert refresh items: %w", err)
	}
	return tag.RowsAffected(), nil
}

// PendingRefreshItems returns up to limit book ids still PENDING for the task,
// ascending by book id (the worker's batch pull; limit 50 in production).
func (s *RefreshLedger) PendingRefreshItems(ctx context.Context, taskID string, limit int) ([]int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT book_id FROM metadata_refresh_items
		  WHERE task_id = $1 AND outcome = 'PENDING' ORDER BY book_id LIMIT $2`, taskID, limit)
	if err != nil {
		return nil, fmt.Errorf("pending refresh items: %w", err)
	}
	return scanIDColumn(rows)
}

// FinishRefreshItemTx moves one PENDING row to a terminal outcome and stamps
// finished_at inside the caller's transaction, so the outcome commits or rolls
// back together with the book's apply. A row that is not PENDING (or absent)
// is ErrNotFound and nothing changes.
func (s *RefreshLedger) FinishRefreshItemTx(ctx context.Context, tx pgx.Tx, taskID string, bookID int64, outcome domain.RefreshOutcome) error {
	return finishRefreshItem(ctx, tx, taskID, bookID, outcome)
}

// FinishRefreshItem is FinishRefreshItemTx in its own statement (used to record
// FAILED after a rolled-back item transaction).
func (s *RefreshLedger) FinishRefreshItem(ctx context.Context, taskID string, bookID int64, outcome domain.RefreshOutcome) error {
	return finishRefreshItem(ctx, s.pool, taskID, bookID, outcome)
}

func finishRefreshItem(ctx context.Context, ex Execer, taskID string, bookID int64, outcome domain.RefreshOutcome) error {
	if !outcome.Terminal() {
		return fmt.Errorf("finish refresh item: outcome %q is not terminal", outcome)
	}
	tag, err := ex.Exec(ctx,
		`UPDATE metadata_refresh_items SET outcome = $3, finished_at = now()
		  WHERE task_id = $1 AND book_id = $2 AND outcome = 'PENDING'`, taskID, bookID, string(outcome))
	if err != nil {
		return fmt.Errorf("finish refresh item: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FinishPendingRefreshItems moves every PENDING row of the task to outcome
// (A41: the remaining items of a run that ran out of providers) and returns
// how many rows changed.
func (s *RefreshLedger) FinishPendingRefreshItems(ctx context.Context, taskID string, outcome domain.RefreshOutcome) (int64, error) {
	if !outcome.Terminal() {
		return 0, fmt.Errorf("finish pending refresh items: outcome %q is not terminal", outcome)
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE metadata_refresh_items SET outcome = $2, finished_at = now()
		  WHERE task_id = $1 AND outcome = 'PENDING'`, taskID, string(outcome))
	if err != nil {
		return 0, fmt.Errorf("finish pending refresh items: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RefreshItems returns the task's whole ledger ordered by book id.
func (s *RefreshLedger) RefreshItems(ctx context.Context, taskID string) ([]domain.RefreshItem, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT book_id, outcome, finished_at FROM metadata_refresh_items WHERE task_id = $1 ORDER BY book_id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("refresh items: %w", err)
	}
	defer rows.Close()
	out := []domain.RefreshItem{}
	for rows.Next() {
		it := domain.RefreshItem{TaskID: taskID}
		var o string
		if err := rows.Scan(&it.BookID, &o, &it.FinishedAt); err != nil {
			return nil, fmt.Errorf("scan refresh item: %w", err)
		}
		it.Outcome = domain.RefreshOutcome(o)
		out = append(out, it)
	}
	return out, rows.Err()
}

// CountRefreshItems returns the size of the task's ledger and how many rows
// are no longer PENDING (the resume point of a restarted run).
func (s *RefreshLedger) CountRefreshItems(ctx context.Context, taskID string) (total, done int64, err error) {
	err = s.pool.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE outcome <> 'PENDING') FROM metadata_refresh_items WHERE task_id = $1`,
		taskID).Scan(&total, &done)
	if err != nil {
		return 0, 0, fmt.Errorf("count refresh items: %w", err)
	}
	return total, done, nil
}

// RefreshOutcomeCounts counts the task's ledger rows per outcome, limited to
// the non-deleted books the user can see (a nil user is the system actor and
// sees every library). Outcomes with no rows are absent from the map.
func (s *RefreshLedger) RefreshOutcomeCounts(ctx context.Context, taskID string, user *domain.User) (map[domain.RefreshOutcome]int, error) {
	qb := newQueryBuilder()
	qb.where("i.task_id = " + qb.arg(taskID))
	qb.where(ActiveBookPred)
	if user != nil && !user.Admin {
		qb.where("b.library_id = ANY(" + qb.arg(user.LibraryIDs) + ")")
	}
	rows, err := s.pool.Query(ctx,
		`SELECT i.outcome, count(*) FROM metadata_refresh_items i JOIN books b ON b.id = i.book_id`+
			qb.whereClause()+` GROUP BY i.outcome`, qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("refresh outcome counts: %w", err)
	}
	defer rows.Close()
	out := map[domain.RefreshOutcome]int{}
	for rows.Next() {
		var o string
		var n int
		if err := rows.Scan(&o, &n); err != nil {
			return nil, fmt.Errorf("scan refresh outcome count: %w", err)
		}
		out[domain.RefreshOutcome(o)] = n
	}
	return out, rows.Err()
}
