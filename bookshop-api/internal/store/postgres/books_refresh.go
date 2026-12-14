package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// RefreshFile stores the current size, mtime, hash and DRM flag of a file whose
// bytes changed on disk. drmChanged reports whether the DRM flag flipped;
// size and mtime changes alone are not reported. ErrNotFound is returned when
// fileID does not exist.
func (s *BookStore) RefreshFile(ctx context.Context, fileID, size int64, modifiedAt time.Time, drm bool, hash string) (drmChanged bool, err error) {
	// The subquery reads the pre-update flag; UPDATE ... RETURNING would
	// only show the new one.
	err = s.pool.QueryRow(ctx,
		`UPDATE book_files bf
		    SET size_bytes = $2, modified_at = $3, drm_protected = $4, file_hash = $5
		   FROM (SELECT id, drm_protected FROM book_files WHERE id = $1 FOR UPDATE) old
		  WHERE bf.id = old.id
		RETURNING old.drm_protected IS DISTINCT FROM bf.drm_protected`,
		fileID, size, modifiedAt, drm, hash).Scan(&drmChanged)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("refresh file: %w", err)
	}
	return drmChanged, nil
}

// RefreshBookMetadata re-applies freshly extracted metadata and author/
// category links to a book, in one transaction, following the re-extract rule
// of the metadata engine (DEC-043/046 as amended by DEC-064 and A3): a group
// follows the file only when it is unlocked and empty or EMBEDDED (a missing
// field_sources key counts as EMBEDDED). A PROVIDER or MANUAL value is never
// overwritten or cleared. A followed group the file drops is cleared and its
// field_sources key deleted; series covers name, number and total, isbn both
// ISBNs. Empty author or category sets keep the existing links (A13). Tags
// and the cover are not touched here (see RefreshCover).
//
// changed is true when a stored value, or a link set, ends up different from
// before; only then is books.updated_at bumped. A book whose groups are all
// protected is left exactly as it was.
func (s *BookStore) RefreshBookMetadata(ctx context.Context, bookID int64, m domain.BookMetadata, authors, categories []string) (changed bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	// ReadMetadataState locks the row FOR UPDATE, so a concurrent edit cannot
	// slip between the lock/provenance read and the writes below.
	st, err := s.ReadMetadataState(ctx, tx, bookID)
	if err != nil {
		return false, err
	}
	fm := m
	fm.Authors, fm.Categories = authors, categories
	file := stateFromMetadata(&fm).Current

	follow := map[metadata.Group]bool{}
	for _, g := range metadata.Groups() {
		follow[g] = reExtractFollows(st, g)
	}
	// An empty extracted author/category set keeps the links (A13).
	follow[metadata.GroupAuthors] = follow[metadata.GroupAuthors] && len(authors) > 0
	follow[metadata.GroupCategories] = follow[metadata.GroupCategories] && len(categories) > 0

	// field_sources of followed groups: a cleared group loses its key; a
	// filled group is EMBEDDED, written only over a stale non-EMBEDDED key
	// (no key already means EMBEDDED).
	delKeys, setKeys := []string{}, map[string]string{}
	for _, g := range metadata.Groups() {
		if !follow[g] || g == metadata.GroupTags || g == metadata.GroupCover {
			continue
		}
		if file[g].IsEmpty() {
			delKeys = append(delKeys, string(g))
		} else if p, ok := st.Sources[g]; ok && p != metadata.Embedded {
			setKeys[string(g)] = metadata.Embedded.String()
		}
	}
	rawSet, err := json.Marshal(setKeys)
	if err != nil {
		return false, fmt.Errorf("refresh metadata sources: %w", err)
	}

	// search_vector is a generated column and follows the update by itself.
	err = tx.QueryRow(ctx,
		`UPDATE book_metadata bm SET
		    title          = CASE WHEN $14 THEN $2  ELSE old.title          END,
		    subtitle       = CASE WHEN $15 THEN $3  ELSE old.subtitle       END,
		    description    = CASE WHEN $16 THEN $4  ELSE old.description    END,
		    publisher      = CASE WHEN $17 THEN $5  ELSE old.publisher      END,
		    published_date = CASE WHEN $18 THEN $6  ELSE old.published_date END,
		    series_name    = CASE WHEN $19 THEN $7  ELSE old.series_name    END,
		    series_number  = CASE WHEN $19 THEN $8  ELSE old.series_number  END,
		    series_total   = CASE WHEN $19 THEN $9  ELSE old.series_total   END,
		    isbn10         = CASE WHEN $20 THEN $10 ELSE old.isbn10         END,
		    isbn13         = CASE WHEN $20 THEN $11 ELSE old.isbn13         END,
		    page_count     = CASE WHEN $21 THEN $12 ELSE old.page_count     END,
		    language       = CASE WHEN $22 THEN $13 ELSE old.language       END,
		    field_sources  = (old.field_sources - $23::text[]) || $24::jsonb
		   FROM (SELECT * FROM book_metadata WHERE book_id = $1) old
		  WHERE bm.book_id = old.book_id
		RETURNING
		    (bm.title, bm.subtitle, bm.description, bm.publisher, bm.published_date,
		     bm.series_name, bm.series_number, bm.series_total, bm.isbn10, bm.isbn13,
		     bm.page_count, bm.language)
		    IS DISTINCT FROM
		    (old.title, old.subtitle, old.description, old.publisher, old.published_date,
		     old.series_name, old.series_number, old.series_total, old.isbn10, old.isbn13,
		     old.page_count, old.language)`,
		bookID, m.Title, m.Subtitle, m.Description, m.Publisher, m.PublishedDate,
		m.SeriesName, m.SeriesNumber, m.SeriesTotal, m.ISBN10, m.ISBN13,
		m.PageCount, m.Language,
		follow[metadata.GroupTitle], follow[metadata.GroupSubtitle], follow[metadata.GroupDescription],
		follow[metadata.GroupPublisher], follow[metadata.GroupPublishedDate], follow[metadata.GroupSeries],
		follow[metadata.GroupISBN], follow[metadata.GroupPageCount], follow[metadata.GroupLanguage],
		delKeys, string(rawSet)).Scan(&changed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("refresh metadata: %w", err)
	}

	if follow[metadata.GroupAuthors] {
		cur, err := linkedNames(ctx, tx, bookID,
			`SELECT a.name FROM book_authors ba JOIN authors a ON a.id = ba.author_id
			  WHERE ba.book_id = $1 ORDER BY ba.position`)
		if err != nil {
			return false, err
		}
		if !slices.Equal(foldNames(cur, false), foldNames(authors, false)) {
			if _, err := tx.Exec(ctx, `DELETE FROM book_authors WHERE book_id = $1`, bookID); err != nil {
				return false, fmt.Errorf("clear authors: %w", err)
			}
			if err := linkAuthors(ctx, tx, bookID, authors); err != nil {
				return false, err
			}
			changed = true
		}
	}
	if follow[metadata.GroupCategories] {
		cur, err := linkedNames(ctx, tx, bookID,
			`SELECT c.name FROM book_categories bc JOIN categories c ON c.id = bc.category_id
			  WHERE bc.book_id = $1`)
		if err != nil {
			return false, err
		}
		if !slices.Equal(foldNames(cur, true), foldNames(categories, true)) {
			if _, err := tx.Exec(ctx, `DELETE FROM book_categories WHERE book_id = $1`, bookID); err != nil {
				return false, fmt.Errorf("clear categories: %w", err)
			}
			if err := linkCategories(ctx, tx, bookID, categories); err != nil {
				return false, err
			}
			changed = true
		}
	}

	if changed {
		if _, err := tx.Exec(ctx, `UPDATE books SET updated_at = now() WHERE id = $1`, bookID); err != nil {
			return false, err
		}
	}
	return changed, tx.Commit(ctx)
}

