package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// BookStore reads and writes books. It carries the scanner's write path.
type BookStore struct{ pool *pgxpool.Pool }

// NewBookStore builds a BookStore.
func NewBookStore(pool *pgxpool.Pool) *BookStore { return &BookStore{pool: pool} }

// ExistingFile is a file the database already knows about.
type ExistingFile struct {
	FileID  int64
	BookID  int64
	SubPath string
	Size    int64
	// ModUnix is the stored modification time in whole seconds, the same
	// resolution the scanner compares against.
	ModUnix int64
	// DRMProtected is the stored DRM flag.
	DRMProtected bool
	// ArchiveEntry is the '/'-separated entry path inside the zip at SubPath;
	// nil for a loose file.
	ArchiveEntry *string
	// FileHash is the stored hash (crc32:%08x for entry rows, '' for loose).
	FileHash string
	Deleted  bool
	// Missing means the file was absent at the last scan. The row is retained
	// so that the file coming back restores its book rather than creating a
	// duplicate.
	Missing bool
}

// ExistingFiles returns every file recorded for a library, including files
// belonging to soft-deleted books.
//
// Soft-deleted books are included deliberately: a file that reappears must
// restore its book with its history rather than create a duplicate
// (reverse-engineering.md §6.1, BookRestorationService).
func (s *BookStore) ExistingFiles(ctx context.Context, libraryID int64) (map[domain.FileKey]ExistingFile, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT bf.id, bf.book_id, bf.file_sub_path, bf.size_bytes,
		        floor(extract(epoch FROM bf.modified_at))::bigint, bf.drm_protected, b.deleted, bf.missing,
		        bf.archive_entry, bf.file_hash
		   FROM book_files bf JOIN books b ON b.id = bf.book_id
		  WHERE b.library_id = $1`, libraryID)
	if err != nil {
		return nil, fmt.Errorf("read existing files: %w", err)
	}
	defer rows.Close()

	out := map[domain.FileKey]ExistingFile{}
	for rows.Next() {
		var f ExistingFile
		if err := rows.Scan(&f.FileID, &f.BookID, &f.SubPath, &f.Size, &f.ModUnix, &f.DRMProtected, &f.Deleted, &f.Missing, &f.ArchiveEntry, &f.FileHash); err != nil {
			return nil, err
		}
		entry := ""
		if f.ArchiveEntry != nil {
			entry = *f.ArchiveEntry
		}
		out[domain.FileKey{SubPath: f.SubPath, Entry: entry}] = f
	}
	return out, rows.Err()
}

// NewBook is a book to insert, with its files and metadata.
type NewBook struct {
	LibraryID  int64
	Metadata   domain.BookMetadata
	Authors    []string
	Categories []string
	Files      []NewFile
}

// NewFile is a file to insert.
type NewFile struct {
	SubPath    string
	FileName   string
	FileType   domain.FileType
	SizeBytes  int64
	ModifiedAt time.Time
	// DRMProtected marks a file the scanner detected as DRM-encrypted.
	DRMProtected bool
	// ArchiveEntry is the entry path inside the zip at SubPath; nil for loose
	// files.
	ArchiveEntry *string
	// FileHash is crc32:%08x for entry rows, '' for loose files.
	FileHash string
}

// InsertBook writes a book, its metadata, authors, categories, and files in
// one transaction, so a partially-written book is never visible.
func (s *BookStore) InsertBook(ctx context.Context, b NewBook) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var bookID int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO books (library_id) VALUES ($1) RETURNING id`, b.LibraryID).Scan(&bookID); err != nil {
		return 0, fmt.Errorf("insert book: %w", err)
	}

	if err := insertMetadata(ctx, tx, bookID, b.Metadata); err != nil {
		return 0, err
	}
	if err := linkAuthors(ctx, tx, bookID, b.Authors); err != nil {
		return 0, err
	}
	if err := linkCategories(ctx, tx, bookID, b.Categories); err != nil {
		return 0, err
	}
	for _, f := range b.Files {
		if err := insertFile(ctx, tx, bookID, f); err != nil {
			return 0, err
		}
	}

	return bookID, tx.Commit(ctx)
}

