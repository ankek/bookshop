package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// BookFilter is the parsed query string of GET /api/v1/books.
//
// Multi-valued parameters are ORed within a kind and ANDed across kinds
// (api-structure.md §7.4), which is what makes the filter sidebar behave the
// way users expect: two authors widen the result, an author plus a language
// narrows it.
type BookFilter struct {
	LibraryIDs []int64
	Authors    []string
	Series     []string
	Categories []string
	Languages  []string
	Formats    []domain.FileType
	// ReadStatus is the caller's own reading status (UNREAD, READING, READ),
	// ORed within the kind. The user is the one List was called for, never a
	// field of the filter, so one user cannot filter by another's status.
	ReadStatus []string
	Search     string
	// MatchScoreMax keeps books whose metadata match score is set and at most
	// this value (FR-019). Never-enriched books (NULL score) are excluded.
	MatchScoreMax *int
}

// BookSortFields maps API-visible sort fields to vetted SQL expressions.
//
// The sort parameter is the one place a list endpoint would otherwise
// concatenate user input into SQL, so nothing reaches the query that is not a
// key of this map (api-structure.md §4).
var BookSortFields = map[string]string{
	"title":        "lower(m.title)",
	"addedAt":      "b.added_at",
	"updatedAt":    "b.updated_at",
	"seriesName":   "lower(m.series_name)",
	"seriesNumber": "m.series_number",
	"publisher":    "lower(m.publisher)",
	"pageCount":    "m.page_count",
	"language":     "lower(m.language)",
	// FR-019: the stored 0..100 match score. NULLS LAST is appended by
	// nullsLast so never-enriched books trail in both directions.
	"metadataMatchScore": matchScoreExpr,
}

const matchScoreExpr = "m.match_score"

// nullsLast appends NULLS LAST to the match-score terms of an ORDER BY body.
func nullsLast(orderBy string) string {
	parts := strings.Split(orderBy, ",")
	for i, p := range parts {
		if strings.HasPrefix(strings.TrimSpace(p), matchScoreExpr+" ") {
			parts[i] = p + " NULLS LAST"
		}
	}
	return strings.Join(parts, ",")
}

// ActiveBookPred is the one predicate that says a book is active (FR-020..FR-022).
// It matches the partial index predicate of books_library_active_idx, so the
// list query keeps using that index. Alias b is mandatory.
const ActiveBookPred = "NOT b.deleted AND b.duplicate_of IS NULL"

// visibleBooks is the predicate every read path shares: not soft-deleted, and
// in a library the caller was granted. A user cannot see, search, or address a
// book in a library they were not assigned (input.md §2B), so the restriction
// lives in the query rather than in a post-filter that a future call site
// could forget.
func visibleBooks(qb *queryBuilder, user *domain.User) {
	qb.where(ActiveBookPred)
	if !user.Admin {
		qb.where("b.library_id = ANY(" + qb.arg(user.LibraryIDs) + ")")
	}
}

// List returns one page of books matching the filter.
func (s *BookStore) List(
	ctx context.Context,
	user *domain.User,
	f BookFilter,
	orderBy string,
	limit, offset int32,
) ([]*domain.Book, int64, error) {
	countSQL, idSQL, countArgs, args := buildListSQL(user, f, orderBy, limit, offset)

	var total int64
	if err := s.pool.QueryRow(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count books: %w", err)
	}
	if total == 0 {
		return []*domain.Book{}, 0, nil
	}

	rows, err := s.pool.Query(ctx, idSQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("select book ids: %w", err)
	}
	ids, err := scanIDColumn(rows)
	if err != nil {
		return nil, 0, err
	}

	books, err := s.hydrate(ctx, ids)
	return books, total, err
}

