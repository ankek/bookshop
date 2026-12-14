package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// Red tests for the provenance-aware re-extract (spec 004-metadata, DEC-064 as
// amended in architecture 4.3; SC-002). RefreshBookMetadata keeps its
// signature; it now follows a group only when the group is unlocked and its
// provenance is EMBEDDED or the group is empty (a missing field_sources key
// means EMBEDDED-or-empty). The DEC-043/046 behaviour for EMBEDDED fields is
// regression-tested here next to the new keep-rules; the older tests in
// books_refresh_test.go stay as they are.

// fileMeta is what a changed file would extract: every group differs from
// baseMeta so that a kept group is visible.
func fileMeta() domain.BookMetadata {
	return domain.BookMetadata{
		Title:         "File Title",
		Subtitle:      new("File Subtitle"),
		Description:   new("File description"),
		Publisher:     new("File Press"),
		PublishedDate: new(time.Date(2020, 5, 6, 0, 0, 0, 0, time.UTC)),
		SeriesName:    new("File Series"),
		SeriesNumber:  new(float64(3)),
		SeriesTotal:   new(int32(9)),
		ISBN10:        new("0306406153"),
		ISBN13:        new("9780306406164"),
		PageCount:     new(int32(321)),
		Language:      new("de"),
	}
}

func (f *refreshFixture) refresh(t *testing.T, m domain.BookMetadata, authors, cats []string) bool {
	t.Helper()
	changed, err := f.s.RefreshBookMetadata(context.Background(), f.bookID, m, authors, cats)
	if err != nil {
		t.Fatalf("RefreshBookMetadata: %v", err)
	}
	return changed
}