// reExtractFollows reports whether a re-extract may write group g of st: the
// REEXTRACT column of the engine's merge table (locks win; PROVIDER and MANUAL
// are never overwritten or cleared; EMBEDDED, GENERATED (A27), a missing key
// and an empty group follow).
func reExtractFollows(st metadata.State, g metadata.Group) bool {
	if st.Locked[g] {
		return false
	}
	if st.Current[g].IsEmpty() {
		return true
	}
	// An explicit clear differs from any non-empty value, so Merge decides
	// from the lock/provenance table alone, never from its equality shortcut.
	p, _ := metadata.Merge(st, metadata.Values{g: metadata.NullValue()}, metadata.ModeReExtract, metadata.Embedded)
	_, ok := p[g]
	return ok
}

// CoverImage describes a cover image already written to the cover store.
type CoverImage struct {
	Hash          string
	Width, Height int32
}

// RefreshCover replaces a book's cover with one freshly extracted from its
// file, following the re-extract rule of RefreshBookMetadata: a locked cover,
// or one whose provenance is PROVIDER or MANUAL, is kept and put is never
// called; a GENERATED (A27), EMBEDDED, unsourced or missing cover is replaced.
// put writes the image to the cover store and returns it, or false when it
// could not; it runs while the book_metadata row is locked, so a concurrent
// cover edit cannot interleave. changed is true when the stored hash changed;
// a replaced cover's provenance becomes EMBEDDED. ErrNotFound is returned when
// the book has no metadata row.
func (s *BookStore) RefreshCover(ctx context.Context, bookID int64, put func() (CoverImage, bool)) (changed bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var (
		locked    bool
		source    *string
		updatedAt *time.Time
		oldHash   *string
	)
	err = tx.QueryRow(ctx,
		`SELECT m.cover_locked, m.field_sources->>'cover', m.cover_updated_at, c.cover_hash
		   FROM book_metadata m LEFT JOIN book_covers c ON c.book_id = m.book_id
		  WHERE m.book_id = $1
		    FOR UPDATE OF m`, bookID).Scan(&locked, &source, &updatedAt, &oldHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("refresh cover: %w", err)
	}

	st := metadata.State{
		Current: metadata.Values{metadata.GroupCover: metadata.NullValue()},
		Locked:  map[metadata.Group]bool{metadata.GroupCover: locked},
		Sources: map[metadata.Group]metadata.Provenance{},
	}
	if updatedAt != nil {
		st.Current[metadata.GroupCover] = metadata.StrValue(updatedAt.UTC().Format(time.RFC3339Nano))
	}
	if source != nil {
		if p, err := metadata.ParseProvenance(*source); err == nil {
			st.Sources[metadata.GroupCover] = p
		}
	}
	if !reExtractFollows(st, metadata.GroupCover) {
		return false, nil
	}

	img, ok := put()
	if !ok || (oldHash != nil && *oldHash == img.Hash) {
		return false, nil
	}
	if err := upsertCoverRow(ctx, tx, bookID, img.Hash, img.Width, img.Height, nil); err != nil {
		return false, fmt.Errorf("refresh cover: %w", err)
	}
	// A replaced placeholder (GENERATED) or stale key becomes EMBEDDED; no key
	// already means EMBEDDED.
	if _, err := tx.Exec(ctx,
		`UPDATE book_metadata
		    SET cover_updated_at = now(),
		        field_sources = CASE WHEN field_sources ? 'cover'
		                             THEN field_sources || '{"cover":"EMBEDDED"}'::jsonb
		                             ELSE field_sources END
		  WHERE book_id = $1`, bookID); err != nil {
		return false, fmt.Errorf("refresh cover: %w", err)
	}
	return true, tx.Commit(ctx)
}

func linkedNames(ctx context.Context, tx pgx.Tx, bookID int64, query string) ([]string, error) {
	rows, err := tx.Query(ctx, query, bookID)
	if err != nil {
		return nil, fmt.Errorf("read linked names: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// foldNames lower-cases names (the link helpers match case-insensitively)
// and drops repeats, keeping first-seen order; asSet also sorts, for links
// that have no order.
func foldNames(names []string, asSet bool) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.ToLower(n)
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if asSet {
		slices.Sort(out)
	}
	return out
}
