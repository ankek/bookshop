package postgres

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bookshop-app/bookshop/internal/dedup"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// duplicateRowsSQL is the single detection query (research R-5). It returns
// every non-deleted book of the library, hidden copies included, plus a
// soft-deleted keeper that still has a non-deleted hidden copy (flagged
// deleted, A16). The primary file is the first present file by the library's
// format_priority position, then file name (the same choice as
// domain.Book.PrimaryFile); a book with no present file yields ” and 0 (A2,
// A37). Completeness counts eight fields with equal weight (A3, A37): a
// book_covers row, description, ISBN-10 or ISBN-13, publisher, published date,
// series name, language and page count.
const duplicateSelectSQL = `
SELECT b.id, m.title,
       COALESCE(m.isbn13, ''), COALESCE(m.isbn10, ''),
       COALESCE(m.series_number::text, ''), COALESCE(m.language, ''),
       COALESCE(au.names, ARRAY[]::text[]),
       COALESCE(pf.file_type, ''), COALESCE(pf.drm_protected, false),
       COALESCE(pf.archive_entry IS NOT NULL, false), COALESCE(pf.size_bytes, 0),
       b.added_at,
       ( (EXISTS (SELECT 1 FROM book_covers bc WHERE bc.book_id = b.id))::int
       + (COALESCE(m.description, '') <> '')::int
       + (COALESCE(m.isbn13, '') <> '' OR COALESCE(m.isbn10, '') <> '')::int
       + (COALESCE(m.publisher, '') <> '')::int
       + (m.published_date IS NOT NULL)::int
       + (COALESCE(m.series_name, '') <> '')::int
       + (COALESCE(m.language, '') <> '')::int
       + (m.page_count IS NOT NULL)::int ),
       b.duplicate_of, b.deleted
  FROM books b
  JOIN book_metadata m ON m.book_id = b.id
  JOIN libraries l ON l.id = b.library_id
  LEFT JOIN LATERAL (
        SELECT array_agg(a.name ORDER BY ba.position, a.name) AS names
          FROM book_authors ba JOIN authors a ON a.id = ba.author_id
         WHERE ba.book_id = b.id) au ON true
  LEFT JOIN LATERAL (
        SELECT f.file_type, f.drm_protected, f.archive_entry, f.size_bytes
          FROM book_files f
         WHERE f.book_id = b.id AND NOT f.missing
         ORDER BY COALESCE(array_position(l.format_priority, f.file_type), 2147483647), f.file_name, f.id
         LIMIT 1) pf ON true`

// duplicateRowsSQL narrows duplicateSelectSQL to one library's detection set.
const duplicateRowsSQL = duplicateSelectSQL + `
 WHERE b.library_id = $1
   AND (NOT b.deleted
        OR EXISTS (SELECT 1 FROM books c WHERE c.duplicate_of = b.id AND NOT c.deleted))
 ORDER BY b.id`

