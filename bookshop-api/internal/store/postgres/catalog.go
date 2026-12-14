package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// CatalogStore serves the author, series, and search views.
//
// Authors and series are first-class browse surfaces (input.md §2B), but only
// authors are an entity: a series is derived from book metadata and therefore
// has no id of its own, which is why its resource is keyed by name.
type CatalogStore struct{ pool *pgxpool.Pool }

// NewCatalogStore builds a CatalogStore.
func NewCatalogStore(pool *pgxpool.Pool) *CatalogStore { return &CatalogStore{pool: pool} }

// Author is one author with the number of books the caller can see.
type Author struct {
	ID        int64
	Name      string
	BookCount int64
}

// Series is one series with the number of books the caller can see.
type Series struct {
	Name      string
	BookCount int64
	Total     *int32
}

// LibraryCount is one library assigned to the caller with the number of books
// the caller can see in it.
type LibraryCount struct {
	ID        int64
	Name      string
	BookCount int64
}

// FormatCount is one file format with the number of visible books that have a
// present (not missing) file of that format.
type FormatCount struct {
	Format    domain.FileType
	BookCount int64
}

// AuthorSortFields maps API-visible sort fields to vetted SQL expressions.
var AuthorSortFields = map[string]string{
	"name":      "lower(a.name)",
	"bookCount": "count(DISTINCT b.id)",
}

// SeriesSortFields maps API-visible sort fields to vetted SQL expressions.
var SeriesSortFields = map[string]string{
	"name":      "lower(m.series_name)",
	"bookCount": "count(DISTINCT b.id)",
}

