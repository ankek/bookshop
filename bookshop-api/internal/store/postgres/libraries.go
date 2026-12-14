package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// LibraryStore reads and writes libraries.
type LibraryStore struct{ pool *pgxpool.Pool }

// NewLibraryStore builds a LibraryStore.
func NewLibraryStore(pool *pgxpool.Pool) *LibraryStore { return &LibraryStore{pool: pool} }

const libraryColumns = `l.id, l.name, l.organization_mode, l.allowed_formats,
	l.format_priority, l.watch, l.watch_mode, l.poll_interval_seconds, l.file_naming_pattern, l.scan_archives, l.created_at, l.updated_at`

// List returns the libraries visible to a user.
//
// A non-admin sees only assigned libraries: a user cannot see, search, or
// address a book in a library they were not granted (input.md §2B). The filter
// is applied in SQL rather than after the fact so it cannot be forgotten by a
// caller.
func (s *LibraryStore) List(ctx context.Context, user *domain.User) ([]*domain.Library, error) {
	query := `SELECT ` + libraryColumns + ` FROM libraries l`
	args := []any{}

	if !user.Admin {
		query += ` JOIN user_libraries ul ON ul.library_id = l.id AND ul.user_id = $1`
		args = append(args, user.ID)
	}
	query += ` ORDER BY l.name`

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	defer rows.Close()

	libs, err := scanLibraries(rows)
	if err != nil {
		return nil, err
	}
	return libs, s.attachPaths(ctx, libs)
}

// ByID reads one library.
func (s *LibraryStore) ByID(ctx context.Context, id int64) (*domain.Library, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+libraryColumns+` FROM libraries l WHERE l.id = $1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	libs, err := scanLibraries(rows)
	if err != nil {
		return nil, err
	}
	if len(libs) == 0 {
		return nil, ErrNotFound
	}
	if err := s.attachPaths(ctx, libs); err != nil {
		return nil, err
	}
	return libs[0], nil
}

func scanLibraries(rows pgx.Rows) ([]*domain.Library, error) {
	libs := []*domain.Library{}
	for rows.Next() {
		var l domain.Library
		var allowed, priority []string
		if err := rows.Scan(&l.ID, &l.Name, &l.OrganizationMode, &allowed, &priority,
			&l.Watch, &l.WatchMode, &l.PollIntervalSeconds, &l.FileNamingPattern, &l.ScanArchives, &l.CreatedAt, &l.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan library: %w", err)
		}
		l.AllowedFormats = toFileTypes(allowed)
		l.FormatPriority = toFileTypes(priority)
		libs = append(libs, &l)
	}
	return libs, rows.Err()
}

func toFileTypes(in []string) []domain.FileType {
	out := make([]domain.FileType, 0, len(in))
	for _, s := range in {
		out = append(out, domain.FileType(s))
	}
	return out
}

func toStrings(in []domain.FileType) []string {
	out := make([]string, 0, len(in))
	for _, t := range in {
		out = append(out, string(t))
	}
	return out
}

// attachPaths loads paths for the given libraries in one query rather than
// per library: joining them into the main query would multiply rows across a
// multi-valued association.
func (s *LibraryStore) attachPaths(ctx context.Context, libs []*domain.Library) error {
	if len(libs) == 0 {
		return nil
	}

	byID := make(map[int64]*domain.Library, len(libs))
	ids := make([]int64, 0, len(libs))
	for _, l := range libs {
		l.Paths = []domain.LibraryPath{}
		byID[l.ID] = l
		ids = append(ids, l.ID)
	}

	rows, err := s.pool.Query(ctx,
		`SELECT id, library_id, path FROM library_paths WHERE library_id = ANY($1) ORDER BY path`, ids)
	if err != nil {
		return fmt.Errorf("read library paths: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var p domain.LibraryPath
		if err := rows.Scan(&p.ID, &p.LibraryID, &p.Path); err != nil {
			return err
		}
		if l, ok := byID[p.LibraryID]; ok {
			l.Paths = append(l.Paths, p)
		}
	}
	return rows.Err()
}

// CreateLibraryParams describes a new library. Paths are root-relative.
type CreateLibraryParams struct {
	Name              string
	Paths             []string
	OrganizationMode  domain.OrganizationMode
	AllowedFormats    []domain.FileType
	FormatPriority    []domain.FileType
	Watch             bool
	FileNamingPattern *string
	// WatchMode and PollIntervalSeconds are optional; nil keeps the DB default.
	WatchMode           *domain.WatchMode
	PollIntervalSeconds *int32
	// ScanArchives nil is false on create.
	ScanArchives *bool
}

// Create inserts a library and its paths in one transaction.
func (s *LibraryStore) Create(ctx context.Context, p CreateLibraryParams) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var id int64
	err = tx.QueryRow(ctx,
		`INSERT INTO libraries (name, organization_mode, allowed_formats, format_priority,
		                        watch, file_naming_pattern, watch_mode, poll_interval_seconds, scan_archives)
		 VALUES ($1, $2, $3, $4, $5, $6,
		         COALESCE($7, 'AUTO'), COALESCE($8, 300), COALESCE($9, false)) RETURNING id`,
		p.Name, string(p.OrganizationMode), toStrings(p.AllowedFormats),
		toStrings(p.FormatPriority), p.Watch, p.FileNamingPattern,
		watchModePtr(p.WatchMode), p.PollIntervalSeconds, p.ScanArchives).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return 0, ErrConflict
		}
		return 0, fmt.Errorf("insert library: %w", err)
	}

	for _, path := range p.Paths {
		if _, err := tx.Exec(ctx,
			`INSERT INTO library_paths (library_id, path) VALUES ($1, $2)`, id, path); err != nil {
			return 0, fmt.Errorf("insert library path: %w", err)
		}
	}

	return id, tx.Commit(ctx)
}

// UpdateLibraryParams edits a library. Nil fields are left unchanged.
type UpdateLibraryParams struct {
	Name                *string
	Paths               []string
	OrganizationMode    *domain.OrganizationMode
	AllowedFormats      []domain.FileType
	FormatPriority      []domain.FileType
	Watch               *bool
	WatchMode           *domain.WatchMode
	PollIntervalSeconds *int32
	FileNamingPattern   *string
	ClearNamingPattern  bool
	// ScanArchives nil keeps the stored value.
	ScanArchives *bool
}

// Update edits a library.
func (s *LibraryStore) Update(ctx context.Context, id int64, p UpdateLibraryParams) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// COALESCE leaves a column unchanged when its parameter is null, so one
	// statement serves every combination of supplied fields.
	tag, err := tx.Exec(ctx,
		`UPDATE libraries SET
		     name              = COALESCE($2, name),
		     organization_mode = COALESCE($3, organization_mode),
		     allowed_formats   = COALESCE($4, allowed_formats),
		     format_priority   = COALESCE($5, format_priority),
		     watch             = COALESCE($6, watch),
		     file_naming_pattern = CASE WHEN $7::boolean THEN NULL
		                                ELSE COALESCE($8, file_naming_pattern) END,
		     watch_mode        = COALESCE($9, watch_mode),
		     poll_interval_seconds = COALESCE($10, poll_interval_seconds),
		     scan_archives     = COALESCE($11, scan_archives),
		     updated_at        = now()
		 WHERE id = $1`,
		id, p.Name, orgModePtr(p.OrganizationMode), nullableStrings(toStrings(p.AllowedFormats)),
		nullableStrings(toStrings(p.FormatPriority)), p.Watch,
		p.ClearNamingPattern, p.FileNamingPattern,
		watchModePtr(p.WatchMode), p.PollIntervalSeconds, p.ScanArchives)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return ErrConflict
		}
		return fmt.Errorf("update library: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	if p.Paths != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM library_paths WHERE library_id = $1`, id); err != nil {
			return err
		}
		for _, path := range p.Paths {
			if _, err := tx.Exec(ctx,
				`INSERT INTO library_paths (library_id, path) VALUES ($1, $2)`, id, path); err != nil {
				return err
			}
		}
	}

	return tx.Commit(ctx)
}