// DuplicateRows returns one dedup.Row per book of the library for detection:
// hidden copies included, soft-deleted copies excluded, a soft-deleted keeper
// that still has a live hidden copy included and flagged Deleted. The second
// result is the library's format_priority. Rows are streamed into compact
// structs; nothing is scanned through interface{} boxes.
func (s *BookStore) DuplicateRows(ctx context.Context, libraryID int64) ([]dedup.Row, []string, error) {
	var priority []string
	err := s.pool.QueryRow(ctx, `SELECT format_priority FROM libraries WHERE id = $1`, libraryID).Scan(&priority)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("duplicate rows: library priority: %w", err)
	}

	rows, err := s.pool.Query(ctx, duplicateRowsSQL, libraryID)
	if err != nil {
		return nil, nil, fmt.Errorf("duplicate rows: %w", err)
	}
	defer rows.Close()

	var out []dedup.Row
	for rows.Next() {
		var r dedup.Row
		if err := rows.Scan(&r.ID, &r.Title, &r.ISBN13, &r.ISBN10, &r.SeriesNumber, &r.Language,
			&r.Authors, &r.FileType, &r.DRM, &r.InArchive, &r.PrimarySize, &r.AddedAt,
			&r.Completeness, &r.KeeperID, &r.Deleted); err != nil {
			return nil, nil, fmt.Errorf("duplicate rows: scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("duplicate rows: %w", err)
	}
	return out, priority, nil
}

// Dismissals returns the library's "not a duplicate" pairs keyed (min, max).
func (s *BookStore) Dismissals(ctx context.Context, libraryID int64) (map[[2]int64]struct{}, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT book_a, book_b FROM book_duplicate_dismissals WHERE library_id = $1`, libraryID)
	if err != nil {
		return nil, fmt.Errorf("dismissals: %w", err)
	}
	defer rows.Close()
	out := make(map[[2]int64]struct{})
	for rows.Next() {
		var a, b int64
		if err := rows.Scan(&a, &b); err != nil {
			return nil, fmt.Errorf("dismissals: scan: %w", err)
		}
		out[[2]int64{a, b}] = struct{}{}
	}
	return out, rows.Err()
}

// HiddenCopyCounts maps each given keeper id to its number of non-deleted
// hidden copies (A5, R-7). Keepers with none are absent from the map. One
// query serves the whole id set (A25); books_duplicate_of_idx covers it.
func (s *BookStore) HiddenCopyCounts(ctx context.Context, ids []int64) (map[int64]int, error) {
	out := make(map[int64]int, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT duplicate_of, count(*) FROM books
		  WHERE duplicate_of = ANY($1) AND NOT deleted GROUP BY duplicate_of`, ids)
	if err != nil {
		return nil, fmt.Errorf("hidden copy counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("hidden copy counts: scan: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// Copies returns the keeper's non-deleted hidden copies with their files,
// ordered by the rank of their best present file in the library's
// format_priority (absent formats last), then id.
func (s *BookStore) Copies(ctx context.Context, keeperID int64) ([]domain.BookCopy, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT b.id, b.duplicate_hidden_at, l.format_priority
		   FROM books b JOIN libraries l ON l.id = b.library_id
		  WHERE b.duplicate_of = $1 AND NOT b.deleted
		  ORDER BY b.id`, keeperID)
	if err != nil {
		return nil, fmt.Errorf("copies: %w", err)
	}
	defer rows.Close()
	var ids []int64
	hiddenAt := map[int64]time.Time{}
	var priority []string
	for rows.Next() {
		var id int64
		var at *time.Time
		if err := rows.Scan(&id, &at, &priority); err != nil {
			return nil, fmt.Errorf("copies: scan: %w", err)
		}
		ids = append(ids, id)
		if at != nil {
			hiddenAt[id] = *at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("copies: %w", err)
	}
	books, err := s.hydrate(ctx, ids)
	if err != nil {
		return nil, err
	}
	rank := func(b *domain.Book) int {
		best := len(priority)
		for i := range b.Files {
			r := slices.Index(priority, string(b.Files[i].FileType))
			if r < 0 {
				r = len(priority)
			}
			best = min(best, r)
		}
		return best
	}
	slices.SortStableFunc(books, func(a, b *domain.Book) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		return cmp.Compare(a.ID, b.ID)
	})
	out := make([]domain.BookCopy, len(books))
	for i, b := range books {
		out[i] = domain.BookCopy{Book: *b, DuplicateOf: keeperID, HiddenAt: hiddenAt[b.ID]}
	}
	return out, nil
}

// CopyFileByID reads one file of a hidden copy for download through its
// keeper (FR-031, A46). Every condition is part of the one query so a failure
// is indistinguishable from a missing row: the copy is not soft-deleted, its
// live duplicate_of is keeperID, the keeper is not soft-deleted and in a
// library the caller was granted, and the file belongs to the copy and is not
// missing. Read-only: duplicates.go never writes duplicate_of here.
func (s *BookStore) CopyFileByID(ctx context.Context, user *domain.User, copyID, keeperID, fileID int64) (*domain.BookFile, error) {
	args := []any{copyID, keeperID, fileID}
	access := ""
	if !user.Admin {
		args = append(args, user.LibraryIDs)
		access = " AND k.library_id = ANY($4)"
	}
	row := s.pool.QueryRow(ctx,
		`SELECT bf.id, bf.book_id, bf.file_sub_path, bf.file_name, bf.file_type,
		        bf.size_bytes, bf.file_hash, bf.modified_at, bf.added_at, bf.drm_protected,
		        bf.archive_entry
		   FROM book_files bf
		   JOIN books b ON b.id = bf.book_id
		   JOIN books k ON k.id = b.duplicate_of
		  WHERE b.id = $1 AND b.duplicate_of = $2 AND bf.id = $3
		    AND NOT b.deleted AND NOT k.deleted AND NOT bf.missing`+access, args...)
	f, err := scanBookFile(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

// DuplicateExtra is the per-book detail the review list shows beyond what
// detection needs.
type DuplicateExtra struct {
	// ArchiveSubPath is the zip's path when the primary file is an archive
	// entry, "" otherwise.
	ArchiveSubPath string
	// ReadStatusCount is the number of users with a READING or READ status for
	// the book: an aggregate only, never who (A22, principle IV).
	ReadStatusCount int
	// HasCover reports a stored cover.
	HasCover bool
}

// DuplicateExtras returns the listing extras for the given books, keyed by
// book id. One query serves the whole set.
func (s *BookStore) DuplicateExtras(ctx context.Context, ids []int64) (map[int64]DuplicateExtra, error) {
	out := make(map[int64]DuplicateExtra, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT b.id,
       COALESCE(pf.file_sub_path, ''),
       (SELECT count(*) FROM user_book_status s WHERE s.book_id = b.id),
       EXISTS (SELECT 1 FROM book_covers bc WHERE bc.book_id = b.id)
  FROM books b
  JOIN libraries l ON l.id = b.library_id
  LEFT JOIN LATERAL (
        SELECT CASE WHEN f.archive_entry IS NOT NULL THEN f.file_sub_path END AS file_sub_path
          FROM book_files f
         WHERE f.book_id = b.id AND NOT f.missing
         ORDER BY COALESCE(array_position(l.format_priority, f.file_type), 2147483647), f.file_name, f.id
         LIMIT 1) pf ON true
 WHERE b.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("duplicate extras: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var e DuplicateExtra
		if err := rows.Scan(&id, &e.ArchiveSubPath, &e.ReadStatusCount, &e.HasCover); err != nil {
			return nil, fmt.Errorf("duplicate extras: scan: %w", err)
		}
		out[id] = e
	}
	return out, rows.Err()
}

// ---- Mutations (T016) --------------------------------------------------------
//
// Every mutation runs in one transaction. Rows are locked with a single
// ascending-id SELECT ... FOR UPDATE (including the rows the mutation will
// rewrite as a side effect), so two concurrent mutations always acquire locks
// in the same global order and cannot deadlock (NFR-003). The set of related
// rows is computed before locking and re-checked after; if it grew, the
// transaction is retried with the larger set.
//
// Audit: the audit store opens its own transaction (audit.PGStore.Append), so
// rows cannot join this one. Following the existing pattern, the handlers
// (T018) append the BOOK_DUPLICATE_* rows after a successful mutation from the
// result values returned here. Actor is accepted so the signature matches the
// contract and a future in-transaction writer needs no API change.

// ErrKeeperInvalid is returned by Hide when the keeper is deleted, hidden, in
// another library, or listed in its own group (A19).
var ErrKeeperInvalid = errors.New("invalid duplicate keeper")

// ErrStateConflict is returned when a mutation contradicts the current hide
// state: a member hidden under a different keeper (A14), or a keeper change on
// a book that is not a hidden copy (A17).
var ErrStateConflict = errors.New("duplicate state conflict")

// Actor identifies who performed a mutation, for the audit row.
type Actor struct {
	UserID     int64
	Username   string
	RemoteAddr string
}

// HideGroup is one keeper and the books to hide under it.
type HideGroup struct {
	KeeperID int64
	BookIDs  []int64
}

// HideResult mirrors dto.DuplicateHideResult: Hidden is the number of books
// newly hidden, Unchanged those already hidden under the same keeper, Groups
// the number of groups processed, HiddenIDs the newly hidden ids ascending.
type HideResult struct {
	Hidden    int
	Unchanged int
	Groups    int
	HiddenIDs []int64
}

// UnhideResult reports which ids were unhidden and which were not hidden (A18).
type UnhideResult struct {
	Unhidden     int
	Unchanged    int
	UnhiddenIDs  []int64
	UnchangedIDs []int64
	// KeeperIDs are the keepers the unhidden books were hidden under, ascending
	// (their hiddenCopyCount changed; push announces them).
	KeeperIDs []int64
}

// KeeperResult reports a keeper change: HiddenIDs are the old keeper plus its
// siblings, ascending, now hidden under the new keeper.
type KeeperResult struct {
	OldKeeperID int64
	HiddenIDs   []int64
}

// lockedBook is the state of a locked books row.
type lockedBook struct {
	LibraryID int64
	Deleted   bool
	KeeperID  int64 // 0 when duplicate_of IS NULL
}

const maxLockAttempts = 8

func uniqueSorted(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

func isDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001")
}

// dupTx runs body in a transaction holding FOR UPDATE locks, taken in ascending
// id order, on seed plus every id expand reports. expand is evaluated before
// locking and again on the locked state; when the second answer is not already
// locked the attempt restarts with the union. A deadlock or serialization
// failure (which the ordering should make impossible) also restarts; running
// out of attempts reports ErrStateConflict, never a raw SQL error.
func (s *BookStore) dupTx(ctx context.Context, seed []int64,
	expand func(ctx context.Context, tx pgx.Tx, ids []int64) ([]int64, error),
	body func(ctx context.Context, tx pgx.Tx, rows map[int64]lockedBook) error) error {
	want := uniqueSorted(seed)
	for range maxLockAttempts {
		retry, err := s.dupAttempt(ctx, &want, expand, body)
		if err != nil {
			if isDeadlock(err) && ctx.Err() == nil {
				continue
			}
			return err
		}
		if !retry {
			return nil
		}
	}
	return fmt.Errorf("%w: could not lock the affected books", ErrStateConflict)
}

func (s *BookStore) dupAttempt(ctx context.Context, want *[]int64,
	expand func(ctx context.Context, tx pgx.Tx, ids []int64) ([]int64, error),
	body func(ctx context.Context, tx pgx.Tx, rows map[int64]lockedBook) error) (retry bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("duplicates: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ids := *want
	if expand != nil {
		extra, err := expand(ctx, tx, ids)
		if err != nil {
			return false, err
		}
		ids = uniqueSorted(append(slices.Clone(ids), extra...))
	}
	rows, err := lockBooks(ctx, tx, ids)
	if err != nil {
		return false, err
	}
	if expand != nil {
		extra, err := expand(ctx, tx, ids)
		if err != nil {
			return false, err
		}
		for _, id := range extra {
			if _, ok := slices.BinarySearch(ids, id); !ok {
				*want = uniqueSorted(append(ids, extra...))
				return true, nil
			}
		}
	}
	if err := body(ctx, tx, rows); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("duplicates: commit: %w", err)
	}
	return false, nil
}

// lockBooks locks the existing rows among ids in ascending id order.
func lockBooks(ctx context.Context, tx pgx.Tx, ids []int64) (map[int64]lockedBook, error) {
	rows, err := tx.Query(ctx,
		`SELECT id, library_id, deleted, COALESCE(duplicate_of, 0)
		   FROM books WHERE id = ANY($1) ORDER BY id FOR UPDATE`, ids)
	if err != nil {
		return nil, fmt.Errorf("duplicates: lock: %w", err)
	}
	defer rows.Close()
	out := make(map[int64]lockedBook, len(ids))
	for rows.Next() {
		var id int64
		var b lockedBook
		if err := rows.Scan(&id, &b.LibraryID, &b.Deleted, &b.KeeperID); err != nil {
			return nil, fmt.Errorf("duplicates: lock: scan: %w", err)
		}
		out[id] = b
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("duplicates: lock: %w", err)
	}
	return out, nil
}

func queryIDs(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]int64, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("duplicates: related rows: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("duplicates: related rows: scan: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Hide hides the books of each group under the group's keeper, all groups in
// one transaction with set-based statements (FR-024, NFR-003). Validation
// order: member missing, deleted or foreign -> ErrNotFound; keeper invalid ->
// ErrKeeperInvalid; member hidden under another keeper -> ErrStateConflict. A
// member already hidden under the same keeper is reported unchanged and not
// touched; a member that is itself a keeper has its copies re-pointed (A7).
func (s *BookStore) Hide(ctx context.Context, libraryID int64, groups []HideGroup, actor Actor) (HideResult, error) {
	_ = actor
	var seed, members []int64
	memberOf := make(map[int64]int64) // member -> keeper
	keepers := make(map[int64]struct{})
	for _, g := range groups {
		seed = append(seed, g.KeeperID)
		keepers[g.KeeperID] = struct{}{}
		for _, id := range g.BookIDs {
			if prev, dup := memberOf[id]; dup && prev != g.KeeperID {
				return HideResult{}, fmt.Errorf("%w: book %d is listed under two keepers", ErrStateConflict, id)
			}
			memberOf[id] = g.KeeperID
			members = append(members, id)
		}
	}
	seed = append(seed, members...)
	members = uniqueSorted(members)

	var res HideResult
	err := s.dupTx(ctx, seed,
		func(ctx context.Context, tx pgx.Tx, _ []int64) ([]int64, error) {
			return queryIDs(ctx, tx, `SELECT id FROM books WHERE duplicate_of = ANY($1)`, members)
		},
		func(ctx context.Context, tx pgx.Tx, rows map[int64]lockedBook) error {
			// 1. members: missing, deleted or foreign.
			for _, id := range members {
				if b, ok := rows[id]; !ok || b.Deleted || b.LibraryID != libraryID {
					return ErrNotFound
				}
			}
			// 2. keepers.
			for _, g := range groups {
				k, ok := rows[g.KeeperID]
				if !ok || k.Deleted || k.LibraryID != libraryID || k.KeeperID != 0 ||
					memberOf[g.KeeperID] != 0 {
					return ErrKeeperInvalid
				}
			}
			// 3. state conflicts, then the write sets.
			var hideIDs, hideKeepers []int64
			changed := make(map[int64]struct{})
			res = HideResult{Groups: len(groups)}
			for _, id := range members {
				want, cur := memberOf[id], rows[id].KeeperID
				switch {
				case cur == want:
					res.Unchanged++
				case cur != 0:
					return ErrStateConflict
				default:
					hideIDs = append(hideIDs, id)
					hideKeepers = append(hideKeepers, want)
					changed[want] = struct{}{}
				}
			}
			// Newly hidden members that are keepers themselves: re-point their
			// copies to the new keeper so no chain forms (A7). The new keepers are
			// already in changed, so their updated_at is bumped below.
			if len(hideIDs) > 0 {
				if _, err := tx.Exec(ctx,
					`UPDATE books SET duplicate_of = t.k
					   FROM unnest($1::bigint[], $2::bigint[]) AS t(old_k, k)
					  WHERE books.duplicate_of = t.old_k`, hideIDs, hideKeepers); err != nil {
					return fmt.Errorf("duplicates: hide: repoint: %w", err)
				}
				if _, err := tx.Exec(ctx,
					`UPDATE books SET duplicate_of = t.k, duplicate_hidden_at = now()
					   FROM unnest($1::bigint[], $2::bigint[]) AS t(id, k)
					  WHERE books.id = t.id`, hideIDs, hideKeepers); err != nil {
					return fmt.Errorf("duplicates: hide: %w", err)
				}
			}
			if len(changed) > 0 {
				ks := make([]int64, 0, len(changed))
				for k := range changed {
					ks = append(ks, k)
				}
				if _, err := tx.Exec(ctx,
					`UPDATE books SET updated_at = now() WHERE id = ANY($1)`, ks); err != nil {
					return fmt.Errorf("duplicates: hide: bump keepers: %w", err)
				}
			}
			res.Hidden = len(hideIDs)
			res.HiddenIDs = hideIDs
			return nil
		})
	if err != nil {
		return HideResult{}, err
	}
	return res, nil
}

// Unhide clears the hidden state of every given book that is hidden; books
// that are not hidden are reported unchanged (A18). Reading statuses are never
// touched. A missing, deleted or foreign id fails the whole request.
func (s *BookStore) Unhide(ctx context.Context, libraryID int64, ids []int64, actor Actor) (UnhideResult, error) {
	_ = actor
	ids = uniqueSorted(ids)
	var res UnhideResult
	err := s.dupTx(ctx, ids,
		func(ctx context.Context, tx pgx.Tx, _ []int64) ([]int64, error) {
			return queryIDs(ctx, tx, `SELECT duplicate_of FROM books WHERE id = ANY($1) AND duplicate_of IS NOT NULL`, ids)
		},
		func(ctx context.Context, tx pgx.Tx, rows map[int64]lockedBook) error {
			res = UnhideResult{}
			keeperSet := make(map[int64]struct{})
			for _, id := range ids {
				b, ok := rows[id]
				if !ok || b.Deleted || b.LibraryID != libraryID {
					return ErrNotFound
				}
				if b.KeeperID == 0 {
					res.UnchangedIDs = append(res.UnchangedIDs, id)
					continue
				}
				res.UnhiddenIDs = append(res.UnhiddenIDs, id)
				keeperSet[b.KeeperID] = struct{}{}
			}
			res.Unhidden, res.Unchanged = len(res.UnhiddenIDs), len(res.UnchangedIDs)
			if res.Unhidden == 0 {
				return nil
			}
			if _, err := tx.Exec(ctx,
				`UPDATE books SET duplicate_of = NULL, duplicate_hidden_at = NULL WHERE id = ANY($1)`,
				res.UnhiddenIDs); err != nil {
				return fmt.Errorf("duplicates: unhide: %w", err)
			}
			ks := make([]int64, 0, len(keeperSet))
			for k := range keeperSet {
				ks = append(ks, k)
			}
			slices.Sort(ks)
			res.KeeperIDs = ks
			if _, err := tx.Exec(ctx, `UPDATE books SET updated_at = now() WHERE id = ANY($1)`, ks); err != nil {
				return fmt.Errorf("duplicates: unhide: bump keepers: %w", err)
			}
			return nil
		})
	if err != nil {
		return UnhideResult{}, err
	}
	return res, nil
}

// SetKeeper makes the hidden copy bookID the visible keeper; the old keeper and
// its other copies are re-pointed under it in the same transaction (A17). A
// missing or deleted book is ErrNotFound; a book that is not a hidden copy is
// ErrStateConflict.
func (s *BookStore) SetKeeper(ctx context.Context, bookID int64, actor Actor) (KeeperResult, error) {
	_ = actor
	var res KeeperResult
	err := s.dupTx(ctx, []int64{bookID},
		func(ctx context.Context, tx pgx.Tx, _ []int64) ([]int64, error) {
			return queryIDs(ctx, tx,
				`SELECT id FROM books
				  WHERE id = (SELECT duplicate_of FROM books WHERE id = $1)
				     OR duplicate_of = (SELECT duplicate_of FROM books WHERE id = $1)`, bookID)
		},
		func(ctx context.Context, tx pgx.Tx, rows map[int64]lockedBook) error {
			a, ok := rows[bookID]
			if !ok || a.Deleted {
				return ErrNotFound
			}
			if a.KeeperID == 0 {
				return ErrStateConflict
			}
			old := a.KeeperID
			if _, err := tx.Exec(ctx,
				`UPDATE books SET duplicate_of = NULL, duplicate_hidden_at = NULL WHERE id = $1`, bookID); err != nil {
				return fmt.Errorf("duplicates: keeper: %w", err)
			}
			ids, err := queryIDs(ctx, tx,
				`UPDATE books SET duplicate_of = $1,
				        duplicate_hidden_at = CASE WHEN id = $2 THEN now() ELSE duplicate_hidden_at END
				  WHERE id = $2 OR duplicate_of = $2
				  RETURNING id`, bookID, old)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE books SET updated_at = now() WHERE id = $1`, bookID); err != nil {
				return fmt.Errorf("duplicates: keeper: bump: %w", err)
			}
			res = KeeperResult{OldKeeperID: old, HiddenIDs: uniqueSorted(ids)}
			return nil
		})
	if err != nil {
		return KeeperResult{}, err
	}
	return res, nil
}