// AttachFile adds a newly-discovered file to an existing book.
//
// This is the rescan path for a file appearing next to a book that already
// exists — a PDF dropped beside an EPUB. Without it the file would become a
// second, duplicate book (input.md §2B).
func (s *BookStore) AttachFile(ctx context.Context, bookID int64, f NewFile) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := insertFile(ctx, tx, bookID, f); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE books SET updated_at = now() WHERE id = $1`, bookID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func insertFile(ctx context.Context, tx pgx.Tx, bookID int64, f NewFile) error {
	// Upsert on the unique key: a scan racing with itself, or a file
	// rediscovered mid-scan, updates rather than failing the whole run
	// (input.md §4: upsert for the scanner's write path). Loose rows and
	// archive entry rows have their own partial unique indexes.
	conflict := `ON CONFLICT (file_sub_path) WHERE archive_entry IS NULL`
	if f.ArchiveEntry != nil {
		conflict = `ON CONFLICT (file_sub_path, archive_entry) WHERE archive_entry IS NOT NULL`
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, size_bytes, modified_at, drm_protected, archive_entry, file_hash)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 `+conflict+` DO UPDATE
		    SET book_id = EXCLUDED.book_id,
		        file_name = EXCLUDED.file_name,
		        file_type = EXCLUDED.file_type,
		        size_bytes = EXCLUDED.size_bytes,
		        modified_at = EXCLUDED.modified_at,
		        drm_protected = EXCLUDED.drm_protected,
		        file_hash = EXCLUDED.file_hash,
		        missing = false`,
		bookID, f.SubPath, f.FileName, string(f.FileType), f.SizeBytes, f.ModifiedAt, f.DRMProtected, f.ArchiveEntry, f.FileHash)
	if err != nil {
		return fmt.Errorf("insert book file %s: %w", f.SubPath, err)
	}
	return nil
}

func insertMetadata(ctx context.Context, tx pgx.Tx, bookID int64, m domain.BookMetadata) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO book_metadata
		     (book_id, title, subtitle, description, publisher, published_date,
		      series_name, series_number, series_total, isbn10, isbn13,
		      page_count, language)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		bookID, m.Title, m.Subtitle, m.Description, m.Publisher, m.PublishedDate,
		m.SeriesName, m.SeriesNumber, m.SeriesTotal, m.ISBN10, m.ISBN13,
		m.PageCount, m.Language)
	if err != nil {
		return fmt.Errorf("insert metadata: %w", err)
	}
	return nil
}

// linkAuthors resolves author names to ids, creating them as needed.
//
// Matching is case-insensitive via the lower(name) unique index, so "frank
// herbert" and "Frank Herbert" are one author rather than two — the behavior
// MariaDB gave for free.
func linkAuthors(ctx context.Context, tx pgx.Tx, bookID int64, names []string) error {
	for i, name := range names {
		var authorID int64
		err := tx.QueryRow(ctx,
			`WITH existing AS (SELECT id FROM authors WHERE lower(name) = lower($1)),
			      created  AS (INSERT INTO authors (name) SELECT $1
			                   WHERE NOT EXISTS (SELECT 1 FROM existing) RETURNING id)
			 SELECT id FROM existing UNION ALL SELECT id FROM created LIMIT 1`,
			name).Scan(&authorID)
		if err != nil {
			return fmt.Errorf("resolve author %q: %w", name, err)
		}

		if _, err := tx.Exec(ctx,
			`INSERT INTO book_authors (book_id, author_id, position) VALUES ($1, $2, $3)
			 ON CONFLICT DO NOTHING`, bookID, authorID, i); err != nil {
			return fmt.Errorf("link author: %w", err)
		}
	}
	return nil
}

func linkCategories(ctx context.Context, tx pgx.Tx, bookID int64, names []string) error {
	for _, name := range names {
		var categoryID int64
		err := tx.QueryRow(ctx,
			`WITH existing AS (SELECT id FROM categories WHERE lower(name) = lower($1)),
			      created  AS (INSERT INTO categories (name) SELECT $1
			                   WHERE NOT EXISTS (SELECT 1 FROM existing) RETURNING id)
			 SELECT id FROM existing UNION ALL SELECT id FROM created LIMIT 1`,
			name).Scan(&categoryID)
		if err != nil {
			return fmt.Errorf("resolve category %q: %w", name, err)
		}

		if _, err := tx.Exec(ctx,
			`INSERT INTO book_categories (book_id, category_id) VALUES ($1, $2)
			 ON CONFLICT DO NOTHING`, bookID, categoryID); err != nil {
			return fmt.Errorf("link category: %w", err)
		}
	}
	return nil
}

