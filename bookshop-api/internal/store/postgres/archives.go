package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// ArchiveHealthItemLimit caps the health block's problem list (A21).
const ArchiveHealthItemLimit = 50

// ErrArchiveExists is returned by MoveArchive when the target path already
// has an archive row or entry rows.
var ErrArchiveExists = errors.New("archive target already exists")

// ArchiveHealthItem is one archive that needs attention.
type ArchiveHealthItem struct {
	SubPath   string
	Status    domain.ArchiveStatus
	ErrorCode *domain.ArchiveErrorCode
	Skipped   int
	Encrypted int
}

// ArchiveHealth is the library's archive summary (A28): Count over all rows,
// Unreadable the UNREADABLE rows, Encrypted and Skipped summed over all rows,
// Items the problem rows ordered by sub_path (at most ArchiveHealthItemLimit).
type ArchiveHealth struct {
	Count      int
	Unreadable int
	Encrypted  int
	Skipped    int
	Items      []ArchiveHealthItem
}

const archiveColumns = `library_id, sub_path, size_bytes, modified_at, index_signature,
	kind, status, error_code, entry_count, skipped_count, encrypted_count, last_scanned_at`

// ArchivesFor returns every archive row of a library keyed by sub_path.
func (s *LibraryStore) ArchivesFor(ctx context.Context, libraryID int64) (map[string]domain.Archive, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+archiveColumns+` FROM library_archives WHERE library_id = $1`, libraryID)
	if err != nil {
		return nil, fmt.Errorf("archives for library: %w", err)
	}
	defer rows.Close()

	out := map[string]domain.Archive{}
	for rows.Next() {
		var (
			a    domain.Archive
			code *string
		)
		if err := rows.Scan(&a.LibraryID, &a.SubPath, &a.SizeBytes, &a.ModifiedAt, &a.IndexSignature,
			&a.Kind, &a.Status, &code, &a.EntryCount, &a.SkippedCount, &a.EncryptedCount, &a.LastScannedAt); err != nil {
			return nil, fmt.Errorf("scan archive: %w", err)
		}
		if code != nil {
			c := domain.ArchiveErrorCode(*code)
			a.ErrorCode = &c
		}
		out[a.SubPath] = a
	}
	return out, rows.Err()
}

// UpsertArchive inserts or rewrites the archive row for (library, sub_path).
func (s *LibraryStore) UpsertArchive(ctx context.Context, a domain.Archive) error {
	var code *string
	if a.ErrorCode != nil {
		c := string(*a.ErrorCode)
		code = &c
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO library_archives (library_id, sub_path, size_bytes, modified_at, index_signature,
			kind, status, error_code, entry_count, skipped_count, encrypted_count, last_scanned_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (library_id, sub_path) DO UPDATE SET
			size_bytes = EXCLUDED.size_bytes, modified_at = EXCLUDED.modified_at,
			index_signature = EXCLUDED.index_signature, kind = EXCLUDED.kind,
			status = EXCLUDED.status, error_code = EXCLUDED.error_code,
			entry_count = EXCLUDED.entry_count, skipped_count = EXCLUDED.skipped_count,
			encrypted_count = EXCLUDED.encrypted_count, last_scanned_at = EXCLUDED.last_scanned_at`,
		a.LibraryID, a.SubPath, a.SizeBytes, a.ModifiedAt, a.IndexSignature,
		string(a.Kind), string(a.Status), code, a.EntryCount, a.SkippedCount, a.EncryptedCount, a.LastScannedAt)
	if err != nil {
		return fmt.Errorf("upsert archive: %w", err)
	}
	return nil
}

// DeleteArchives removes the archive rows for the given sub-paths.
func (s *LibraryStore) DeleteArchives(ctx context.Context, libraryID int64, subPaths []string) error {
	if len(subPaths) == 0 {
		return nil
	}
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM library_archives WHERE library_id = $1 AND sub_path = ANY($2)`,
		libraryID, subPaths); err != nil {
		return fmt.Errorf("delete archives: %w", err)
	}
	return nil
}

// DeleteAllArchives removes every archive row of a library (scanArchives
// turned off).
func (s *LibraryStore) DeleteAllArchives(ctx context.Context, libraryID int64) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM library_archives WHERE library_id = $1`, libraryID); err != nil {
		return fmt.Errorf("delete all archives: %w", err)
	}
	return nil
}

// ArchiveHealth summarizes the library's archives for the health block.
func (s *LibraryStore) ArchiveHealth(ctx context.Context, libraryID int64) (ArchiveHealth, error) {
	out := ArchiveHealth{Items: []ArchiveHealthItem{}}
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE status = 'UNREADABLE'),
		       COALESCE(sum(encrypted_count), 0), COALESCE(sum(skipped_count), 0)
		  FROM library_archives WHERE library_id = $1`, libraryID).
		Scan(&out.Count, &out.Unreadable, &out.Encrypted, &out.Skipped); err != nil {
		return ArchiveHealth{}, fmt.Errorf("archive health counts: %w", err)
	}
	if out.Count == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, archiveProblemSQL, libraryID, ArchiveHealthItemLimit)
	if err != nil {
		return ArchiveHealth{}, fmt.Errorf("archive health items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			it   ArchiveHealthItem
			code *string
		)
		if err := rows.Scan(&it.SubPath, &it.Status, &code, &it.Skipped, &it.Encrypted); err != nil {
			return ArchiveHealth{}, fmt.Errorf("scan archive health item: %w", err)
		}
		if code != nil {
			c := domain.ArchiveErrorCode(*code)
			it.ErrorCode = &c
		}
		out.Items = append(out.Items, it)
	}
	return out, rows.Err()
}

// archiveProblemSQL's predicate matches library_archives_problem_idx.
const archiveProblemSQL = `
	SELECT sub_path, status, error_code, skipped_count, encrypted_count
	  FROM library_archives
	 WHERE library_id = $1 AND (status <> 'OK' OR skipped_count > 0 OR encrypted_count > 0)
	 ORDER BY sub_path
	 LIMIT $2`

// MoveArchive re-keys a zip: its entry rows (archive_entry IS NOT NULL) move to
// newSub and the archive row is renamed, in one transaction. File and book ids
// are kept. It returns ErrArchiveExists, changing nothing, when the target
// already has an archive row or entry rows.
func (s *LibraryStore) MoveArchive(ctx context.Context, libraryID int64, oldSub, newSub string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("move archive: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var taken bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM library_archives WHERE library_id = $1 AND sub_path = $2)
		    OR EXISTS (SELECT 1 FROM book_files bf JOIN books b ON b.id = bf.book_id
		                WHERE b.library_id = $1 AND bf.file_sub_path = $2 AND bf.archive_entry IS NOT NULL)`,
		libraryID, newSub).Scan(&taken); err != nil {
		return fmt.Errorf("move archive: check target: %w", err)
	}
	if taken {
		return ErrArchiveExists
	}
	if _, err := tx.Exec(ctx, `
		UPDATE book_files SET file_sub_path = $3
		 WHERE file_sub_path = $2 AND archive_entry IS NOT NULL
		   AND book_id IN (SELECT id FROM books WHERE library_id = $1)`,
		libraryID, oldSub, newSub); err != nil {
		return fmt.Errorf("move archive: entries: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE library_archives SET sub_path = $3 WHERE library_id = $1 AND sub_path = $2`,
		libraryID, oldSub, newSub); err != nil {
		return fmt.Errorf("move archive: row: %w", err)
	}
	if err := tx.Commit(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		return fmt.Errorf("move archive: commit: %w", err)
	}
	return nil
}