// dismissTx locks the given books FOR SHARE in ascending id order, verifies
// they all exist in the library (and, when liveOnly, are not deleted), and runs
// fn. Any miss is ErrNotFound.
func (s *BookStore) dismissTx(ctx context.Context, libraryID int64, ids []int64, liveOnly bool,
	fn func(tx pgx.Tx) (int, error)) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("duplicates: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	found, err := queryIDs(ctx, tx,
		`SELECT id FROM books WHERE id = ANY($1) AND library_id = $2 AND (NOT $3 OR deleted = false)
		  ORDER BY id FOR SHARE`, ids, libraryID, liveOnly)
	if err != nil {
		return 0, err
	}
	if len(found) != len(ids) {
		return 0, ErrNotFound
	}
	n, err := fn(tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("duplicates: commit: %w", err)
	}
	return n, nil
}

// Dismiss stores every pair among ids (FR-027), ordered (min, max), and returns
// the number of NEW pairs written; repeating a dismissal writes none. A missing,
// deleted or foreign id is ErrNotFound.
func (s *BookStore) Dismiss(ctx context.Context, libraryID int64, ids []int64, userID int64) (int, error) {
	ids = uniqueSorted(ids)
	if len(ids) < 2 {
		return 0, nil
	}
	var by *int64
	if userID > 0 {
		by = &userID
	}
	return s.dismissTx(ctx, libraryID, ids, true, func(tx pgx.Tx) (int, error) {
		tag, err := tx.Exec(ctx,
			`INSERT INTO book_duplicate_dismissals (book_a, book_b, library_id, created_by)
			 SELECT x.id, y.id, $2, $3
			   FROM unnest($1::bigint[]) AS x(id) JOIN unnest($1::bigint[]) AS y(id) ON x.id < y.id
			 ON CONFLICT DO NOTHING`, ids, libraryID, by)
		if err != nil {
			return 0, fmt.Errorf("duplicates: dismiss: %w", err)
		}
		return int(tag.RowsAffected()), nil
	})
}

