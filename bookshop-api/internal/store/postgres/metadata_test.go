package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bookshop-app/bookshop/internal/metadata"
)

// Red tests for the metadata patch store seams (spec 004-metadata, FR-004,
// FR-006; SC-002). They run against real PostgreSQL.
//
// Signatures coded against (stubs in metadata.go, tags.go, external_ids.go):
//
//	(*BookStore).ReadMetadataState(ctx, tx pgx.Tx, bookID int64) (metadata.State, error)
//	(*BookStore).ApplyMetadataPatch(ctx, tx pgx.Tx, bookID int64, p metadata.Patch, opts PatchOptions) error
//
// Real storage names (checked against 00001_baseline.sql and 00011_metadata.sql):
// the multi-valued groups live in book_authors, book_categories and book_tags
// (join tables), the cover group is recorded by book_metadata.cover_updated_at
// (+ book_covers), all as metadata.Registry() says. Not pinned here: the
// canonical Value.Str encoding of the series group (three columns), so series
// is exercised through clears and lock/provenance changes only.

func (f *refreshFixture) tx(t *testing.T, fn func(tx Tx) error) error {
	t.Helper()
	return NewDB(f.pool).WithTx(context.Background(), fn)
}

func (f *refreshFixture) read(t *testing.T) metadata.State {
	t.Helper()
	var st metadata.State
	err := f.tx(t, func(tx Tx) error {
		var err error
		st, err = f.s.ReadMetadataState(context.Background(), tx, f.bookID)
		return err
	})
	if err != nil {
		t.Fatalf("ReadMetadataState: %v", err)
	}
	return st
}

func (f *refreshFixture) apply(t *testing.T, p metadata.Patch, opts PatchOptions) error {
	t.Helper()
	return f.tx(t, func(tx Tx) error {
		return f.s.ApplyMetadataPatch(context.Background(), tx, f.bookID, p, opts)
	})
}

// sources returns book_metadata.field_sources.
func (f *refreshFixture) sources(t *testing.T) map[string]string {
	t.Helper()
	var raw []byte
	if err := f.pool.QueryRow(context.Background(),
		`SELECT field_sources FROM book_metadata WHERE book_id = $1`, f.bookID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("field_sources %s: %v", raw, err)
	}
	return out
}

func (f *refreshFixture) setSources(t *testing.T, m map[string]string) {
	t.Helper()
	raw, _ := json.Marshal(m)
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE book_metadata SET field_sources = $2::jsonb WHERE book_id = $1`, f.bookID, string(raw)); err != nil {
		t.Fatal(err)
	}
}

func (f *refreshFixture) boolCol(t *testing.T, col string) bool {
	t.Helper()
	var v bool
	// col comes from this package's tests, never from input.
	if err := f.pool.QueryRow(context.Background(),
		`SELECT `+col+` FROM book_metadata WHERE book_id = $1`, f.bookID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func (f *refreshFixture) tags(t *testing.T) []string {
	return f.names(t, `SELECT g.name FROM book_tags bt JOIN tags g ON g.id = bt.tag_id
	                    WHERE bt.book_id = $1 ORDER BY lower(g.name)`)
}

func (f *refreshFixture) rawTags(t *testing.T, names ...string) {
	t.Helper()
	ctx := context.Background()
	for _, n := range names {
		var id int64
		if err := f.pool.QueryRow(ctx,
			`INSERT INTO tags (name) VALUES ($1)
			 ON CONFLICT (lower(name)) DO UPDATE SET name = tags.name RETURNING id`, n).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx,
			`INSERT INTO book_tags (book_id, tag_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, f.bookID, id); err != nil {
			t.Fatal(err)
		}
	}
}

// wantSource compares one stored source; a missing key means EMBEDDED-or-empty.
func wantSource(t *testing.T, got map[string]string, group metadata.Group, want string) {
	t.Helper()
	have, ok := got[string(group)]
	switch {
	case want == "":
		if ok {
			t.Errorf("field_sources[%s] = %q, want the key absent", group, have)
		}
	case want == "EMBEDDED":
		if ok && have != "EMBEDDED" {
			t.Errorf("field_sources[%s] = %q, want EMBEDDED (or absent)", group, have)
		}
	default:
		if have != want {
			t.Errorf("field_sources[%s] = %q, want %q", group, have, want)
		}
	}
}