// seedSeriesTotal gives the fixture book a series_total so the series group
// has all three columns populated.
func (f *refreshFixture) seedSeriesTotal(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE book_metadata SET series_total = 5 WHERE book_id = $1`, f.bookID); err != nil {
		t.Fatal(err)
	}
}

// Every group whose provenance is PROVIDER or MANUAL is kept as it is, and a
// book where nothing else differs reports no change.
func TestRefreshProvenanceKeepsProviderAndManualValues(t *testing.T) {
	for _, kind := range []string{"PROVIDER:openlibrary", "MANUAL"} {
		t.Run(kind, func(t *testing.T) {
			f := newRefreshFixture(t)
			f.seedSeriesTotal(t)
			src := map[string]string{}
			for _, g := range []metadata.Group{
				metadata.GroupTitle, metadata.GroupSubtitle, metadata.GroupDescription, metadata.GroupPublisher,
				metadata.GroupPublishedDate, metadata.GroupSeries, metadata.GroupISBN, metadata.GroupPageCount,
				metadata.GroupLanguage, metadata.GroupAuthors, metadata.GroupCategories,
			} {
				src[string(g)] = kind
			}
			f.setSources(t, src)
			before := f.meta(t)

			changed := f.refresh(t, fileMeta(), []string{"File Author"}, []string{"File Cat"})
			if changed {
				t.Error("changed = true although every group is protected")
			}
			got := f.meta(t)
			if got.Title != before.Title || str(got.Subtitle) != str(before.Subtitle) ||
				str(got.Description) != str(before.Description) || str(got.Publisher) != str(before.Publisher) ||
				str(got.Language) != str(before.Language) {
				t.Errorf("text columns changed:\n got %+v\nwant %+v", got, before)
			}
			if got.PublishedDate == nil || !got.PublishedDate.Equal(*before.PublishedDate) {
				t.Errorf("published_date = %v, want %v", got.PublishedDate, before.PublishedDate)
			}
			if got.PageCount == nil || *got.PageCount != *before.PageCount {
				t.Errorf("page_count = %v, want %v", got.PageCount, *before.PageCount)
			}
			if str(got.SeriesName) != "Old Series" || got.SeriesNumber == nil || *got.SeriesNumber != 1 {
				t.Errorf("series = %v #%v, want Old Series #1 (all three columns follow one provenance)",
					str(got.SeriesName), got.SeriesNumber)
			}
			if str(got.ISBN10) != "0306406152" || str(got.ISBN13) != "9780306406157" {
				t.Errorf("isbns = %v / %v, want both kept", str(got.ISBN10), str(got.ISBN13))
			}
			var total *int32
			if err := f.pool.QueryRow(context.Background(),
				`SELECT series_total FROM book_metadata WHERE book_id = $1`, f.bookID).Scan(&total); err != nil {
				t.Fatal(err)
			}
			if total == nil || *total != 5 {
				t.Errorf("series_total = %v, want 5 kept", total)
			}
			if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
				t.Errorf("authors = %v, want kept", a)
			}
			if c := f.categories(t); !slices.Equal(c, []string{"Old Cat"}) {
				t.Errorf("categories = %v, want kept", c)
			}
			// Provenance itself is not rewritten by a refresh that changed nothing.
			for g, want := range src {
				if have := f.sources(t)[g]; have != want {
					t.Errorf("field_sources[%s] = %q, want %q", g, have, want)
				}
			}
		})
	}
}

// DEC-064: a file that drops a field never clears a PROVIDER or MANUAL value.
func TestRefreshProvenanceNeverClearsProviderOrManual(t *testing.T) {
	f := newRefreshFixture(t)
	f.seedSeriesTotal(t)
	f.setSources(t, map[string]string{
		"subtitle": "PROVIDER:googlebooks", "description": "MANUAL", "publisher": "PROVIDER:openlibrary",
		"publishedDate": "MANUAL", "series": "PROVIDER:openlibrary", "isbn": "MANUAL",
		"pageCount": "PROVIDER:googlebooks", "language": "MANUAL",
	})
	bare := domain.BookMetadata{Title: "Old Title"} // the file now has nothing else
	if f.refresh(t, bare, nil, nil) {
		t.Error("changed = true although every dropped field is protected")
	}
	got := f.meta(t)
	if str(got.Subtitle) != "Old Subtitle" || str(got.Description) != "Old description" ||
		str(got.Publisher) != "Old Press" || str(got.Language) != "en" ||
		str(got.SeriesName) != "Old Series" || str(got.ISBN13) != "9780306406157" ||
		got.PublishedDate == nil || got.PageCount == nil {
		t.Errorf("a protected field was cleared: %+v", got)
	}
}

// Fields with provenance EMBEDDED (explicit or by a missing key) or that are
// empty follow the file; a field the file drops is cleared (DEC-043/046
// regression) and its source key goes with it.
func TestRefreshProvenanceFollowsEmbeddedAndEmpty(t *testing.T) {
	f := newRefreshFixture(t)
	f.setSources(t, map[string]string{
		"title": "EMBEDDED", "subtitle": "EMBEDDED", "language": "EMBEDDED",
		// publisher, publishedDate, ...: no key = EMBEDDED
	})
	// description is empty and has no source: the file fills it.
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE book_metadata SET description = NULL WHERE book_id = $1`, f.bookID); err != nil {
		t.Fatal(err)
	}

	nm := fileMeta()
	nm.Subtitle = nil  // dropped by the file
	nm.Language = nil  // dropped by the file, explicit EMBEDDED
	nm.Publisher = nil // dropped by the file, no source key
	if !f.refresh(t, nm, []string{"File Author"}, []string{"File Cat"}) {
		t.Fatal("changed = false although embedded fields differ")
	}
	got := f.meta(t)
	if got.Title != "File Title" || str(got.Description) != "File description" {
		t.Errorf("title %q description %q, want the file values", got.Title, str(got.Description))
	}
	if got.Subtitle != nil || got.Language != nil || got.Publisher != nil {
		t.Errorf("fields the file dropped were not cleared: subtitle %q language %q publisher %q",
			str(got.Subtitle), str(got.Language), str(got.Publisher))
	}
	if str(got.SeriesName) != "File Series" || str(got.ISBN13) != "9780306406164" ||
		got.PageCount == nil || *got.PageCount != 321 {
		t.Errorf("unsourced embedded groups did not follow: series %q isbn13 %q pages %v",
			str(got.SeriesName), str(got.ISBN13), got.PageCount)
	}
	if a := f.authors(t); !slices.Equal(a, []string{"File Author"}) {
		t.Errorf("authors = %v, want [File Author]", a)
	}
	if c := f.categories(t); !slices.Equal(c, []string{"File Cat"}) {
		t.Errorf("categories = %v, want [File Cat]", c)
	}

	src := f.sources(t)
	for _, g := range []metadata.Group{metadata.GroupSubtitle, metadata.GroupLanguage, metadata.GroupPublisher} {
		wantSource(t, src, g, "") // a cleared group has no source
	}
	for _, g := range []metadata.Group{metadata.GroupTitle, metadata.GroupDescription} {
		wantSource(t, src, g, "EMBEDDED")
	}
	assertSourcesParse(t, f)
}