// buildListSQL renders the count and id-page statements of List.
func buildListSQL(user *domain.User, f BookFilter, orderBy string, limit, offset int32) (countSQL, idSQL string, countArgs, args []any) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	applyBookFilter(qb, user.ID, f)

	where := qb.whereClause()
	orderBy = nullsLast(orderBy)

	// The joins below multiply rows across the multi-valued author and
	// category associations, so both the count and the id selection are
	// DISTINCT. Without it pagination totals are wrong for every book with two
	// authors (input.md §4, RULE ENGINE — the same hazard).
	countSQL = `SELECT count(DISTINCT b.id) FROM books b
	             JOIN book_metadata m ON m.book_id = b.id ` + qb.joins() + where
	// The count binds only the filter arguments, not LIMIT and OFFSET.
	countArgs = append([]any(nil), qb.args()...)

	// Two-step read: page over ids first, then hydrate. Hydrating in one query
	// would return a row per file per author and require de-duplicating a
	// paginated result in application memory, which cannot be done correctly.
	idSQL = `SELECT DISTINCT b.id, ` + orderBy2Selection(orderBy) + `
	            FROM books b JOIN book_metadata m ON m.book_id = b.id ` + qb.joins() + where + `
	           ORDER BY ` + orderBy + `, b.id
	           LIMIT ` + qb.arg(limit) + ` OFFSET ` + qb.arg(offset)
	return countSQL, idSQL, countArgs, qb.args()
}

// Random returns up to limit books drawn at random from the caller's visible
// books.
func (s *BookStore) Random(ctx context.Context, user *domain.User, limit int) ([]domain.Book, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)

	rows, err := s.pool.Query(ctx,
		`SELECT b.id FROM books b `+qb.whereClause()+` ORDER BY random() LIMIT `+qb.arg(limit), qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("random books: %w", err)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}

	hydrated, err := s.hydrate(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Book, len(hydrated))
	for i, b := range hydrated {
		out[i] = *b
	}
	return out, nil
}

// ByID reads one book the caller is allowed to see.
func (s *BookStore) ByID(ctx context.Context, user *domain.User, id int64) (*domain.Book, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	qb.where("b.id = " + qb.arg(id))

	var found int64
	err := s.pool.QueryRow(ctx,
		`SELECT b.id FROM books b `+qb.whereClause(), qb.args()...).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	books, err := s.hydrate(ctx, []int64{found})
	if err != nil {
		return nil, err
	}
	if len(books) == 0 {
		return nil, ErrNotFound
	}
	return books[0], nil
}

// FileByID reads one file of a book the caller is allowed to see.
//
// The library check is part of the query rather than a check on the loaded
// row: a user without access to a library must have no path to its files,
// including by constructing a request by hand (input.md §2B).
func (s *BookStore) FileByID(ctx context.Context, user *domain.User, bookID, fileID int64) (*domain.BookFile, error) {
	qb := newQueryBuilder()
	visibleBooks(qb, user)
	qb.where("bf.book_id = " + qb.arg(bookID))
	qb.where("bf.id = " + qb.arg(fileID))
	// A file marked missing is not on disk. Serving it would 404 from the
	// filesystem anyway; refusing it here says why.
	qb.where("NOT bf.missing")

	row := s.pool.QueryRow(ctx,
		`SELECT bf.id, bf.book_id, bf.file_sub_path, bf.file_name, bf.file_type,
		        bf.size_bytes, bf.file_hash, bf.modified_at, bf.added_at, bf.drm_protected,
		        bf.archive_entry
		   FROM book_files bf JOIN books b ON b.id = bf.book_id `+qb.whereClause(), qb.args()...)

	f, err := scanBookFile(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

// SoftDeleteBook hides one book, retaining the row so a returning file
// restores it with its history.
func (s *BookStore) SoftDeleteBook(ctx context.Context, id int64) ([]Promotion, error) {
	var promos []Promotion
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT id FROM books WHERE id = $1 FOR UPDATE`, id); err != nil {
			return err
		}
		gone, err := queryIDs(ctx, tx,
			`UPDATE books SET deleted = true, deleted_at = now(), updated_at = now()
			  WHERE id = $1 AND NOT deleted RETURNING id`, id)
		if err != nil {
			return err
		}
		if len(gone) == 0 {
			return ErrNotFound
		}
		promos, err = PromoteOnKeeperLoss(ctx, tx, gone)
		return err
	})
	if errors.Is(err, ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("soft delete book: %w", err)
	}
	return promos, nil
}

// PurgeBook removes a book row outright (the hard delete behind
// DELETE /books/{id}?deleteFiles=true).
//
// Used only when the caller asked for the files to be deleted too: once the
// files are gone there is no history to restore and leaving a soft-deleted row
// would make the book reappear as "missing" forever. A keeper's best live copy
// is promoted first, in the same transaction, so the FK's SET NULL never makes
// a copy visible by accident (FR-028).
func (s *BookStore) PurgeBook(ctx context.Context, id int64) ([]Promotion, error) {
	var promos []Promotion
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ids, err := queryIDs(ctx, tx, `SELECT id FROM books WHERE id = $1 FOR UPDATE`, id)
		if err != nil || len(ids) == 0 {
			return err
		}
		if promos, err = PromoteOnKeeperLoss(ctx, tx, ids); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM books WHERE id = $1`, id)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("purge book: %w", err)
	}
	return promos, nil
}

