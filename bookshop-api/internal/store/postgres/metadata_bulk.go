package postgres

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// VisibleBookLibraries resolves ids through the caller's visible set (not
// deleted and, for a non-admin, in a granted library) inside tx and returns
// each visible book's library id. An id that is unknown or invisible is simply
// absent, so a caller can compare lengths and answer both the same way (A29).
// Duplicate ids in the request are tolerated.
func (s *BookStore) VisibleBookLibraries(ctx context.Context, tx pgx.Tx, user *domain.User, ids []int64) (map[int64]int64, error) {
	out := make(map[int64]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	qb.where("b.id = ANY(" + qb.arg(slices.Clone(ids)) + ")")
	rows, err := tx.Query(ctx, `SELECT b.id, b.library_id FROM books b`+qb.whereClause(), qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("visible book libraries: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, lib int64
		if err := rows.Scan(&id, &lib); err != nil {
			return nil, fmt.Errorf("visible book libraries: %w", err)
		}
		out[id] = lib
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visible book libraries: %w", err)
	}
	return out, nil
}