// One protected group does not hold back the others.
func TestRefreshProvenanceIsPerGroup(t *testing.T) {
	f := newRefreshFixture(t)
	f.setSources(t, map[string]string{"title": "PROVIDER:googlebooks"})
	nm := baseMeta()
	nm.Title = "File Title"
	nm.Publisher = new("File Press")
	if !f.refresh(t, nm, nil, nil) {
		t.Error("changed = false although publisher differs")
	}
	got := f.meta(t)
	if got.Title != "Old Title" {
		t.Errorf("title = %q, want the PROVIDER value kept", got.Title)
	}
	if str(got.Publisher) != "File Press" {
		t.Errorf("publisher = %q, want File Press", str(got.Publisher))
	}
}

// A lock wins over an EMBEDDED provenance, per group; series and isbn lock all
// of their columns.
func TestRefreshProvenanceLocksWinOverEmbedded(t *testing.T) {
	f := newRefreshFixture(t)
	f.setSources(t, map[string]string{"title": "EMBEDDED", "series": "EMBEDDED", "isbn": "EMBEDDED"})
	f.lock(t, "title_locked")
	f.lock(t, "series_locked")
	f.lock(t, "isbn_locked")
	f.refresh(t, fileMeta(), nil, nil)
	got := f.meta(t)
	if got.Title != "Old Title" || str(got.SeriesName) != "Old Series" || got.SeriesNumber == nil || *got.SeriesNumber != 1 ||
		str(got.ISBN10) != "0306406152" || str(got.ISBN13) != "9780306406157" {
		t.Errorf("locked groups changed: %+v", got)
	}
	if str(got.Publisher) != "File Press" {
		t.Errorf("unlocked publisher = %q, want File Press", str(got.Publisher))
	}
}

// Author and category links follow the same predicate; an EMBEDDED set is
// replaced, a PROVIDER or MANUAL one is skipped (and so is its change flag).
func TestRefreshProvenanceLinksFollowSamePredicate(t *testing.T) {
	t.Run("authors PROVIDER and categories MANUAL are kept", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.setSources(t, map[string]string{"authors": "PROVIDER:openlibrary", "categories": "MANUAL"})
		if f.refresh(t, baseMeta(), []string{"File Author"}, []string{"File Cat"}) {
			t.Error("changed = true although both link sets are protected")
		}
		if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
			t.Errorf("authors = %v, want kept", a)
		}
		if c := f.categories(t); !slices.Equal(c, []string{"Old Cat"}) {
			t.Errorf("categories = %v, want kept", c)
		}
	})
	t.Run("authors MANUAL keep while categories EMBEDDED follow", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.setSources(t, map[string]string{"authors": "MANUAL", "categories": "EMBEDDED"})
		if !f.refresh(t, baseMeta(), []string{"File Author"}, []string{"File Cat"}) {
			t.Error("changed = false although categories differ")
		}
		if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
			t.Errorf("authors = %v, want kept", a)
		}
		if c := f.categories(t); !slices.Equal(c, []string{"File Cat"}) {
			t.Errorf("categories = %v, want [File Cat]", c)
		}
	})
	t.Run("unsourced links follow", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.refresh(t, baseMeta(), []string{"File Author"}, []string{"File Cat"})
		if a := f.authors(t); !slices.Equal(a, []string{"File Author"}) {
			t.Errorf("authors = %v, want [File Author]", a)
		}
	})
	t.Run("a link set that has no extracted value keeps the links even when EMBEDDED", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.setSources(t, map[string]string{"authors": "EMBEDDED", "categories": "EMBEDDED"})
		f.refresh(t, baseMeta(), nil, nil)
		if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
			t.Errorf("authors = %v, want kept (A13)", a)
		}
	})
}

