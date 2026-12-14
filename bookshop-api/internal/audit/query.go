package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Paging bounds for List; MaxLimit matches httpx.MaxPageSize.
const (
	DefaultLimit = 20
	MaxLimit     = 200
)

// ErrInvalidSort is returned by List for a sort key or direction outside the
// whitelist; the handler maps it to 400 INVALID_SORT_FIELD.
var ErrInvalidSort = errors.New("audit: invalid sort")

// sortColumns maps the wire sort key to its SQL fragment. Values are
// constants; user input never reaches the query text.
var sortColumns = map[string]string{
	"occurredAt": "occurred_at",
	"action":     "action",
	"actor":      "lower(actor)",
}

// List returns a page of entries and the total number of rows matching f.
//
// Filters: Action/Actions any-of exact; Actor case-insensitive exact (served
// by the lower(actor) index); From inclusive, To exclusive (zero = unbounded).
// Ordering is the whitelisted key plus id (same direction) as stable tiebreak.
func (s *PGStore) List(ctx context.Context, f Filter, p Page) ([]Entry, int64, error) {
	key := p.Sort
	if key == "" {
		key = "occurredAt"
	}
	col, ok := sortColumns[key]
	if !ok {
		return nil, 0, ErrInvalidSort
	}
	var dir string
	switch strings.ToLower(p.Direction) {
	case "", "desc":
		dir = "DESC"
	case "asc":
		dir = "ASC"
	default:
		return nil, 0, ErrInvalidSort
	}
	limit := p.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	offset := max(p.Offset, 0)

	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	actions := append([]string(nil), f.Actions...)
	if f.Action != "" {
		actions = append(actions, f.Action)
	}
	if len(actions) > 0 {
		conds = append(conds, "action = ANY("+arg(actions)+"::text[])")
	}
	if f.Actor != "" {
		conds = append(conds, "lower(actor) = lower("+arg(f.Actor)+")")
	}
	if !f.From.IsZero() {
		conds = append(conds, "occurred_at >= "+arg(f.From))
	}
	if !f.To.IsZero() {
		conds = append(conds, "occurred_at < "+arg(f.To))
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM audit_log"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("audit: count: %w", err)
	}

	q := "SELECT id, occurred_at, action, actor_id, actor, remote_addr, details FROM audit_log" + where +
		" ORDER BY " + col + " " + dir + ", id " + dir +
		" LIMIT " + arg(limit) + " OFFSET " + arg(offset)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("audit: list: %w", err)
	}
	defer rows.Close()

	out := []Entry{}
	for rows.Next() {
		var e Entry
		var raw []byte
		var at time.Time
		if err := rows.Scan(&e.ID, &at, &e.Action, &e.ActorID, &e.Actor, &e.RemoteAddr, &raw); err != nil {
			return nil, 0, fmt.Errorf("audit: scan: %w", err)
		}
		e.OccurredAt = at.UTC()
		if err := json.Unmarshal(raw, &e.Details); err != nil {
			return nil, 0, fmt.Errorf("audit: decode details: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("audit: list rows: %w", err)
	}
	return out, total, nil
}
