package postgres

import (
	"context"
	"fmt"
)

// UpsertExternalID records the book's id at a provider (book_external_ids),
// replacing an earlier id of the same provider and bumping updated_at. An
// unknown provider is rejected by the table's CHECK constraint.
func (s *BookStore) UpsertExternalID(ctx context.Context, q Execer, bookID int64, provider, externalID string) error {
	if _, err := q.Exec(ctx,
		`INSERT INTO book_external_ids (book_id, provider, external_id, updated_at)
		 VALUES ($1, $2, $3, now())
		 ON CONFLICT (book_id, provider) DO UPDATE
		    SET external_id = EXCLUDED.external_id, updated_at = EXCLUDED.updated_at`,
		bookID, provider, externalID); err != nil {
		return fmt.Errorf("upsert external id %s: %w", provider, err)
	}
	return nil
}

// ExternalIDs returns {provider: external id} for a book. The map is never
// nil: a book without ids yields an empty map (wire `{}`).
func (s *BookStore) ExternalIDs(ctx context.Context, q Queryer, bookID int64) (map[string]string, error) {
	out := map[string]string{}
	err := scanExternalIDs(ctx, q, []int64{bookID}, func(_ int64, provider, id string) { out[provider] = id })
	return out, err
}

// scanExternalIDs reads the external ids of many books in one query.
func scanExternalIDs(ctx context.Context, q Queryer, bookIDs []int64, add func(bookID int64, provider, id string)) error {
	rows, err := q.Query(ctx,
		`SELECT book_id, provider, external_id FROM book_external_ids
		  WHERE book_id = ANY($1) ORDER BY book_id, provider`, bookIDs)
	if err != nil {
		return fmt.Errorf("external ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bookID int64
		var provider, id string
		if err := rows.Scan(&bookID, &provider, &id); err != nil {
			return fmt.Errorf("external ids: %w", err)
		}
		add(bookID, provider, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("external ids: %w", err)
	}
	return nil
}