// Tags are never extracted from a file, so a re-extract leaves the tag links
// as they are whatever their provenance or lock.
func TestRefreshProvenanceSkipsTagLinks(t *testing.T) {
	for name, setup := range map[string]func(f *refreshFixture, t *testing.T){
		"MANUAL": func(f *refreshFixture, t *testing.T) { f.setSources(t, map[string]string{"tags": "MANUAL"}) },
		"PROVIDER": func(f *refreshFixture, t *testing.T) {
			f.setSources(t, map[string]string{"tags": "PROVIDER:openlibrary"})
		},
		"locked":      func(f *refreshFixture, t *testing.T) { f.lock(t, "tags_locked") },
		"no source":   func(f *refreshFixture, t *testing.T) {},
		"all locked":  func(f *refreshFixture, t *testing.T) { lockAll(t, f) },
		"others lock": func(f *refreshFixture, t *testing.T) { f.lock(t, "title_locked") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRefreshFixture(t)
			f.rawTags(t, "to-read", "Favourite")
			setup(f, t)
			f.refresh(t, fileMeta(), []string{"File Author"}, []string{"File Cat"})
			if tg := f.tags(t); !slices.Equal(tg, []string{"Favourite", "to-read"}) {
				t.Errorf("tags = %v, want kept", tg)
			}
		})
	}
}

var allLockColumns = []string{
	"title_locked", "subtitle_locked", "authors_locked", "description_locked", "publisher_locked",
	"published_date_locked", "series_locked", "isbn_locked", "page_count_locked", "language_locked",
	"categories_locked", "tags_locked", "cover_locked",
}

func lockAll(t *testing.T, f *refreshFixture) {
	t.Helper()
	for _, c := range allLockColumns {
		f.lock(t, c)
	}
}

// A book with all 13 groups locked keeps its metadata and links untouched and
// reports no change.
func TestRefreshProvenanceAllLockedBookIsUntouched(t *testing.T) {
	f := newRefreshFixture(t)
	f.setSources(t, map[string]string{"title": "EMBEDDED"})
	lockAll(t, f)
	before := f.meta(t)
	var updatedBefore time.Time
	if err := f.pool.QueryRow(context.Background(),
		`SELECT updated_at FROM books WHERE id = $1`, f.bookID).Scan(&updatedBefore); err != nil {
		t.Fatal(err)
	}

	if f.refresh(t, fileMeta(), []string{"File Author"}, []string{"File Cat"}) {
		t.Error("changed = true for an all-locked book")
	}
	got := f.meta(t)
	if got.Title != before.Title || str(got.Subtitle) != str(before.Subtitle) || str(got.Publisher) != str(before.Publisher) ||
		str(got.SeriesName) != str(before.SeriesName) || str(got.ISBN13) != str(before.ISBN13) ||
		str(got.Language) != str(before.Language) || got.PageCount == nil || *got.PageCount != *before.PageCount {
		t.Errorf("metadata changed for an all-locked book:\n got %+v\nwant %+v", got, before)
	}
	if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
		t.Errorf("authors = %v, want kept", a)
	}
	if c := f.categories(t); !slices.Equal(c, []string{"Old Cat"}) {
		t.Errorf("categories = %v, want kept", c)
	}
	var updatedAfter time.Time
	if err := f.pool.QueryRow(context.Background(),
		`SELECT updated_at FROM books WHERE id = $1`, f.bookID).Scan(&updatedAfter); err != nil {
		t.Fatal(err)
	}
	if !updatedAfter.Equal(updatedBefore) {
		t.Errorf("books.updated_at moved for an untouched book: %v -> %v", updatedBefore, updatedAfter)
	}

	// The DRM flag is a file attribute, not metadata: it still refreshes.
	drmChanged, err := f.s.RefreshFile(context.Background(), f.otherID, 20, time.Unix(1_700_000_000, 0).UTC(), true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !drmChanged {
		t.Error("RefreshFile did not refresh the DRM flag of an all-locked book")
	}
}

// What a refresh does write is still a valid provenance map.
func TestRefreshProvenanceKeepsFieldSourcesValid(t *testing.T) {
	f := newRefreshFixture(t)
	f.setSources(t, map[string]string{"title": "PROVIDER:googlebooks", "subtitle": "EMBEDDED", "authors": "MANUAL"})
	nm := fileMeta()
	nm.Subtitle = nil
	f.refresh(t, nm, []string{"File Author"}, []string{"File Cat"})
	if n := assertSourcesParse(t, f); n == 0 {
		t.Error("field_sources lost every entry")
	}
	src := f.sources(t)
	wantSource(t, src, metadata.GroupTitle, "PROVIDER:googlebooks")
	wantSource(t, src, metadata.GroupAuthors, "MANUAL")
}
