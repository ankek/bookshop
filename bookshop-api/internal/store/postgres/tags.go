package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Queryer is the minimal read surface of the tag and external-id readers. Both
// postgres.Tx (which embeds pgx.Tx) and *pgxpool.Pool satisfy it.
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// SetBookTags replaces the tag set of a book inside tx. Tags are resolved
// case-insensitively (get-or-create on lower(name), so "Sci-Fi" and "sci-fi"
// are one tag whose spelling is the first one stored); repeats within names
// collapse. An empty set removes every tag link.
func (s *BookStore) SetBookTags(ctx context.Context, tx pgx.Tx, bookID int64, names []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM book_tags WHERE book_id = $1`, bookID); err != nil {
		return fmt.Errorf("clear book tags: %w", err)
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		key := strings.ToLower(name)
		if name == "" || seen[key] {
			continue
		}
		seen[key] = true

		// The no-op DO UPDATE makes RETURNING yield the existing row, so
		// get-or-create is one statement and safe against a concurrent insert
		// of the same tag; the stored spelling is never changed.
		var tagID int64
		if err := tx.QueryRow(ctx,
			`INSERT INTO tags (name) VALUES ($1)
			 ON CONFLICT (lower(name)) DO UPDATE SET name = tags.name
			 RETURNING id`, name).Scan(&tagID); err != nil {
			return fmt.Errorf("resolve tag %q: %w", name, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO book_tags (book_id, tag_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			bookID, tagID); err != nil {
			return fmt.Errorf("link tag %q: %w", name, err)
		}
	}
	return nil
}

// BookTags returns the tag names linked to a book, ordered by lower(name). The
// result is never nil.
func (s *BookStore) BookTags(ctx context.Context, q Queryer, bookID int64) ([]string, error) {
	rows, err := q.Query(ctx,
		`SELECT g.name FROM book_tags bt JOIN tags g ON g.id = bt.tag_id
		  WHERE bt.book_id = $1 ORDER BY lower(g.name), g.name`, bookID)
	if err != nil {
		return nil, fmt.Errorf("book tags: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("book tags: %w", err)
	}
	if names == nil {
		names = []string{}
	}
	return names, nil
}