// assertSourcesParse checks that every stored field_sources value of every row
// parses as a provenance and every key is a lock group (architecture 3 notes).
// It returns the number of entries seen so callers can rule out a vacuous pass.
func assertSourcesParse(t *testing.T, f *refreshFixture) int {
	t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT e.key, e.value FROM book_metadata bm, jsonb_each_text(bm.field_sources) e`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		n++
		if _, ok := metadata.ParseGroup(k); !ok {
			t.Errorf("field_sources key %q is not a lock group", k)
		}
		if _, err := metadata.ParseProvenance(v); err != nil {
			t.Errorf("field_sources[%s] = %q does not parse: %v", k, v, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return n
}

//go:fix inline
func score(n int16) *int16 { return new(n) }

// FR-004: one apply writes the columns, the link sets, the locks, the
// provenance and the score together.
func TestMetadataApplyPatchWritesColumnsSourcesAndLocks(t *testing.T) {
	f := newRefreshFixture(t)
	f.setSources(t, map[string]string{"description": "PROVIDER:googlebooks"})

	var beforeUpdated time.Time
	if err := f.pool.QueryRow(context.Background(),
		`SELECT updated_at FROM books WHERE id = $1`, f.bookID).Scan(&beforeUpdated); err != nil {
		t.Fatal(err)
	}

	patch := metadata.Patch{
		metadata.GroupTitle:         {Value: metadata.StrValue("Provider Title"), Source: metadata.Provider("openlibrary")},
		metadata.GroupPublisher:     {Value: metadata.StrValue("Manual Press"), Source: metadata.Manual, Locked: true},
		metadata.GroupPublishedDate: {Value: metadata.StrValue("2020-05-06"), Source: metadata.Provider("googlebooks")},
		metadata.GroupPageCount:     {Value: metadata.StrValue("321"), Source: metadata.Provider("openlibrary")},
		metadata.GroupLanguage:      {Value: metadata.StrValue("de"), Source: metadata.Manual, Locked: true},
		metadata.GroupISBN:          {Value: metadata.StrValue("9780306406164"), Source: metadata.Provider("openlibrary")},
		metadata.GroupDescription:   {Value: metadata.NullValue()}, // a clear: zero provenance
		metadata.GroupAuthors:       {Value: metadata.ListValue("New A", "New B"), Source: metadata.Manual, Locked: true},
		metadata.GroupCategories:    {Value: metadata.ListValue("Cat X"), Source: metadata.Provider("googlebooks")},
		metadata.GroupTags:          {Value: metadata.ListValue("To Read", "Favourite"), Source: metadata.Manual, Locked: true},
		metadata.GroupCover:         {Value: metadata.StrValue("cover"), Source: metadata.Provider("openlibrary")},
	}
	if err := f.apply(t, patch, PatchOptions{SetMatchScore: true, MatchScore: new(int16(87))}); err != nil {
		t.Fatalf("ApplyMetadataPatch: %v", err)
	}

	got := f.meta(t)
	if got.Title != "Provider Title" || str(got.Publisher) != "Manual Press" || str(got.Language) != "de" {
		t.Errorf("text columns not written: title %q publisher %q language %q", got.Title, str(got.Publisher), str(got.Language))
	}
	if got.PageCount == nil || *got.PageCount != 321 {
		t.Errorf("page_count = %v, want 321", got.PageCount)
	}
	if got.PublishedDate == nil || got.PublishedDate.Format("2006-01-02") != "2020-05-06" {
		t.Errorf("published_date = %v, want 2020-05-06", got.PublishedDate)
	}
	if str(got.ISBN13) != "9780306406164" {
		t.Errorf("isbn13 = %q, want 9780306406164", str(got.ISBN13))
	}
	if got.Description != nil {
		t.Errorf("description = %q, want cleared", str(got.Description))
	}
	if got.Subtitle == nil || *got.Subtitle != "Old Subtitle" || got.SeriesName == nil || *got.SeriesName != "Old Series" {
		t.Errorf("groups absent from the patch changed: subtitle %q series %q", str(got.Subtitle), str(got.SeriesName))
	}
	if a := f.authors(t); !slices.Equal(a, []string{"New A", "New B"}) {
		t.Errorf("authors = %v, want [New A New B] in order", a)
	}
	if c := f.categories(t); !slices.Equal(c, []string{"Cat X"}) {
		t.Errorf("categories = %v, want [Cat X]", c)
	}
	if tg := f.tags(t); !slices.Equal(tg, []string{"Favourite", "To Read"}) {
		t.Errorf("tags = %v, want [Favourite To Read]", tg)
	}

	for col, want := range map[string]bool{
		"publisher_locked": true, "language_locked": true, "authors_locked": true, "tags_locked": true,
		"title_locked": false, "categories_locked": false, "cover_locked": false, "isbn_locked": false,
		"description_locked": false, "page_count_locked": false, "published_date_locked": false,
	} {
		if have := f.boolCol(t, col); have != want {
			t.Errorf("%s = %v, want %v", col, have, want)
		}
	}

	src := f.sources(t)
	wantSource(t, src, metadata.GroupTitle, "PROVIDER:openlibrary")
	wantSource(t, src, metadata.GroupPublisher, "MANUAL")
	wantSource(t, src, metadata.GroupPublishedDate, "PROVIDER:googlebooks")
	wantSource(t, src, metadata.GroupPageCount, "PROVIDER:openlibrary")
	wantSource(t, src, metadata.GroupLanguage, "MANUAL")
	wantSource(t, src, metadata.GroupISBN, "PROVIDER:openlibrary")
	wantSource(t, src, metadata.GroupAuthors, "MANUAL")
	wantSource(t, src, metadata.GroupCategories, "PROVIDER:googlebooks")
	wantSource(t, src, metadata.GroupTags, "MANUAL")
	wantSource(t, src, metadata.GroupCover, "PROVIDER:openlibrary")
	wantSource(t, src, metadata.GroupDescription, "") // a clear deletes the key
	if _, ok := src["subtitle"]; ok {
		t.Errorf("field_sources gained a key for a group absent from the patch: %v", src)
	}

	var ms *int16
	var afterUpdated time.Time
	if err := f.pool.QueryRow(context.Background(),
		`SELECT bm.match_score, b.updated_at FROM book_metadata bm JOIN books b ON b.id = bm.book_id
		  WHERE bm.book_id = $1`, f.bookID).Scan(&ms, &afterUpdated); err != nil {
		t.Fatal(err)
	}
	if ms == nil || *ms != 87 {
		t.Errorf("match_score = %v, want 87", ms)
	}
	if !afterUpdated.After(beforeUpdated) {
		t.Errorf("books.updated_at not bumped: %v -> %v", beforeUpdated, afterUpdated)
	}
	if n := assertSourcesParse(t, f); n < 10 {
		t.Errorf("only %d field_sources entries stored, want at least 10", n)
	}
}

// The score is written only when asked, and can be cleared.
func TestMetadataApplyPatchMatchScore(t *testing.T) {
	f := newRefreshFixture(t)
	title := metadata.Patch{metadata.GroupTitle: {Value: metadata.StrValue("T"), Source: metadata.Provider("openlibrary")}}
	score := func() *int16 {
		var ms *int16
		if err := f.pool.QueryRow(context.Background(),
			`SELECT match_score FROM book_metadata WHERE book_id = $1`, f.bookID).Scan(&ms); err != nil {
			t.Fatal(err)
		}
		return ms
	}
	if err := f.apply(t, title, PatchOptions{SetMatchScore: true, MatchScore: new(int16)}); err != nil {
		t.Fatal(err)
	}
	if s := score(); s == nil || *s != 0 {
		t.Fatalf("match_score = %v, want 0", s)
	}
	if err := f.apply(t, title, PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if s := score(); s == nil || *s != 0 {
		t.Errorf("match_score = %v after an apply that did not set it, want it kept (0)", s)
	}
	if err := f.apply(t, title, PatchOptions{SetMatchScore: true}); err != nil {
		t.Fatal(err)
	}
	if s := score(); s != nil {
		t.Errorf("match_score = %d, want NULL after SetMatchScore with nil", *s)
	}
}

// A lock-only change keeps value and provenance; unlocking never changes
// provenance (architecture 4.1).
func TestMetadataApplyPatchLockToggle(t *testing.T) {
	f := newRefreshFixture(t)
	f.lock(t, "publisher_locked")
	f.setSources(t, map[string]string{"publisher": "MANUAL"})

	p := metadata.Patch{metadata.GroupPublisher: {Value: metadata.StrValue("Old Press"), Source: metadata.Manual, Locked: false}}
	if err := f.apply(t, p, PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.boolCol(t, "publisher_locked") {
		t.Error("publisher_locked still true after an unlocking patch")
	}
	if got := str(f.meta(t).Publisher); got != "Old Press" {
		t.Errorf("publisher = %q, want kept", got)
	}
	wantSource(t, f.sources(t), metadata.GroupPublisher, "MANUAL")

	p[metadata.GroupPublisher] = metadata.Change{Value: metadata.StrValue("Old Press"), Source: metadata.Manual, Locked: true}
	if err := f.apply(t, p, PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if !f.boolCol(t, "publisher_locked") {
		t.Error("publisher_locked not set by a locking patch")
	}
}

// A clearing patch carries the zero Provenance: the columns are NULLed and the
// field_sources key is deleted, for a multi-column group (series) and a link
// group (categories).
func TestMetadataApplyPatchClearDeletesSourceKey(t *testing.T) {
	f := newRefreshFixture(t)
	f.setSources(t, map[string]string{
		"series": "PROVIDER:openlibrary", "categories": "PROVIDER:googlebooks", "title": "MANUAL",
	})
	p := metadata.Patch{
		metadata.GroupSeries:     {Value: metadata.NullValue()},
		metadata.GroupCategories: {Value: metadata.ListValue()},
	}
	if err := f.apply(t, p, PatchOptions{}); err != nil {
		t.Fatalf("ApplyMetadataPatch: %v", err)
	}
	got := f.meta(t)
	if got.SeriesName != nil || got.SeriesNumber != nil || got.SeriesTotal != nil {
		t.Errorf("series not cleared: %v #%v of %v", str(got.SeriesName), got.SeriesNumber, got.SeriesTotal)
	}
	if c := f.categories(t); len(c) != 0 {
		t.Errorf("categories = %v, want none", c)
	}
	src := f.sources(t)
	wantSource(t, src, metadata.GroupSeries, "")
	wantSource(t, src, metadata.GroupCategories, "")
	wantSource(t, src, metadata.GroupTitle, "MANUAL") // untouched
}

// FR-004: the apply is atomic. A failing group rolls back the columns, locks
// and sources written before it.
func TestMetadataApplyPatchIsAtomic(t *testing.T) {
	f := newRefreshFixture(t)
	p := metadata.Patch{
		metadata.GroupTitle:   {Value: metadata.StrValue("Should Not Persist"), Source: metadata.Manual, Locked: true},
		metadata.GroupAuthors: {Value: metadata.ListValue("Fine", "bad\x00name"), Source: metadata.Manual, Locked: true},
	}
	if err := f.apply(t, p, PatchOptions{SetMatchScore: true, MatchScore: new(int16(50))}); err == nil {
		t.Fatal("expected an error for an unstorable author name")
	}
	if f.meta(t).Title != "Old Title" {
		t.Error("title survived a failed apply")
	}
	if f.boolCol(t, "title_locked") || f.boolCol(t, "authors_locked") {
		t.Error("lock survived a failed apply")
	}
	if src := f.sources(t); len(src) != 0 {
		t.Errorf("field_sources = %v after a failed apply, want empty", src)
	}
	if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
		t.Errorf("authors = %v, want unchanged", a)
	}
}

func TestMetadataApplyPatchUnknownBook(t *testing.T) {
	f := newRefreshFixture(t)
	err := f.tx(t, func(tx Tx) error {
		return f.s.ApplyMetadataPatch(context.Background(), tx, f.bookID+999,
			metadata.Patch{metadata.GroupTitle: {Value: metadata.StrValue("x"), Source: metadata.Manual}}, PatchOptions{})
	})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// ReadMetadataState maps the stored row to values, locks and provenance.
func TestMetadataReadStateMapsRow(t *testing.T) {
	f := newRefreshFixture(t)
	f.lock(t, "subtitle_locked")
	f.lock(t, "tags_locked")
	f.setSources(t, map[string]string{"title": "PROVIDER:googlebooks", "publisher": "MANUAL"})
	f.rawTags(t, "Raw Tag")

	st := f.read(t)
	str1 := func(g metadata.Group) string { return st.Current[g].Str }
	if str1(metadata.GroupTitle) != "Old Title" || str1(metadata.GroupSubtitle) != "Old Subtitle" ||
		str1(metadata.GroupDescription) != "Old description" || str1(metadata.GroupPublisher) != "Old Press" ||
		str1(metadata.GroupLanguage) != "en" {
		t.Errorf("text values wrong: %+v", st.Current)
	}
	if str1(metadata.GroupPublishedDate) != "2001-02-03" || str1(metadata.GroupPageCount) != "100" {
		t.Errorf("publishedDate %q pageCount %q, want 2001-02-03 / 100",
			str1(metadata.GroupPublishedDate), str1(metadata.GroupPageCount))
	}
	if str1(metadata.GroupISBN) != "9780306406157" {
		t.Errorf("isbn = %q, want the ISBN-13", str1(metadata.GroupISBN))
	}
	if st.Current[metadata.GroupSeries].IsEmpty() {
		t.Error("series reads as empty although series_name is set")
	}
	if !slices.Equal(st.Current[metadata.GroupAuthors].List, []string{"Old Author One", "Old Author Two"}) {
		t.Errorf("authors = %v, want [Old Author One Old Author Two] in order", st.Current[metadata.GroupAuthors].List)
	}
	if !slices.Equal(st.Current[metadata.GroupCategories].List, []string{"Old Cat"}) {
		t.Errorf("categories = %v", st.Current[metadata.GroupCategories].List)
	}
	if !slices.Equal(st.Current[metadata.GroupTags].List, []string{"Raw Tag"}) {
		t.Errorf("tags = %v", st.Current[metadata.GroupTags].List)
	}
	if !st.Current[metadata.GroupCover].IsEmpty() {
		t.Error("cover reads as present for a book without cover_updated_at")
	}
	if !st.Locked[metadata.GroupSubtitle] || !st.Locked[metadata.GroupTags] || st.Locked[metadata.GroupTitle] {
		t.Errorf("locks wrong: %v", st.Locked)
	}
	if st.Sources[metadata.GroupTitle] != metadata.Provider("googlebooks") || st.Sources[metadata.GroupPublisher] != metadata.Manual {
		t.Errorf("sources wrong: %v", st.Sources)
	}

	// An absent value reads as empty; a cover timestamp reads as a cover.
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE book_metadata SET subtitle = NULL, cover_updated_at = now() WHERE book_id = $1`, f.bookID); err != nil {
		t.Fatal(err)
	}
	st = f.read(t)
	if !st.Current[metadata.GroupSubtitle].IsEmpty() {
		t.Error("NULL subtitle does not read as empty")
	}
	if st.Current[metadata.GroupCover].IsEmpty() {
		t.Error("cover with cover_updated_at reads as empty")
	}
}