// Undismiss removes every pair among ids and returns the number removed.
func (s *BookStore) Undismiss(ctx context.Context, libraryID int64, ids []int64) (int, error) {
	ids = uniqueSorted(ids)
	if len(ids) < 2 {
		return 0, nil
	}
	return s.dismissTx(ctx, libraryID, ids, false, func(tx pgx.Tx) (int, error) {
		tag, err := tx.Exec(ctx,
			`DELETE FROM book_duplicate_dismissals
			  WHERE library_id = $1 AND book_a = ANY($2) AND book_b = ANY($2)`, libraryID, ids)
		if err != nil {
			return 0, fmt.Errorf("duplicates: undismiss: %w", err)
		}
		return int(tag.RowsAffected()), nil
	})
}

// BookLibraryID returns the library of a non-deleted book, hidden copies
// included. A missing or deleted book is ErrNotFound. The keeper endpoint uses
// it to decide permission by the hidden copy's library (FR-033).
func (s *BookStore) BookLibraryID(ctx context.Context, bookID int64) (int64, error) {
	var lib int64
	var gone bool
	err := s.pool.QueryRow(ctx, `SELECT library_id, deleted FROM books WHERE id = $1`, bookID).Scan(&lib, &gone)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("book library: %w", err)
	}
	if gone {
		return 0, ErrNotFound
	}
	return lib, nil
}

