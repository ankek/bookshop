package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReadStatus is one user's reading state for one book.
type ReadStatus string

// The three states. UNREAD is the absence of a row and is never stored.
const (
	ReadStatusUnread  ReadStatus = "UNREAD"
	ReadStatusReading ReadStatus = "READING"
	ReadStatusRead    ReadStatus = "READ"
)

// Valid reports whether s is one of the three known states.
func (s ReadStatus) Valid() bool {
	switch s {
	case ReadStatusUnread, ReadStatusReading, ReadStatusRead:
		return true
	}
	return false
}

const foreignKeyViolation = "23503"

// ReadStatusStore reads and writes per-user book status.
//
// Every method takes the user id as a parameter; callers pass the id from the
// authenticated context, never from the request, so one user cannot read or
// write another's status.
type ReadStatusStore struct{ pool *pgxpool.Pool }

// NewReadStatusStore builds a ReadStatusStore.
func NewReadStatusStore(pool *pgxpool.Pool) *ReadStatusStore {
	return &ReadStatusStore{pool: pool}
}

// SetStatus records userID's status for bookID. UNREAD deletes the row (and
// is a no-op when there is none); READING and READ upsert. A book or user that
// does not exist yields ErrNotFound for a write; an invalid status is rejected
// before touching the database.
func (s *ReadStatusStore) SetStatus(ctx context.Context, userID, bookID int64, status ReadStatus) error {
	if !status.Valid() {
		return fmt.Errorf("set read status: invalid status %q", status)
	}
	if status == ReadStatusUnread {
		if _, err := s.pool.Exec(ctx,
			`DELETE FROM user_book_status WHERE user_id = $1 AND book_id = $2`,
			userID, bookID); err != nil {
			return fmt.Errorf("clear read status: %w", err)
		}
		return nil
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO user_book_status (user_id, book_id, status)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (user_id, book_id)
		 DO UPDATE SET status = EXCLUDED.status, updated_at = now()`,
		userID, bookID, string(status))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation {
			return ErrNotFound
		}
		return fmt.Errorf("set read status: %w", err)
	}
	return nil
}

// StatusesFor returns userID's status for each of bookIDs. Books with no row
// are reported as UNREAD, so the result has an entry for every distinct id.
func (s *ReadStatusStore) StatusesFor(ctx context.Context, userID int64, bookIDs []int64) (map[int64]ReadStatus, error) {
	out := make(map[int64]ReadStatus, len(bookIDs))
	if len(bookIDs) == 0 {
		return out, nil
	}
	for _, id := range bookIDs {
		out[id] = ReadStatusUnread
	}

	rows, err := s.pool.Query(ctx,
		`SELECT book_id, status FROM user_book_status
		 WHERE user_id = $1 AND book_id = ANY($2)`, userID, bookIDs)
	if err != nil {
		return nil, fmt.Errorf("read statuses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, fmt.Errorf("scan read status: %w", err)
		}
		out[id] = ReadStatus(st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read statuses: %w", err)
	}
	return out, nil
}
