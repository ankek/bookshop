package audit

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Verify recomputes the chain from the latest checkpoint anchor, streaming
// rows in id order. brokenAt is nil when intact; otherwise it is the first bad
// row and err reads "audit chain broken at id N".
func (s *PGStore) Verify(ctx context.Context) (*int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("audit: begin verify: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	prev, after := zeroHash, int64(0)
	a, err := latestAnchor(ctx, tx)
	if err != nil {
		return nil, err
	}
	if a != nil {
		prev, after = a.hash, a.throughID
	}

	rows, err := tx.Query(ctx,
		`SELECT id, occurred_at, action, actor_id, actor, remote_addr, details, prev_hash, row_hash
		   FROM audit_log WHERE id > $1 ORDER BY id`, after)
	if err != nil {
		return nil, fmt.Errorf("audit: verify query: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			e         Entry
			at        time.Time
			rawDetail []byte
			storedPrv []byte
			storedRow []byte
		)
		if err := rows.Scan(&e.ID, &at, &e.Action, &e.ActorID, &e.Actor, &e.RemoteAddr,
			&rawDetail, &storedPrv, &storedRow); err != nil {
			return nil, fmt.Errorf("audit: verify scan: %w", err)
		}
		e.OccurredAt = at
		ok := bytes.Equal(storedPrv, prev)
		if ok {
			dv, derr := decodeJSON(rawDetail)
			m, isMap := dv.(map[string]any)
			if derr != nil || !isMap {
				ok = false
			} else {
				e.Details = m
				canon, cerr := Canonical(e)
				if cerr != nil {
					ok = false
				} else {
					want, _ := RowHash(prev, canon)
					ok = bytes.Equal(want, storedRow)
				}
			}
		}
		if !ok {
			id := e.ID
			return &id, fmt.Errorf("audit chain broken at id %d", id)
		}
		prev = storedRow
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("audit: verify stream: %w", err)
	}
	return nil, nil
}
