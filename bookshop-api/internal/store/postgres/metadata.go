package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// PatchOptions carries the book-level fields an apply may set next to the
// per-group changes of a metadata.Patch.
type PatchOptions struct {
	// SetMatchScore writes MatchScore to book_metadata.match_score; when
	// false the column is left as it is. A nil MatchScore with SetMatchScore
	// clears the column.
	SetMatchScore bool
	MatchScore    *int16
}

// lockColumns maps every lock group to its book_metadata lock column. The
// column names are constants of this file and the only identifiers ever
// spliced into SQL text by the metadata writes.
var lockColumns = map[metadata.Group]string{
	metadata.GroupTitle:         "title_locked",
	metadata.GroupSubtitle:      "subtitle_locked",
	metadata.GroupAuthors:       "authors_locked",
	metadata.GroupDescription:   "description_locked",
	metadata.GroupPublisher:     "publisher_locked",
	metadata.GroupPublishedDate: "published_date_locked",
	metadata.GroupSeries:        "series_locked",
	metadata.GroupISBN:          "isbn_locked",
	metadata.GroupPageCount:     "page_count_locked",
	metadata.GroupLanguage:      "language_locked",
	metadata.GroupCategories:    "categories_locked",
	metadata.GroupTags:          "tags_locked",
	metadata.GroupCover:         "cover_locked",
}

// lockSelectList is the 13 lock columns in metadata.Groups() order.
var lockSelectList = func() string {
	cols := make([]string, 0, len(lockColumns))
	for _, g := range metadata.Groups() {
		cols = append(cols, "m."+lockColumns[g])
	}
	return strings.Join(cols, ", ")
}()

// lockDest returns scan destinations for lockSelectList, filling m's flags.
func lockDest(m *domain.BookMetadata) []any {
	byGroup := map[metadata.Group]*bool{
		metadata.GroupTitle:         &m.TitleLocked,
		metadata.GroupSubtitle:      &m.SubtitleLocked,
		metadata.GroupAuthors:       &m.AuthorsLocked,
		metadata.GroupDescription:   &m.DescriptionLocked,
		metadata.GroupPublisher:     &m.PublisherLocked,
		metadata.GroupPublishedDate: &m.PublishedDateLocked,
		metadata.GroupSeries:        &m.SeriesLocked,
		metadata.GroupISBN:          &m.ISBNLocked,
		metadata.GroupPageCount:     &m.PageCountLocked,
		metadata.GroupLanguage:      &m.LanguageLocked,
		metadata.GroupCategories:    &m.CategoriesLocked,
		metadata.GroupTags:          &m.TagsLocked,
		metadata.GroupCover:         &m.CoverLocked,
	}
	out := make([]any, 0, len(byGroup))
	for _, g := range metadata.Groups() {
		out = append(out, byGroup[g])
	}
	return out
}

// metadataColumns is the value, lock and provenance projection shared by the
// book read path (hydrate) and ReadMetadataState.
var metadataColumns = `m.title, m.subtitle, m.description, m.publisher, m.published_date,
		        m.series_name, m.series_number, m.series_total, m.isbn10, m.isbn13,
		        m.page_count, m.language, m.cover_updated_at, ` + lockSelectList + `,
		        m.field_sources, m.match_score`

// metadataDest returns scan destinations for metadataColumns.
func metadataDest(m *domain.BookMetadata) []any {
	dest := []any{&m.Title, &m.Subtitle, &m.Description, &m.Publisher, &m.PublishedDate,
		&m.SeriesName, &m.SeriesNumber, &m.SeriesTotal, &m.ISBN10, &m.ISBN13,
		&m.PageCount, &m.Language, &m.CoverUpdatedAt}
	dest = append(dest, lockDest(m)...)
	return append(dest, &m.FieldSources, &m.MatchScore)
}