func watchModePtr(m *domain.WatchMode) *string {
	if m == nil {
		return nil
	}
	s := string(*m)
	return &s
}

func orgModePtr(m *domain.OrganizationMode) *string {
	if m == nil {
		return nil
	}
	s := string(*m)
	return &s
}

// nullableStrings maps an empty slice to nil so COALESCE leaves the column
// alone rather than overwriting it with an empty array.
func nullableStrings(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// Delete removes a library. Books cascade; files on disk are never touched.
func (s *LibraryStore) Delete(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM libraries WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// BookCount returns the number of visible (not soft-deleted) books.
func (s *LibraryStore) BookCount(ctx context.Context, libraryID int64) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM books b WHERE b.library_id = $1 AND `+ActiveBookPred, libraryID).Scan(&n)
	return n, err
}

// BookCounts returns visible book counts for several libraries at once.
func (s *LibraryStore) BookCounts(ctx context.Context, ids []int64) (map[int64]int64, error) {
	counts := make(map[int64]int64, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}

	rows, err := s.pool.Query(ctx,
		`SELECT b.library_id, count(*) FROM books b
		 WHERE b.library_id = ANY($1) AND `+ActiveBookPred+` GROUP BY b.library_id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var id, n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		counts[id] = n
	}
	return counts, rows.Err()
}

// FileStats returns the file count per format for a library.
func (s *LibraryStore) FileStats(ctx context.Context, libraryID int64) (int64, map[domain.FileType]int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT bf.file_type, count(*)
		   FROM book_files bf JOIN books b ON b.id = bf.book_id
		  WHERE b.library_id = $1 AND NOT b.deleted AND NOT bf.missing
		  GROUP BY bf.file_type`, libraryID)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()

	var total int64
	byFormat := map[domain.FileType]int64{}
	for rows.Next() {
		var t string
		var n int64
		if err := rows.Scan(&t, &n); err != nil {
			return 0, nil, err
		}
		byFormat[domain.FileType(t)] = n
		total += n
	}
	return total, byFormat, rows.Err()
}