// The state read locks the row FOR UPDATE: another transaction cannot take the
// row lock until the first one ends.
func TestMetadataReadStateLocksRowForUpdate(t *testing.T) {
	f := newRefreshFixture(t)
	ctx := context.Background()

	err := f.tx(t, func(tx Tx) error {
		if _, err := f.s.ReadMetadataState(ctx, tx, f.bookID); err != nil {
			return err
		}
		other, err := f.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer other.Rollback(ctx)
		var id int64
		err = other.QueryRow(ctx,
			`SELECT book_id FROM book_metadata WHERE book_id = $1 FOR UPDATE NOWAIT`, f.bookID).Scan(&id)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Errorf("second FOR UPDATE NOWAIT err = %v, want lock_not_available (55P03): the state read did not lock the row", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Released after the transaction ended.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var id int64
	if err := tx.QueryRow(ctx,
		`SELECT book_id FROM book_metadata WHERE book_id = $1 FOR UPDATE NOWAIT`, f.bookID).Scan(&id); err != nil {
		t.Errorf("row still locked after commit: %v", err)
	}
}

func TestMetadataReadStateUnknownBook(t *testing.T) {
	f := newRefreshFixture(t)
	err := f.tx(t, func(tx Tx) error {
		_, err := f.s.ReadMetadataState(context.Background(), tx, f.bookID+999)
		return err
	})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// Whatever mix of applies ran, every stored field_sources value parses and every
// key is a lock group (the jsonb map has no CHECK, so the store is the guard).
func TestMetadataFieldSourcesAlwaysParse(t *testing.T) {
	f := newRefreshFixture(t)
	steps := []metadata.Patch{
		{metadata.GroupTitle: {Value: metadata.StrValue("A"), Source: metadata.Provider("openlibrary")}},
		{metadata.GroupPublisher: {Value: metadata.StrValue("B"), Source: metadata.Manual, Locked: true}},
		{metadata.GroupCover: {Value: metadata.StrValue("c"), Source: metadata.Generated}},
		{metadata.GroupLanguage: {Value: metadata.StrValue("fr"), Source: metadata.Embedded}},
		{metadata.GroupTitle: {Value: metadata.StrValue("C"), Source: metadata.Provider("googlebooks")}},
		{metadata.GroupPublisher: {Value: metadata.NullValue()}},
	}
	for i, p := range steps {
		if err := f.apply(t, p, PatchOptions{}); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if n := assertSourcesParse(t, f); n < 3 {
		t.Errorf("%d field_sources entries stored, want at least 3 (title, cover, language)", n)
	}
	src := f.sources(t)
	wantSource(t, src, metadata.GroupTitle, "PROVIDER:googlebooks")
	wantSource(t, src, metadata.GroupCover, "GENERATED")
	wantSource(t, src, metadata.GroupPublisher, "")
}