// ReadMetadataState reads the metadata state of one book (values, locks and
// provenance of the 13 groups) inside tx, locking the book_metadata row
// FOR UPDATE so that a concurrent edit cannot slip between the read and the
// ApplyMetadataPatch that follows. ErrNotFound is returned when the book has no
// metadata row.
func (s *BookStore) ReadMetadataState(ctx context.Context, tx pgx.Tx, bookID int64) (metadata.State, error) {
	var m domain.BookMetadata
	err := tx.QueryRow(ctx,
		`SELECT `+metadataColumns+` FROM book_metadata m WHERE m.book_id = $1 FOR UPDATE`,
		bookID).Scan(metadataDest(&m)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return metadata.State{}, ErrNotFound
	}
	if err != nil {
		return metadata.State{}, fmt.Errorf("read metadata state: %w", err)
	}

	lists := []struct {
		dst   *[]string
		query string
	}{
		{&m.Authors, `SELECT a.name FROM book_authors ba JOIN authors a ON a.id = ba.author_id
		               WHERE ba.book_id = $1 ORDER BY ba.position, a.name`},
		{&m.Categories, `SELECT c.name FROM book_categories bc JOIN categories c ON c.id = bc.category_id
		                  WHERE bc.book_id = $1 ORDER BY c.name`},
		{&m.Tags, `SELECT g.name FROM book_tags bt JOIN tags g ON g.id = bt.tag_id
		            WHERE bt.book_id = $1 ORDER BY lower(g.name), g.name`},
	}
	for _, l := range lists {
		rows, err := tx.Query(ctx, l.query, bookID)
		if err != nil {
			return metadata.State{}, fmt.Errorf("read metadata state: %w", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return metadata.State{}, fmt.Errorf("read metadata state: %w", err)
		}
		*l.dst = names
	}
	return stateFromMetadata(&m), nil
}

// stateFromMetadata maps the stored columns to the engine's State. The
// canonical Value.Str forms are pinned by T005/A53: publishedDate YYYY-MM-DD,
// pageCount decimal, isbn the ISBN-13, series the A53 JSON, cover non-empty
// exactly when cover_updated_at is set.
func stateFromMetadata(m *domain.BookMetadata) metadata.State {
	opt := func(p *string) metadata.Value {
		if p == nil || strings.TrimSpace(*p) == "" {
			return metadata.NullValue()
		}
		return metadata.StrValue(*p)
	}
	cur := metadata.Values{
		metadata.GroupTitle:       metadata.StrValue(m.Title),
		metadata.GroupSubtitle:    opt(m.Subtitle),
		metadata.GroupAuthors:     metadata.ListValue(m.Authors...),
		metadata.GroupDescription: opt(m.Description),
		metadata.GroupPublisher:   opt(m.Publisher),
		metadata.GroupLanguage:    opt(m.Language),
		metadata.GroupCategories:  metadata.ListValue(m.Categories...),
		metadata.GroupTags:        metadata.ListValue(m.Tags...),
		metadata.GroupISBN:        isbnValue(m.ISBN10, m.ISBN13),
		metadata.GroupSeries:      seriesFromColumns(m.SeriesName, m.SeriesNumber, m.SeriesTotal).Value(),
	}
	cur[metadata.GroupPublishedDate] = metadata.NullValue()
	if m.PublishedDate != nil {
		cur[metadata.GroupPublishedDate] = metadata.StrValue(m.PublishedDate.Format(time.DateOnly))
	}
	cur[metadata.GroupPageCount] = metadata.NullValue()
	if m.PageCount != nil {
		cur[metadata.GroupPageCount] = metadata.StrValue(strconv.Itoa(int(*m.PageCount)))
	}
	cur[metadata.GroupCover] = metadata.NullValue()
	if m.CoverUpdatedAt != nil {
		cur[metadata.GroupCover] = metadata.StrValue(m.CoverUpdatedAt.UTC().Format(time.RFC3339Nano))
	}

	st := metadata.State{
		Current: cur,
		Locked:  map[metadata.Group]bool{},
		Sources: map[metadata.Group]metadata.Provenance{},
	}
	groups := metadata.Groups()
	for i, d := range lockDest(m) {
		st.Locked[groups[i]] = *d.(*bool)
	}
	for k, v := range m.FieldSources {
		g, ok := metadata.ParseGroup(k)
		if !ok {
			continue
		}
		if p, err := metadata.ParseProvenance(v); err == nil {
			st.Sources[g] = p
		}
	}
	return st
}

func seriesFromColumns(name *string, number *float64, total *int32) metadata.Series {
	s := metadata.Series{Number: number, Total: total}
	if name != nil {
		s.Name = strings.TrimSpace(*name)
	}
	return s
}

// isbnValue is the ISBN group as its ISBN-13; a row holding only an ISBN-10
// reads as the converted ISBN-13 (the raw value when it does not convert).
func isbnValue(isbn10, isbn13 *string) metadata.Value {
	if isbn13 != nil && strings.TrimSpace(*isbn13) != "" {
		return metadata.StrValue(*isbn13)
	}
	if isbn10 != nil && strings.TrimSpace(*isbn10) != "" {
		if d, err := metadata.NormalizeISBN(*isbn10); err == nil {
			return metadata.StrValue(d)
		}
		return metadata.StrValue(*isbn10)
	}
	return metadata.NullValue()
}

// isbn13To10 returns the ISBN-10 of a 978-prefixed ISBN-13, or nil.
func isbn13To10(d string) *string {
	if len(d) != 13 || !strings.HasPrefix(d, "978") {
		return nil
	}
	body := d[3:12]
	sum := 0
	for i := range 9 {
		c := body[i]
		if c < '0' || c > '9' {
			return nil
		}
		sum += (10 - i) * int(c-'0')
	}
	check := (11 - sum%11) % 11
	out := body + strconv.Itoa(check)
	if check == 10 {
		out = body + "X"
	}
	return &out
}

// ApplyMetadataPatch writes a metadata.Patch for one book inside tx: the
// column values (or author/category/tag links), the per-group lock flags and
// field_sources, all in the caller's transaction. A change with the zero
// Provenance (a clear) deletes the field_sources key. ErrNotFound is returned
// when the book has no metadata row. A non-empty patch, or a score write,
// bumps books.updated_at.
func (s *BookStore) ApplyMetadataPatch(ctx context.Context, tx pgx.Tx, bookID int64, p metadata.Patch, opts PatchOptions) error {
	var one int
	err := tx.QueryRow(ctx,
		`SELECT 1 FROM book_metadata WHERE book_id = $1 FOR UPDATE`, bookID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("apply metadata: %w", err)
	}
	if len(p) == 0 && !opts.SetMatchScore {
		return nil
	}

	var (
		sets    []string
		args    = []any{bookID}
		delKeys = []string{}
		srcSet  = map[string]string{}
	)
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	set := func(col string, v any) { sets = append(sets, col+" = "+arg(v)) }

	// Groups in wire order, so a failing group always fails the same way.
	for _, g := range metadata.Groups() {
		ch, ok := p[g]
		if !ok {
			continue
		}
		lockCol, known := lockColumns[g]
		if !known {
			return fmt.Errorf("apply metadata: unknown group %q", g)
		}
		if err := setGroupColumns(g, ch.Value, set, func(expr string) { sets = append(sets, expr) }); err != nil {
			return fmt.Errorf("apply metadata %s: %w", g, err)
		}
		set(lockCol, ch.Locked)
		if src := ch.Source.String(); src == "" || ch.Value.IsEmpty() {
			delKeys = append(delKeys, string(g))
		} else {
			srcSet[string(g)] = src
		}
	}
	if len(p) > 0 {
		raw, err := json.Marshal(srcSet)
		if err != nil {
			return fmt.Errorf("apply metadata sources: %w", err)
		}
		sets = append(sets, "field_sources = (field_sources - "+arg(delKeys)+"::text[]) || "+arg(string(raw))+"::jsonb")
	}
	if opts.SetMatchScore {
		set("match_score", opts.MatchScore)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE book_metadata SET `+strings.Join(sets, ", ")+` WHERE book_id = $1`, args...); err != nil {
		return fmt.Errorf("apply metadata: %w", err)
	}

	for _, g := range []metadata.Group{metadata.GroupAuthors, metadata.GroupCategories, metadata.GroupTags} {
		ch, ok := p[g]
		if !ok {
			continue
		}
		if err := s.replaceLinks(ctx, tx, bookID, g, ch.Value.List); err != nil {
			return fmt.Errorf("apply metadata %s: %w", g, err)
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE books SET updated_at = now() WHERE id = $1`, bookID); err != nil {
		return fmt.Errorf("apply metadata: %w", err)
	}
	return nil
}

// setGroupColumns adds the column assignments of one scalar group. The
// multi-valued groups have no column; their links are replaced afterwards.
// raw adds an assignment that binds no value.
func setGroupColumns(g metadata.Group, v metadata.Value, set func(string, any), raw func(string)) error {
	empty := v.IsEmpty()
	text := func() *string {
		if empty {
			return nil
		}
		s := v.Str
		return &s
	}
	switch g {
	case metadata.GroupTitle:
		if empty {
			return errors.New("title cannot be cleared")
		}
		set("title", v.Str)
	case metadata.GroupSubtitle:
		set("subtitle", text())
	case metadata.GroupDescription:
		set("description", text())
	case metadata.GroupPublisher:
		set("publisher", text())
	case metadata.GroupLanguage:
		set("language", text())
	case metadata.GroupPublishedDate:
		var d *time.Time
		if !empty {
			t, err := time.Parse(time.DateOnly, strings.TrimSpace(v.Str))
			if err != nil {
				return fmt.Errorf("published date %q: %w", v.Str, err)
			}
			d = &t
		}
		set("published_date", d)
	case metadata.GroupPageCount:
		var n *int32
		if !empty {
			i, err := strconv.ParseInt(strings.TrimSpace(v.Str), 10, 32)
			if err != nil {
				return fmt.Errorf("page count %q: %w", v.Str, err)
			}
			i32 := int32(i)
			n = &i32
		}
		set("page_count", n)
	case metadata.GroupISBN:
		var d13, d10 *string
		if !empty {
			d, err := metadata.NormalizeISBN(strings.TrimSpace(v.Str))
			if err != nil {
				return err
			}
			d13, d10 = &d, isbn13To10(d)
		}
		set("isbn13", d13)
		set("isbn10", d10)
	case metadata.GroupSeries:
		var sr metadata.Series
		if !empty {
			var err error
			if sr, err = metadata.ParseSeries(strings.TrimSpace(v.Str)); err != nil {
				return err
			}
		}
		var name *string
		if sr.Name != "" {
			name = &sr.Name
		}
		set("series_name", name)
		set("series_number", sr.Number)
		set("series_total", sr.Total)
	case metadata.GroupCover:
		// The image is written by the cover path (UpsertCover bumps the
		// timestamp); here the group only records presence, so an unchanged
		// cover keeps its timestamp and cache keys.
		if empty {
			raw("cover_updated_at = NULL")
		} else {
			raw("cover_updated_at = coalesce(cover_updated_at, now())")
		}
	case metadata.GroupAuthors, metadata.GroupCategories, metadata.GroupTags:
		// links, see replaceLinks
	default:
		return fmt.Errorf("unknown group %q", g)
	}
	return nil
}

// replaceLinks replaces the author, category or tag set of a book.
func (s *BookStore) replaceLinks(ctx context.Context, tx pgx.Tx, bookID int64, g metadata.Group, names []string) error {
	switch g {
	case metadata.GroupAuthors:
		if _, err := tx.Exec(ctx, `DELETE FROM book_authors WHERE book_id = $1`, bookID); err != nil {
			return err
		}
		return linkAuthors(ctx, tx, bookID, names)
	case metadata.GroupCategories:
		if _, err := tx.Exec(ctx, `DELETE FROM book_categories WHERE book_id = $1`, bookID); err != nil {
			return err
		}
		return linkCategories(ctx, tx, bookID, names)
	case metadata.GroupTags:
		return s.SetBookTags(ctx, tx, bookID, names)
	}
	return fmt.Errorf("group %q has no links", g)
}

// SetMetadataLocks sets the lock flag of each given group inside tx without
// touching any value or provenance (a lock-only edit). The book_metadata row
// is locked FOR UPDATE; ErrNotFound is returned when the book has none. A
// non-empty change bumps books.updated_at.
func (s *BookStore) SetMetadataLocks(ctx context.Context, tx pgx.Tx, bookID int64, locks map[metadata.Group]bool) error {
	var one int
	err := tx.QueryRow(ctx,
		`SELECT 1 FROM book_metadata WHERE book_id = $1 FOR UPDATE`, bookID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("set metadata locks: %w", err)
	}
	if len(locks) == 0 {
		return nil
	}
	var sets []string
	args := []any{bookID}
	// Wire order, so the statement text is stable.
	for _, g := range metadata.Groups() {
		v, ok := locks[g]
		if !ok {
			continue
		}
		col, known := lockColumns[g]
		if !known {
			return fmt.Errorf("set metadata locks: unknown group %q", g)
		}
		args = append(args, v)
		sets = append(sets, col+" = $"+strconv.Itoa(len(args)))
	}
	if _, err := tx.Exec(ctx,
		`UPDATE book_metadata SET `+strings.Join(sets, ", ")+` WHERE book_id = $1`, args...); err != nil {
		return fmt.Errorf("set metadata locks: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE books SET updated_at = now() WHERE id = $1`, bookID); err != nil {
		return fmt.Errorf("set metadata locks: %w", err)
	}
	return nil
}

// UpsertCoverTx records a replaced cover inside tx: the book_covers row (hash
// and dimensions) and book_metadata.cover_updated_at, which the wire exposes.
// It returns the new cover_updated_at. ErrNotFound is returned when the book
// has no metadata row. The cover group's lock and provenance are written by
// ApplyMetadataPatch, not here.
func (s *BookStore) UpsertCoverTx(ctx context.Context, tx pgx.Tx, bookID int64, hash string, width, height int32) (time.Time, error) {
	var at time.Time
	err := tx.QueryRow(ctx,
		`UPDATE book_metadata SET cover_updated_at = clock_timestamp()
		  WHERE book_id = $1 RETURNING cover_updated_at`, bookID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("record cover: %w", err)
	}
	if err := upsertCoverRow(ctx, tx, bookID, hash, width, height, &at); err != nil {
		return time.Time{}, fmt.Errorf("record cover: %w", err)
	}
	return at, nil
}