// Authors returns one page of authors, counted over the caller's visible
// books.
//
// The count is of visible books, not of all books: an author whose every book
// lives in a library the caller was not granted must not appear at all, or the
// author list becomes a directory of what the user is not allowed to read.
func (s *CatalogStore) Authors(
	ctx context.Context,
	user *domain.User,
	search string,
	orderBy string,
	limit, offset int32,
) ([]Author, int64, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	if search != "" {
		qb.where("a.name ILIKE " + qb.arg("%"+search+"%"))
	}

	from := `FROM authors a
	         JOIN book_authors ba ON ba.author_id = a.id
	         JOIN books b ON b.id = ba.book_id ` + qb.whereClause()

	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT a.id) `+from, qb.args()...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count authors: %w", err)
	}

	rows, err := s.pool.Query(ctx,
		`SELECT a.id, a.name, count(DISTINCT b.id) `+from+`
		  GROUP BY a.id, a.name
		  ORDER BY `+orderBy+`, a.id
		  LIMIT `+qb.arg(limit)+` OFFSET `+qb.arg(offset), qb.args()...)
	if err != nil {
		return nil, 0, fmt.Errorf("list authors: %w", err)
	}
	defer rows.Close()

	out := []Author{}
	for rows.Next() {
		var a Author
		if err := rows.Scan(&a.ID, &a.Name, &a.BookCount); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// AuthorByID reads one author, restricted to authors with a visible book.
func (s *CatalogStore) AuthorByID(ctx context.Context, user *domain.User, id int64) (Author, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	qb.where("a.id = " + qb.arg(id))

	var a Author
	err := s.pool.QueryRow(ctx,
		`SELECT a.id, a.name, count(DISTINCT b.id)
		   FROM authors a
		   JOIN book_authors ba ON ba.author_id = a.id
		   JOIN books b ON b.id = ba.book_id `+qb.whereClause()+`
		  GROUP BY a.id, a.name`, qb.args()...).Scan(&a.ID, &a.Name, &a.BookCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// SeriesList returns one page of series names.
//
// Grouping is on lower(series_name) because MariaDB compared case
// insensitively: without it "Dune" and "dune" become two series and every
// user's series view silently splits in half (api-structure.md §9). The
// displayed name is the alphabetically first spelling, chosen deterministically
// so the label does not flip between requests.
func (s *CatalogStore) SeriesList(
	ctx context.Context,
	user *domain.User,
	search string,
	orderBy string,
	limit, offset int32,
) ([]Series, int64, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	qb.where("m.series_name IS NOT NULL")
	if search != "" {
		qb.where("m.series_name ILIKE " + qb.arg("%"+search+"%"))
	}

	from := `FROM books b JOIN book_metadata m ON m.book_id = b.id ` + qb.whereClause()

	var total int64
	if err := s.pool.QueryRow(ctx,
		`SELECT count(DISTINCT lower(m.series_name)) `+from, qb.args()...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count series: %w", err)
	}

	rows, err := s.pool.Query(ctx,
		`SELECT min(m.series_name), count(DISTINCT b.id), max(m.series_total) `+from+`
		  GROUP BY lower(m.series_name)
		  ORDER BY `+seriesOrderBy(orderBy)+`
		  LIMIT `+qb.arg(limit)+` OFFSET `+qb.arg(offset), qb.args()...)
	if err != nil {
		return nil, 0, fmt.Errorf("list series: %w", err)
	}
	defer rows.Close()

	out := []Series{}
	for rows.Next() {
		var v Series
		if err := rows.Scan(&v.Name, &v.BookCount, &v.Total); err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// SeriesByName reads one series by name, matched case-insensitively.
func (s *CatalogStore) SeriesByName(ctx context.Context, user *domain.User, name string) (Series, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	qb.where("lower(m.series_name) = lower(" + qb.arg(name) + ")")

	var v Series
	err := s.pool.QueryRow(ctx,
		`SELECT min(m.series_name), count(DISTINCT b.id), max(m.series_total)
		   FROM books b JOIN book_metadata m ON m.book_id = b.id `+qb.whereClause()+`
		  GROUP BY lower(m.series_name)`, qb.args()...).Scan(&v.Name, &v.BookCount, &v.Total)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

// seriesOrderBy rewrites the book-level sort expressions for the grouped
// series query, where the bare column is not available.
func seriesOrderBy(orderBy string) string {
	switch orderBy {
	case SeriesSortFields["bookCount"]:
		return "count(DISTINCT b.id), lower(min(m.series_name))"
	case SeriesSortFields["bookCount"] + " DESC":
		return "count(DISTINCT b.id) DESC, lower(min(m.series_name))"
	case SeriesSortFields["name"] + " DESC":
		return "lower(min(m.series_name)) DESC"
	default:
		return "lower(min(m.series_name))"
	}
}

// Libraries returns the libraries assigned to the caller with their visible
// book counts. Administrators see every library, empty ones with a count of 0.
func (s *CatalogStore) Libraries(ctx context.Context, user *domain.User) ([]LibraryCount, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)

	libJoin := ""
	if !user.Admin {
		libJoin = ` JOIN user_libraries ul ON ul.library_id = l.id AND ul.user_id = ` + qb.arg(user.ID)
	}

	rows, err := s.pool.Query(ctx,
		`SELECT l.id, l.name, count(b.id)
		   FROM libraries l`+libJoin+`
		   LEFT JOIN books b ON b.library_id = l.id AND `+strings.Join(qb.predicates, " AND ")+`
		  GROUP BY l.id, l.name
		  ORDER BY l.name, l.id`, qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("list library counts: %w", err)
	}
	defer rows.Close()

	out := []LibraryCount{}
	for rows.Next() {
		var l LibraryCount
		if err := rows.Scan(&l.ID, &l.Name, &l.BookCount); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Formats returns the file formats present in the caller's visible books.
func (s *CatalogStore) Formats(ctx context.Context, user *domain.User) ([]FormatCount, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)

	rows, err := s.pool.Query(ctx,
		`SELECT f.file_type, count(DISTINCT b.id)
		   FROM books b JOIN book_files f ON f.book_id = b.id AND NOT f.missing `+qb.whereClause()+`
		  GROUP BY f.file_type
		  ORDER BY f.file_type`, qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("list format counts: %w", err)
	}
	defer rows.Close()

	out := []FormatCount{}
	for rows.Next() {
		var c FormatCount
		if err := rows.Scan(&c.Format, &c.BookCount); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// LatestUpdate returns the newest updated_at among the caller's visible books,
// or the Unix epoch when there are none.
func (s *CatalogStore) LatestUpdate(ctx context.Context, user *domain.User) (time.Time, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)

	var latest *time.Time
	if err := s.pool.QueryRow(ctx,
		`SELECT max(b.updated_at) FROM books b `+qb.whereClause(), qb.args()...).Scan(&latest); err != nil {
		return time.Time{}, fmt.Errorf("latest update: %w", err)
	}
	if latest == nil {
		return time.Unix(0, 0), nil
	}
	return *latest, nil
}