// Promotion records one keeper handover (FR-028): OldKeeper was lost,
// NewKeeper (the best non-deleted hidden copy by FR-015) took over and
// Repointed lists the other copies now hidden under NewKeeper.
type Promotion struct {
	OldKeeper int64
	NewKeeper int64
	Repointed []int64
}

// promoteCandidatesSQL reads the non-deleted copies of the lost keepers with
// the same row shape detection uses, so dedup.SuggestKeeper ranks them by the
// FR-015 rule. b.deleted = false (not the NOT-deleted literal) because this is
// a lifecycle read over hidden copies, which ActiveBookPred excludes.
const promoteCandidatesSQL = duplicateSelectSQL + `
 WHERE b.duplicate_of = ANY($1) AND b.deleted = false
 ORDER BY b.id`

// PromoteOnKeeperLoss hands each lost keeper's copies to the best surviving
// copy (FR-028, research R-6). It runs inside the caller's transaction, after
// the soft-delete UPDATE or before the hard DELETE, and never commits.
//
// For every lost id that still has non-deleted copies, the best copy by the
// FR-015 order becomes visible (duplicate_of and duplicate_hidden_at NULL) and
// every other copy, soft-deleted ones included, is re-pointed to it, so no
// chain forms. A lost keeper with no non-deleted copy is left alone: its
// copies stay under it, and a hard delete falls back to the FK's SET NULL.
// Rows are locked in ascending id order, as Hide and SetKeeper do.
func PromoteOnKeeperLoss(ctx context.Context, tx pgx.Tx, lost []int64) ([]Promotion, error) {
	lost = uniqueSorted(lost)
	if len(lost) == 0 {
		return nil, nil
	}
	children, err := queryIDs(ctx, tx, `SELECT id FROM books WHERE duplicate_of = ANY($1)`, lost)
	if err != nil {
		return nil, err
	}
	if len(children) == 0 {
		return nil, nil
	}
	if _, err := lockBooks(ctx, tx, uniqueSorted(append(append([]int64{}, lost...), children...))); err != nil {
		return nil, err
	}

	rows, err := tx.Query(ctx, promoteCandidatesSQL, lost)
	if err != nil {
		return nil, fmt.Errorf("promote: candidates: %w", err)
	}
	byKeeper := make(map[int64][]dedup.Member)
	for rows.Next() {
		var r dedup.Row
		if err := rows.Scan(&r.ID, &r.Title, &r.ISBN13, &r.ISBN10, &r.SeriesNumber, &r.Language,
			&r.Authors, &r.FileType, &r.DRM, &r.InArchive, &r.PrimarySize, &r.AddedAt,
			&r.Completeness, &r.KeeperID, &r.Deleted); err != nil {
			rows.Close()
			return nil, fmt.Errorf("promote: scan: %w", err)
		}
		// The candidates' own KeeperID would make SuggestKeeper prefer a
		// "keeper of others"; here every candidate is a plain copy.
		k := *r.KeeperID
		r.KeeperID = nil
		byKeeper[k] = append(byKeeper[k], dedup.Member{Row: r})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("promote: candidates: %w", err)
	}
	if len(byKeeper) == 0 {
		return nil, nil
	}

	olds := make([]int64, 0, len(byKeeper))
	for k := range byKeeper {
		olds = append(olds, k)
	}
	slices.Sort(olds)

	prio, err := keeperPriorities(ctx, tx, olds)
	if err != nil {
		return nil, err
	}
	var out []Promotion
	var newKeepers, repointOld, repointNew []int64
	for _, old := range olds {
		members := byKeeper[old]
		best := dedup.SuggestKeeper(members, prio[old])
		p := Promotion{OldKeeper: old, NewKeeper: best}
		for _, m := range members {
			if m.ID != best {
				p.Repointed = append(p.Repointed, m.ID)
			}
		}
		out = append(out, p)
		newKeepers = append(newKeepers, best)
		repointOld = append(repointOld, old)
		repointNew = append(repointNew, best)
	}
	// Promote first, then re-point: the new keeper leaves duplicate_of = old
	// before the sweep, so it is never pointed at itself.
	if _, err := tx.Exec(ctx,
		`UPDATE books SET duplicate_of = NULL, duplicate_hidden_at = NULL, updated_at = now()
		  WHERE id = ANY($1)`, newKeepers); err != nil {
		return nil, fmt.Errorf("promote: keeper: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE books SET duplicate_of = t.nk
		   FROM unnest($1::bigint[], $2::bigint[]) AS t(ok, nk)
		  WHERE books.duplicate_of = t.ok`, repointOld, repointNew); err != nil {
		return nil, fmt.Errorf("promote: repoint: %w", err)
	}
	return out, nil
}

// keeperPriorities maps each lost keeper to its library's format_priority.
func keeperPriorities(ctx context.Context, tx pgx.Tx, ids []int64) (map[int64][]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT k.id, l.format_priority FROM libraries l JOIN books k ON k.library_id = l.id
		  WHERE k.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("promote: priority: %w", err)
	}
	defer rows.Close()
	out := make(map[int64][]string, len(ids))
	for rows.Next() {
		var id int64
		var p []string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, fmt.Errorf("promote: priority: scan: %w", err)
		}
		out[id] = p
	}
	return out, rows.Err()
}