// UpsertCover records that a book's cover was written.
func (s *BookStore) UpsertCover(ctx context.Context, bookID int64, hash string, width, height int32) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := upsertCoverRow(ctx, tx, bookID, hash, width, height, nil); err != nil {
		return fmt.Errorf("upsert cover: %w", err)
	}

	// book_metadata.cover_updated_at is what the wire exposes, so it is kept
	// in step here rather than joined at read time on every book row.
	if _, err := tx.Exec(ctx,
		`UPDATE book_metadata SET cover_updated_at = now() WHERE book_id = $1`, bookID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// coverExecer is the Exec side of a pgx tx or pool.
type coverExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// upsertCoverRow writes the book_covers row (hash and dimensions). at is the
// row's updated_at; nil means now(). It is the single statement behind
// UpsertCover, RefreshCover and UpsertCoverTx.
func upsertCoverRow(ctx context.Context, q coverExecer, bookID int64, hash string, width, height int32, at *time.Time) error {
	_, err := q.Exec(ctx,
		`INSERT INTO book_covers (book_id, cover_hash, width, height, updated_at)
		 VALUES ($1, $2, $3, $4, coalesce($5::timestamptz, now()))
		 ON CONFLICT (book_id) DO UPDATE
		    SET cover_hash = EXCLUDED.cover_hash, width = EXCLUDED.width,
		        height = EXCLUDED.height, updated_at = EXCLUDED.updated_at`,
		bookID, hash, width, height, at)
	return err
}

// CoverHash returns the stored cover hash, or "" when the book has no cover.
func (s *BookStore) CoverHash(ctx context.Context, bookID int64) (string, error) {
	var hash string
	err := s.pool.QueryRow(ctx,
		`SELECT cover_hash FROM book_covers WHERE book_id = $1`, bookID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return hash, err
}

// hydrate loads books, metadata (values, locks, provenance, score), files,
// authors, categories, tags and external ids for the given ids, preserving the
// order the ids were given in. Every association is one batched query over
// the whole id set, never one query per book.
func (s *BookStore) hydrate(ctx context.Context, ids []int64) ([]*domain.Book, error) {
	if len(ids) == 0 {
		return []*domain.Book{}, nil
	}

	rows, err := s.pool.Query(ctx,
		`SELECT b.id, b.library_id, b.deleted, b.deleted_at, b.added_at, b.updated_at,
		        `+metadataColumns+`
		   FROM books b JOIN book_metadata m ON m.book_id = b.id
		  WHERE b.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("hydrate books: %w", err)
	}
	defer rows.Close()

	byID := make(map[int64]*domain.Book, len(ids))
	for rows.Next() {
		var b domain.Book
		dest := append([]any{&b.ID, &b.LibraryID, &b.Deleted, &b.DeletedAt, &b.AddedAt, &b.UpdatedAt},
			metadataDest(&b.Metadata)...)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		b.Metadata.BookID = b.ID
		b.Metadata.Authors = []string{}
		b.Metadata.Categories = []string{}
		b.Metadata.Tags = []string{}
		if b.Metadata.FieldSources == nil {
			b.Metadata.FieldSources = map[string]string{}
		}
		b.Metadata.ExternalIDs = map[string]string{}
		b.Files = []domain.BookFile{}
		byID[b.ID] = &b
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if err := s.attachFiles(ctx, ids, byID); err != nil {
		return nil, err
	}
	if err := s.attachNames(ctx, ids, byID,
		`SELECT ba.book_id, a.name FROM book_authors ba JOIN authors a ON a.id = ba.author_id
		  WHERE ba.book_id = ANY($1) ORDER BY ba.position, a.name`,
		func(b *domain.Book, name string) { b.Metadata.Authors = append(b.Metadata.Authors, name) }); err != nil {
		return nil, err
	}
	if err := s.attachNames(ctx, ids, byID,
		`SELECT bc.book_id, c.name FROM book_categories bc JOIN categories c ON c.id = bc.category_id
		  WHERE bc.book_id = ANY($1) ORDER BY c.name`,
		func(b *domain.Book, name string) { b.Metadata.Categories = append(b.Metadata.Categories, name) }); err != nil {
		return nil, err
	}
	if err := s.attachNames(ctx, ids, byID,
		`SELECT bt.book_id, g.name FROM book_tags bt JOIN tags g ON g.id = bt.tag_id
		  WHERE bt.book_id = ANY($1) ORDER BY lower(g.name), g.name`,
		func(b *domain.Book, name string) { b.Metadata.Tags = append(b.Metadata.Tags, name) }); err != nil {
		return nil, err
	}
	if err := scanExternalIDs(ctx, s.pool, ids, func(bookID int64, provider, id string) {
		if b, ok := byID[bookID]; ok {
			b.Metadata.ExternalIDs[provider] = id
		}
	}); err != nil {
		return nil, err
	}

	out := make([]*domain.Book, 0, len(ids))
	for _, id := range ids {
		if b, ok := byID[id]; ok {
			out = append(out, b)
		}
	}
	return out, nil
}

func (s *BookStore) attachFiles(ctx context.Context, ids []int64, byID map[int64]*domain.Book) error {
	rows, err := s.pool.Query(ctx,
		`SELECT bf.id, bf.book_id, bf.file_sub_path, bf.file_name, bf.file_type,
		        bf.size_bytes, bf.file_hash, bf.modified_at, bf.added_at, bf.drm_protected,
		        bf.archive_entry
		   FROM book_files bf
		  WHERE bf.book_id = ANY($1) AND NOT bf.missing
		  ORDER BY bf.file_name`, ids)
	if err != nil {
		return fmt.Errorf("attach files: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		f, err := scanBookFile(rows)
		if err != nil {
			return err
		}
		if b, ok := byID[f.BookID]; ok {
			b.Files = append(b.Files, *f)
		}
	}
	return rows.Err()
}

func (s *BookStore) attachNames(
	ctx context.Context,
	ids []int64,
	byID map[int64]*domain.Book,
	query string,
	add func(*domain.Book, string),
) error {
	rows, err := s.pool.Query(ctx, query, ids)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var bookID int64
		var name string
		if err := rows.Scan(&bookID, &name); err != nil {
			return err
		}
		if b, ok := byID[bookID]; ok {
			add(b, name)
		}
	}
	return rows.Err()
}

// applyBookFilter renders the filter as bound predicates.
//
// Every value is a parameter; nothing is interpolated. Text comparisons are
// explicitly case-insensitive because MariaDB did that for free and PostgreSQL
// does not — dropping it would silently change what every filter returns
// (api-structure.md §9).
func applyBookFilter(qb *queryBuilder, userID int64, f BookFilter) {
	if len(f.LibraryIDs) > 0 {
		qb.where("b.library_id = ANY(" + qb.arg(f.LibraryIDs) + ")")
	}
	if len(f.Authors) > 0 {
		qb.join("JOIN book_authors fba ON fba.book_id = b.id")
		qb.join("JOIN authors fa ON fa.id = fba.author_id")
		qb.where("lower(fa.name) = ANY(" + qb.arg(lowerAll(f.Authors)) + ")")
	}
	if len(f.Categories) > 0 {
		qb.join("JOIN book_categories fbc ON fbc.book_id = b.id")
		qb.join("JOIN categories fc ON fc.id = fbc.category_id")
		qb.where("lower(fc.name) = ANY(" + qb.arg(lowerAll(f.Categories)) + ")")
	}
	if len(f.Series) > 0 {
		qb.where("lower(m.series_name) = ANY(" + qb.arg(lowerAll(f.Series)) + ")")
	}
	if len(f.Languages) > 0 {
		qb.where("lower(m.language) = ANY(" + qb.arg(lowerAll(f.Languages)) + ")")
	}
	if len(f.Formats) > 0 {
		qb.where("EXISTS (SELECT 1 FROM book_files ff WHERE ff.book_id = b.id" +
			" AND NOT ff.missing AND ff.file_type = ANY(" +
			qb.arg(fileTypeStrings(f.Formats)) + "))")
	}
	if len(f.ReadStatus) > 0 {
		// Absent row = UNREAD (data-model.md), hence the LEFT JOIN and the
		// coalesce. The join is keyed on (user_id, book_id), the primary key,
		// so it never multiplies rows.
		qb.join("LEFT JOIN user_book_status rs ON rs.book_id = b.id AND rs.user_id = " + qb.arg(userID))
		qb.where("coalesce(rs.status, 'UNREAD') = ANY(" + qb.arg(f.ReadStatus) + ")")
	}
	if f.MatchScoreMax != nil {
		// Non-null and <= max: the predicate implies the partial index's
		// IS NOT NULL condition, so the planner may use it (FR-019).
		qb.where("m.match_score IS NOT NULL AND m.match_score <= " + qb.arg(*f.MatchScoreMax))
	}
	if f.Search != "" {
		// Full-text over the generated search_vector, replacing the Java app's
		// denormalized searchText column and its substring scans (input.md §4).
		// Authors are not in the vector — they live in their own table — so
		// they are matched alongside it.
		qb.where("(m.search_vector @@ websearch_to_tsquery('simple', " + qb.arg(f.Search) + ")" +
			" OR EXISTS (SELECT 1 FROM book_authors sba JOIN authors sa ON sa.id = sba.author_id" +
			"            WHERE sba.book_id = b.id AND sa.name ILIKE " + qb.arg("%"+f.Search+"%") + "))")
	}
}

// orderBy2Selection projects the ORDER BY expressions into the SELECT list.
//
// PostgreSQL requires every ORDER BY expression to appear in the selection of
// a SELECT DISTINCT. Deriving it from the same string that orders the query
// keeps the two from drifting apart.
func orderBy2Selection(orderBy string) string {
	parts := strings.Split(orderBy, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		expr := strings.TrimSpace(p)
		expr = strings.TrimSuffix(expr, " NULLS LAST")
		expr = strings.TrimSuffix(strings.TrimSuffix(expr, " ASC"), " DESC")
		out = append(out, expr)
	}
	return strings.Join(out, ", ")
}

func scanIDColumn(rows pgx.Rows) ([]int64, error) {
	defer rows.Close()

	ids := []int64{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, err
		}
		id, ok := values[0].(int64)
		if !ok {
			return nil, fmt.Errorf("unexpected id type %T", values[0])
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func scanBookFile(row pgx.Row) (*domain.BookFile, error) {
	var f domain.BookFile
	var fileType string
	if err := row.Scan(&f.ID, &f.BookID, &f.FileSubPath, &f.FileName, &fileType,
		&f.SizeBytes, &f.FileHash, &f.ModifiedAt, &f.AddedAt, &f.DRMProtected, &f.ArchiveEntry); err != nil {
		return nil, err
	}
	f.FileType = domain.FileType(fileType)
	return &f, nil
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

func fileTypeStrings(in []domain.FileType) []string {
	out := make([]string, len(in))
	for i, t := range in {
		out[i] = string(t)
	}
	return out
}

// queryBuilder accumulates bound predicates and de-duplicated joins.
//
// It exists so that no read path concatenates a user-supplied value into SQL:
// arg() appends to the parameter list and returns the placeholder, so writing
// a value into the query text is not a thing a call site can do by accident.
type queryBuilder struct {
	predicates []string
	joinList   []string
	joinSeen   map[string]bool
	params     []any
}

func newQueryBuilder() *queryBuilder {
	return &queryBuilder{joinSeen: map[string]bool{}}
}

// arg binds a value and returns its placeholder.
func (q *queryBuilder) arg(v any) string {
	q.params = append(q.params, v)
	return "$" + strconv.Itoa(len(q.params))
}

func (q *queryBuilder) where(pred string) { q.predicates = append(q.predicates, pred) }

func (q *queryBuilder) join(clause string) {
	if q.joinSeen[clause] {
		return
	}
	q.joinSeen[clause] = true
	q.joinList = append(q.joinList, clause)
}

func (q *queryBuilder) joins() string {
	if len(q.joinList) == 0 {
		return ""
	}
	return " " + strings.Join(q.joinList, " ") + " "
}

func (q *queryBuilder) whereClause() string {
	if len(q.predicates) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(q.predicates, " AND ")
}

func (q *queryBuilder) args() []any { return q.params }
