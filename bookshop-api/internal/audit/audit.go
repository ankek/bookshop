// Package audit implements the tamper-evident audit log: an append-only
// table whose rows are chained with SHA-256 (row_hash = SHA-256(prev_hash ||
// canonical_row)), verified on demand and purged by retention with a
// checkpoint that anchors the surviving chain (data-model.md "Audit entry and
// checkpoint", architecture section 6).
//
// This file holds the types and the Store contract; the implementation lives
// in store.go, canonical.go, verify.go and purge.go (T058). List lives a
// stub until its task lands.
package audit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Entry is one audit row. ID and OccurredAt are assigned by Append when zero.
// Details must never contain secrets (FR-A-08).
type Entry struct {
	ID         int64
	OccurredAt time.Time
	Action     string
	ActorID    *int64 // no FK: rows outlive deleted users
	Actor      string // username snapshot, or "anonymous" / "system"
	RemoteAddr string
	Details    map[string]any
}

// Filter narrows List. Zero values mean "no constraint".
type Filter struct {
	Action string // single action; merged with Actions
	// Actions is the repeatable action filter (any-of, exact match).
	Actions []string
	// Actor is a case-insensitive exact match on the username snapshot.
	Actor string
	From  time.Time
	To    time.Time
}

// Page selects a window of List results. Sort is one of "occurredAt"
// (default), "action", "actor"; Direction is "asc" or "desc" (default desc).
// Limit <= 0 means DefaultLimit; it is capped at MaxLimit.
type Page struct {
	Limit     int
	Offset    int
	Sort      string
	Direction string
}

// Store is the audit writer/reader contract (contracts/internal-apis.md).
type Store interface {
	// Append adds one row to the chain under pg_advisory_xact_lock (A20) and
	// returns its id.
	Append(ctx context.Context, e Entry) (id int64, err error)
	// Verify recomputes the chain from the latest checkpoint anchor. brokenAt
	// is nil when intact; otherwise it points at the first bad row and err
	// reads "audit chain broken at id N".
	Verify(ctx context.Context) (brokenAt *int64, err error)
	// Purge deletes rows older than olderThan in one transaction and writes a
	// checkpoint whose anchor is the last deleted row's row_hash.
	Purge(ctx context.Context, olderThan time.Time) (n int64, err error)
	// List returns a page of entries (newest first) and the total match count.
	List(ctx context.Context, f Filter, p Page) ([]Entry, int64, error)
}

// PGStore is the PostgreSQL-backed Store.
type PGStore struct{ pool *pgxpool.Pool }

// NewStore returns a PostgreSQL-backed Store.
func NewStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

var _ Store = (*PGStore)(nil)