// SoftDeleteBooks hides books whose files have all vanished.
//
// The row is retained so that restoring the file restores the book with its
// history. Hard purge happens only through a separate, explicit cleanup
// (reverse-engineering.md §6.1, DeletedBooksCleanupTask).
func (s *BookStore) SoftDeleteBooks(ctx context.Context, bookIDs []int64) (int64, []Promotion, error) {
	if len(bookIDs) == 0 {
		return 0, nil, nil
	}
	var n int64
	var promos []Promotion
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// Ascending-id locks first, the same order Hide and SetKeeper use.
		if _, err := tx.Exec(ctx,
			`SELECT id FROM books WHERE id = ANY($1) ORDER BY id FOR UPDATE`, uniqueSorted(bookIDs)); err != nil {
			return err
		}
		gone, err := queryIDs(ctx, tx,
			`UPDATE books SET deleted = true, deleted_at = now(), updated_at = now()
			 WHERE id = ANY($1) AND NOT deleted RETURNING id`, bookIDs)
		if err != nil {
			return err
		}
		n = int64(len(gone))
		promos, err = PromoteOnKeeperLoss(ctx, tx, gone)
		return err
	})
	if err != nil {
		return 0, nil, fmt.Errorf("soft delete books: %w", err)
	}
	return n, promos, nil
}

// RestoreBooks un-hides books whose files reappeared.
func (s *BookStore) RestoreBooks(ctx context.Context, bookIDs []int64) (int64, error) {
	if len(bookIDs) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE books SET deleted = false, deleted_at = NULL, updated_at = now()
		 WHERE id = ANY($1) AND deleted`, bookIDs)
	if err != nil {
		return 0, fmt.Errorf("restore books: %w", err)
	}
	return tag.RowsAffected(), nil
}

// PurgeDeletedBefore hard-deletes soft-deleted books whose deleted_at is older
// than cutoff and returns their ids. Files, metadata, authors/categories,
// covers rows and user status go with them (ON DELETE CASCADE). Only database
// rows are touched; the caller removes cover files from DATA_DIR.
func (s *BookStore) PurgeDeletedBefore(ctx context.Context, cutoff time.Time) ([]int64, []Promotion, error) {
	var ids []int64
	var promos []Promotion
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		ids, err = queryIDs(ctx, tx,
			`SELECT id FROM books WHERE deleted AND deleted_at < $1 ORDER BY id FOR UPDATE`, cutoff)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if promos, err = PromoteOnKeeperLoss(ctx, tx, ids); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM books WHERE id = ANY($1)`, ids)
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("purge deleted books: %w", err)
	}
	return ids, promos, nil
}

// inTx runs fn in one transaction, rolling back on error.
func (s *BookStore) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MarkFilesMissing flags files that are no longer on disk.
//
// The row is retained rather than deleted: it is the only thing linking a
// returning file to the book it belonged to, and without it a restored file
// becomes a duplicate book with no history (migration 00002). The book row
// itself is soft-deleted separately, only once all of its files are missing.
func (s *BookStore) MarkFilesMissing(ctx context.Context, fileIDs []int64) error {
	if len(fileIDs) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE book_files SET missing = true WHERE id = ANY($1)`, fileIDs)
	return err
}

// MoveFile re-points an existing file row at a new sub-path, keeping its file
// id and book id (rename / move identity carry-over). The row's name, type,
// size and mtime are refreshed from f, the missing flag is cleared and the
// book's updated_at is bumped, atomically. If another row already owns
// f.SubPath the unique constraint rejects the move (a unique-violation error);
// ErrNotFound is returned when fileID does not exist.
func (s *BookStore) MoveFile(ctx context.Context, fileID int64, f NewFile) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var bookID int64
	err = tx.QueryRow(ctx,
		`UPDATE book_files
		    SET file_sub_path = $2, file_name = $3, file_type = $4,
		        size_bytes = $5, modified_at = $6, missing = false
		  WHERE id = $1
		RETURNING book_id`,
		fileID, f.SubPath, f.FileName, f.FileType, f.SizeBytes, f.ModifiedAt).Scan(&bookID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("move file: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE books SET updated_at = now() WHERE id = $1`, bookID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MarkFilesPresent clears the missing flag for files that came back.
func (s *BookStore) MarkFilesPresent(ctx context.Context, fileIDs []int64) error {
	if len(fileIDs) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE book_files SET missing = false WHERE id = ANY($1)`, fileIDs)
	return err
}

// BooksWithoutFiles returns books in a library whose every file is missing.
func (s *BookStore) BooksWithoutFiles(ctx context.Context, libraryID int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT b.id FROM books b
		  WHERE b.library_id = $1 AND NOT b.deleted
		    AND NOT EXISTS (SELECT 1 FROM book_files bf
		                     WHERE bf.book_id = b.id AND NOT bf.missing)`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
