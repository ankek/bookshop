package audit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Purge deletes the chain prefix of rows older than olderThan and writes one
// checkpoint (purged_through_id = last deleted id, anchor_hash = its row_hash)
// in the same transaction, under the chain lock. It returns the deleted count.
func (s *PGStore) Purge(ctx context.Context, olderThan time.Time) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("audit: begin purge: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockChain(ctx, tx); err != nil {
		return 0, err
	}

	var lastID int64
	var anchorHash []byte
	err = tx.QueryRow(ctx,
		`SELECT a.id, a.row_hash FROM audit_log a
		  WHERE a.id = (SELECT max(id) FROM audit_log WHERE occurred_at < $1)`, olderThan).
		Scan(&lastID, &anchorHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("audit: purge locate: %w", err)
	}

	tag, err := tx.Exec(ctx, `DELETE FROM audit_log WHERE id <= $1`, lastID)
	if err != nil {
		return 0, fmt.Errorf("audit: purge delete: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_checkpoints (purged_through_id, anchor_hash) VALUES ($1, $2)`,
		lastID, anchorHash); err != nil {
		return 0, fmt.Errorf("audit: purge checkpoint: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("audit: purge commit: %w", err)
	}
	return tag.RowsAffected(), nil
}
