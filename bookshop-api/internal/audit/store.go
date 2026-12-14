package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// chainLockKey is the fixed pg_advisory_xact_lock key serializing chain
// computation across Append and Purge (A20). ASCII "AUDITLOG".
const chainLockKey int64 = 0x41554449544c4f47

var zeroHash = make([]byte, 32)

func lockChain(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, chainLockKey); err != nil {
		return fmt.Errorf("audit: advisory lock: %w", err)
	}
	return nil
}

// tailHash returns the hash the next row must chain onto: the last row's
// row_hash, else the latest checkpoint anchor, else 32 zero bytes. The caller
// must hold the chain lock.
func tailHash(ctx context.Context, tx pgx.Tx) ([]byte, error) {
	var h []byte
	err := tx.QueryRow(ctx, `SELECT row_hash FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&h)
	if err == nil {
		return h, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("audit: read tail: %w", err)
	}
	a, err := latestAnchor(ctx, tx)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return zeroHash, nil
	}
	return a.hash, nil
}

type anchor struct {
	throughID int64
	hash      []byte
}

// latestAnchor returns the newest checkpoint, or nil when none exists.
func latestAnchor(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (*anchor, error) {
	var a anchor
	err := q.QueryRow(ctx,
		`SELECT purged_through_id, anchor_hash FROM audit_checkpoints ORDER BY id DESC LIMIT 1`).
		Scan(&a.throughID, &a.hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("audit: read checkpoint: %w", err)
	}
	return &a, nil
}

// Append adds one row to the chain under pg_advisory_xact_lock (A20).
//
// The canonical form includes the row id, so the id is drawn from the
// identity sequence first (under the lock, so id order equals chain order) and
// the row is inserted with OVERRIDING SYSTEM VALUE and its final hashes.
func (s *PGStore) Append(ctx context.Context, e Entry) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("audit: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockChain(ctx, tx); err != nil {
		return 0, err
	}
	prev, err := tailHash(ctx, tx)
	if err != nil {
		return 0, err
	}

	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now()
	}
	e.OccurredAt = truncMicro(e.OccurredAt)

	if e.Details == nil {
		e.Details = map[string]any{}
	}
	raw, err := json.Marshal(e.Details)
	if err != nil {
		return 0, fmt.Errorf("audit: encode details: %w", err)
	}
	// Let PostgreSQL normalize the numbers/keys exactly as it will store them,
	// so Verify re-reading the jsonb hashes identically.
	var stored []byte
	if err := tx.QueryRow(ctx, `SELECT $1::jsonb`, raw).Scan(&stored); err != nil {
		return 0, fmt.Errorf("audit: normalize details: %w", err)
	}
	dv, err := decodeJSON(stored)
	if err != nil {
		return 0, fmt.Errorf("audit: decode details: %w", err)
	}
	m, ok := dv.(map[string]any)
	if !ok {
		return 0, errors.New("audit: details must be a JSON object")
	}
	e.Details = m

	if err := tx.QueryRow(ctx,
		`SELECT nextval(pg_get_serial_sequence('audit_log', 'id'))`).Scan(&e.ID); err != nil {
		return 0, fmt.Errorf("audit: allocate id: %w", err)
	}
	canon, err := Canonical(e)
	if err != nil {
		return 0, err
	}
	rowHash, err := RowHash(prev, canon)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_log (id, occurred_at, action, actor_id, actor, remote_addr, details, prev_hash, row_hash)
		 OVERRIDING SYSTEM VALUE
		 VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9)`,
		e.ID, e.OccurredAt, e.Action, e.ActorID, e.Actor, e.RemoteAddr, stored, prev, rowHash); err != nil {
		return 0, fmt.Errorf("audit: insert: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("audit: commit: %w", err)
	}
	return e.ID, nil
}
