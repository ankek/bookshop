package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// Red tests for the changed-file refresh store seams (spec 002-scan-followups,
// FR-001, FR-004, FR-008, FR-009, FR-016). They run against real PostgreSQL.
//
// Signatures coded against (data-model.md):
//
//	ExistingFile.ModUnix int64, ExistingFile.DRMProtected bool
//	(*BookStore).RefreshFile(ctx, fileID, size int64, modifiedAt time.Time, drm bool) (drmChanged bool, err error)
//	(*BookStore).RefreshBookMetadata(ctx, bookID int64, m domain.BookMetadata, authors, categories []string) (changed bool, err error)

type refreshFixture struct {
	pool   *pgxpool.Pool
	s      *BookStore
	libID  int64
	bookID int64
	// fileID/otherID are the two files of the book.
	fileID, otherID int64
}

//go:fix inline
func sp(s string) *string { return new(s) }

//go:fix inline
func fp(f float64) *float64 { return new(f) }

//go:fix inline
func ip(i int32) *int32 { return new(i) }

//go:fix inline
func tp(t time.Time) *time.Time { return new(t) }

func baseMeta() domain.BookMetadata {
	return domain.BookMetadata{
		Title:         "Old Title",
		Subtitle:      new("Old Subtitle"),
		Description:   new("Old description"),
		Publisher:     new("Old Press"),
		PublishedDate: new(time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC)),
		SeriesName:    new("Old Series"),
		SeriesNumber:  new(float64(1)),
		ISBN10:        new("0306406152"),
		ISBN13:        new("9780306406157"),
		PageCount:     new(int32(100)),
		Language:      new("en"),
	}
}

func newRefreshFixture(t *testing.T) *refreshFixture {
	t.Helper()
	pool := TestPool(t)
	ctx := context.Background()
	libID, err := NewLibraryStore(pool).Create(ctx, CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := NewBookStore(pool)
	mt := time.Unix(1_700_000_000, 900_000_000).UTC() // sub-second part must be ignored
	id, err := s.InsertBook(ctx, NewBook{
		LibraryID:  libID,
		Metadata:   baseMeta(),
		Authors:    []string{"Old Author One", "Old Author Two"},
		Categories: []string{"Old Cat"},
		Files: []NewFile{
			{SubPath: "a/book.epub", FileName: "book.epub", FileType: domain.FileTypeEPUB, SizeBytes: 10, ModifiedAt: mt, DRMProtected: true},
			{SubPath: "a/book.pdf", FileName: "book.pdf", FileType: domain.FileTypePDF, SizeBytes: 20, ModifiedAt: mt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ex, err := s.ExistingFiles(ctx, libID)
	if err != nil {
		t.Fatal(err)
	}
	return &refreshFixture{
		pool: pool, s: s, libID: libID, bookID: id,
		fileID: ex[domain.FileKey{SubPath: "a/book.epub"}].FileID, otherID: ex[domain.FileKey{SubPath: "a/book.pdf"}].FileID,
	}
}

func (f *refreshFixture) names(t *testing.T, q string) []string {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), q, f.bookID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *refreshFixture) authors(t *testing.T) []string {
	return f.names(t, `SELECT a.name FROM book_authors ba JOIN authors a ON a.id = ba.author_id
	                    WHERE ba.book_id = $1 ORDER BY ba.position`)
}

func (f *refreshFixture) categories(t *testing.T) []string {
	return f.names(t, `SELECT c.name FROM book_categories bc JOIN categories c ON c.id = bc.category_id
	                    WHERE bc.book_id = $1 ORDER BY c.name`)
}

func (f *refreshFixture) meta(t *testing.T) domain.BookMetadata {
	t.Helper()
	var m domain.BookMetadata
	err := f.pool.QueryRow(context.Background(),
		`SELECT title, subtitle, description, publisher, published_date, series_name, series_number,
		        isbn10, isbn13, page_count, language
		   FROM book_metadata WHERE book_id = $1`, f.bookID).
		Scan(&m.Title, &m.Subtitle, &m.Description, &m.Publisher, &m.PublishedDate, &m.SeriesName,
			&m.SeriesNumber, &m.ISBN10, &m.ISBN13, &m.PageCount, &m.Language)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *refreshFixture) lock(t *testing.T, column string) {
	t.Helper()
	// column comes from this file's own constants, never from input.
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE book_metadata SET `+column+` = true WHERE book_id = $1`, f.bookID); err != nil {
		t.Fatal(err)
	}
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// FR-001: the snapshot carries whole-second mtime and the DRM flag.
func TestExistingFilesReturnsModUnixAndDRM(t *testing.T) {
	f := newRefreshFixture(t)
	ex, err := f.s.ExistingFiles(context.Background(), f.libID)
	if err != nil {
		t.Fatal(err)
	}
	epub, pdf := ex[domain.FileKey{SubPath: "a/book.epub"}], ex[domain.FileKey{SubPath: "a/book.pdf"}]
	if epub.ModUnix != 1_700_000_000 || pdf.ModUnix != 1_700_000_000 {
		t.Errorf("ModUnix = %d / %d, want 1700000000 (whole seconds, sub-second dropped)", epub.ModUnix, pdf.ModUnix)
	}
	if !epub.DRMProtected {
		t.Error("epub DRMProtected = false, want true")
	}
	if pdf.DRMProtected {
		t.Error("pdf DRMProtected = true, want false")
	}
}

// FR-004/FR-009: RefreshFile stores size, mtime and DRM; it reports a DRM
// change only.
func TestRefreshFileStoresStatsAndReportsDRMChangeOnly(t *testing.T) {
	f := newRefreshFixture(t)
	ctx := context.Background()
	t2 := time.Unix(1_700_000_500, 0).UTC()

	// Size and mtime change, DRM stays true: no DRM change reported.
	drmChanged, err := f.s.RefreshFile(ctx, f.fileID, 99, t2, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if drmChanged {
		t.Error("drmChanged = true for a size/mtime-only change")
	}
	ex, _ := f.s.ExistingFiles(ctx, f.libID)
	if got := ex[domain.FileKey{SubPath: "a/book.epub"}]; got.Size != 99 || got.ModUnix != 1_700_000_500 || !got.DRMProtected {
		t.Errorf("after refresh: %+v, want size 99, modUnix 1700000500, drm true", got)
	}

	// DRM flips to false: reported.
	drmChanged, err = f.s.RefreshFile(ctx, f.fileID, 100, t2, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if !drmChanged {
		t.Error("drmChanged = false when the flag flipped true -> false")
	}
	ex, _ = f.s.ExistingFiles(ctx, f.libID)
	if ex[domain.FileKey{SubPath: "a/book.epub"}].DRMProtected {
		t.Error("DRM flag not stored")
	}

	// And false -> true on the other file.
	drmChanged, err = f.s.RefreshFile(ctx, f.otherID, 21, t2, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !drmChanged {
		t.Error("drmChanged = false when the flag flipped false -> true")
	}

	// Identical values again: nothing to report.
	drmChanged, err = f.s.RefreshFile(ctx, f.otherID, 21, t2, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if drmChanged {
		t.Error("drmChanged = true for identical values")
	}

	// The sibling row is untouched by a refresh of the first.
	ex, _ = f.s.ExistingFiles(ctx, f.libID)
	if got := ex[domain.FileKey{SubPath: "a/book.pdf"}]; got.Size != 21 {
		t.Errorf("pdf size = %d, want 21", got.Size)
	}
}

// FR-008: RefreshBookMetadata replaces metadata and both link sets, and
// reports a change.
func TestRefreshBookMetadataReplacesMetadataAndLinks(t *testing.T) {
	f := newRefreshFixture(t)
	ctx := context.Background()

	nm := domain.BookMetadata{
		Title:         "New Title",
		Subtitle:      new("New Subtitle"),
		Description:   new("New description"),
		Publisher:     new("New Press"),
		PublishedDate: new(time.Date(2020, 5, 6, 0, 0, 0, 0, time.UTC)),
		SeriesName:    new("New Series"),
		SeriesNumber:  new(float64(3)),
		ISBN10:        new("0306406153"),
		ISBN13:        new("9780306406164"),
		PageCount:     new(int32(321)),
		Language:      new("de"),
	}
	changed, err := f.s.RefreshBookMetadata(ctx, f.bookID, nm, []string{"New A", "New B", "New C"}, []string{"New Cat", "Other Cat"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("changed = false after replacing every field")
	}

	got := f.meta(t)
	if got.Title != "New Title" || str(got.Subtitle) != "New Subtitle" || str(got.Description) != "New description" ||
		str(got.Publisher) != "New Press" || str(got.SeriesName) != "New Series" ||
		str(got.ISBN10) != "0306406153" || str(got.ISBN13) != "9780306406164" || str(got.Language) != "de" {
		t.Errorf("text columns not replaced: %+v", got)
	}
	if got.SeriesNumber == nil || *got.SeriesNumber != 3 || got.PageCount == nil || *got.PageCount != 321 {
		t.Errorf("numeric columns not replaced: series %v pages %v", got.SeriesNumber, got.PageCount)
	}
	if got.PublishedDate == nil || !got.PublishedDate.Equal(*nm.PublishedDate) {
		t.Errorf("published_date = %v, want %v", got.PublishedDate, nm.PublishedDate)
	}
	if a := f.authors(t); !slices.Equal(a, []string{"New A", "New B", "New C"}) {
		t.Errorf("authors = %v, want [New A New B New C] in order", a)
	}
	if c := f.categories(t); !slices.Equal(c, []string{"New Cat", "Other Cat"}) {
		t.Errorf("categories = %v, want [New Cat Other Cat]", c)
	}

	// A field that the new extraction no longer has is cleared (file content
	// is authoritative, A12).
	nm.Subtitle = nil
	changed, err = f.s.RefreshBookMetadata(ctx, f.bookID, nm, []string{"New A", "New B", "New C"}, []string{"New Cat", "Other Cat"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("changed = false when a field was cleared")
	}
	if f.meta(t).Subtitle != nil {
		t.Error("subtitle not cleared")
	}
}

// FR-009: identical input reports no change and leaves everything as it was.
func TestRefreshBookMetadataIdenticalInputReportsNoChange(t *testing.T) {
	f := newRefreshFixture(t)
	ctx := context.Background()

	changed, err := f.s.RefreshBookMetadata(ctx, f.bookID, baseMeta(),
		[]string{"Old Author One", "Old Author Two"}, []string{"Old Cat"})
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("changed = true for identical input")
	}
	if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
		t.Errorf("authors = %v, want unchanged", a)
	}
	if c := f.categories(t); !slices.Equal(c, []string{"Old Cat"}) {
		t.Errorf("categories = %v, want unchanged", c)
	}

	// Only the author set differs: that alone is a change.
	changed, err = f.s.RefreshBookMetadata(ctx, f.bookID, baseMeta(),
		[]string{"Old Author One"}, []string{"Old Cat"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("changed = false when only the author set differs")
	}
	if a := f.authors(t); !slices.Equal(a, []string{"Old Author One"}) {
		t.Errorf("authors = %v, want [Old Author One]", a)
	}

	// Only the category set differs.
	changed, err = f.s.RefreshBookMetadata(ctx, f.bookID, baseMeta(),
		[]string{"Old Author One"}, []string{"Old Cat", "Second Cat"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("changed = false when only the category set differs")
	}
}

// A13: an empty author or category set keeps the existing links.
func TestRefreshBookMetadataEmptySetKeepsLinks(t *testing.T) {
	f := newRefreshFixture(t)
	ctx := context.Background()

	// Identical metadata, empty sets: no change, links kept.
	changed, err := f.s.RefreshBookMetadata(ctx, f.bookID, baseMeta(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("changed = true: empty sets must not count as a difference")
	}

	// Different metadata, empty sets: the metadata changes, links stay.
	nm := baseMeta()
	nm.Title = "Retitled"
	changed, err = f.s.RefreshBookMetadata(ctx, f.bookID, nm, []string{}, []string{})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("changed = false although the title differs")
	}
	if f.meta(t).Title != "Retitled" {
		t.Error("title not refreshed")
	}
	if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
		t.Errorf("authors = %v, want kept [Old Author One Old Author Two]", a)
	}
	if c := f.categories(t); !slices.Equal(c, []string{"Old Cat"}) {
		t.Errorf("categories = %v, want kept [Old Cat]", c)
	}
}

// FR-008/DEC-046: a locked column keeps its value; a difference confined to
// locked columns is not a change.
func TestRefreshBookMetadataHonorsLocks(t *testing.T) {
	ctx := context.Background()

	t.Run("title_locked keeps the title, other fields refresh", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.lock(t, "title_locked")
		nm := baseMeta()
		nm.Title = "File Title"
		nm.Publisher = new("New Press")
		changed, err := f.s.RefreshBookMetadata(ctx, f.bookID, nm, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Error("changed = false although publisher differs")
		}
		got := f.meta(t)
		if got.Title != "Old Title" {
			t.Errorf("locked title = %q, want %q", got.Title, "Old Title")
		}
		if str(got.Publisher) != "New Press" {
			t.Errorf("publisher = %q, want New Press", str(got.Publisher))
		}
	})

	t.Run("a difference only in the locked column is no change", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.lock(t, "title_locked")
		nm := baseMeta()
		nm.Title = "File Title"
		changed, err := f.s.RefreshBookMetadata(ctx, f.bookID, nm, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			t.Error("changed = true although only the locked title differs")
		}
		if f.meta(t).Title != "Old Title" {
			t.Error("locked title was overwritten")
		}
	})

	t.Run("series_locked guards name and number", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.lock(t, "series_locked")
		nm := baseMeta()
		nm.SeriesName, nm.SeriesNumber = new("Other"), new(float64(9))
		if _, err := f.s.RefreshBookMetadata(ctx, f.bookID, nm, nil, nil); err != nil {
			t.Fatal(err)
		}
		got := f.meta(t)
		if str(got.SeriesName) != "Old Series" || got.SeriesNumber == nil || *got.SeriesNumber != 1 {
			t.Errorf("series = %v #%v, want Old Series #1", str(got.SeriesName), got.SeriesNumber)
		}
	})

	t.Run("isbn_locked guards both isbns", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.lock(t, "isbn_locked")
		nm := baseMeta()
		nm.ISBN10, nm.ISBN13 = new("1111111111"), new("9781111111111")
		if _, err := f.s.RefreshBookMetadata(ctx, f.bookID, nm, nil, nil); err != nil {
			t.Fatal(err)
		}
		got := f.meta(t)
		if str(got.ISBN10) != "0306406152" || str(got.ISBN13) != "9780306406157" {
			t.Errorf("isbns = %v / %v, want the stored values", str(got.ISBN10), str(got.ISBN13))
		}
	})

	t.Run("authors_locked and categories_locked keep the links", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.lock(t, "authors_locked")
		f.lock(t, "categories_locked")
		changed, err := f.s.RefreshBookMetadata(ctx, f.bookID, baseMeta(), []string{"Someone Else"}, []string{"Other Cat"})
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			t.Error("changed = true although only locked link sets differ")
		}
		if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
			t.Errorf("authors = %v, want kept", a)
		}
		if c := f.categories(t); !slices.Equal(c, []string{"Old Cat"}) {
			t.Errorf("categories = %v, want kept", c)
		}
	})
}

// A4: search_vector is generated, so the refresh makes the new title
// searchable and the old one not.
func TestRefreshBookMetadataRefreshesSearchVector(t *testing.T) {
	f := newRefreshFixture(t)
	ctx := context.Background()
	count := func(word string) int {
		var n int
		if err := f.pool.QueryRow(ctx,
			`SELECT count(*) FROM book_metadata WHERE search_vector @@ plainto_tsquery('simple', $1)`, word).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("old") != 1 || count("zanzibar") != 0 {
		t.Fatalf("precondition: old=%d zanzibar=%d, want 1/0", count("old"), count("zanzibar"))
	}
	nm := baseMeta()
	nm.Title = "Zanzibar Chronicles"
	nm.Subtitle, nm.SeriesName, nm.Publisher = nil, nil, nil
	if _, err := f.s.RefreshBookMetadata(ctx, f.bookID, nm, nil, nil); err != nil {
		t.Fatal(err)
	}
	if count("zanzibar") != 1 {
		t.Error("new title not searchable")
	}
	if count("old") != 0 {
		t.Error("old title still searchable")
	}
}

// FR-008: metadata and links change in one transaction. A link failure after
// the metadata update must roll everything back.
func TestRefreshBookMetadataIsAtomic(t *testing.T) {
	f := newRefreshFixture(t)
	nm := baseMeta()
	nm.Title = "Should Not Persist"
	// A NUL byte is rejected by PostgreSQL text, failing the author step.
	_, err := f.s.RefreshBookMetadata(context.Background(), f.bookID, nm,
		[]string{"Fine Name", "bad\x00name"}, []string{"Fresh Cat"})
	if err == nil {
		t.Fatal("expected an error for an unstorable author name")
	}
	if f.meta(t).Title != "Old Title" {
		t.Error("metadata update survived a failed link step: not one transaction")
	}
	if a := f.authors(t); !slices.Equal(a, []string{"Old Author One", "Old Author Two"}) {
		t.Errorf("authors = %v, want unchanged after rollback", a)
	}
	if c := f.categories(t); !slices.Equal(c, []string{"Old Cat"}) {
		t.Errorf("categories = %v, want unchanged after rollback", c)
	}
}

// T009: archive entry rows share a zip sub-path, are keyed by FileKey, upsert
// on their own partial index, carry file_hash and come back from the read
// path with ArchiveEntry set; a loose row with the same path is a different
// identity.
func TestEntryRowsKeyedByFileKey(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libID, err := NewLibraryStore(pool).Create(ctx, CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := NewBookStore(pool)
	now := time.Unix(1_700_000_000, 0).UTC()
	entry := func(e, hash string, size int64) NewFile {
		return NewFile{SubPath: "z/books.zip", FileName: "Dune.epub", FileType: domain.FileTypeEPUB,
			SizeBytes: size, ModifiedAt: now, ArchiveEntry: new(e), FileHash: hash}
	}
	id, err := s.InsertBook(ctx, NewBook{LibraryID: libID, Metadata: domain.BookMetadata{Title: "t"},
		Files: []NewFile{
			entry("a/Dune.epub", "crc32:00000001", 5),
			entry("b/Dune.epub", "crc32:00000002", 6),
			{SubPath: "z/books.zip", FileName: "books.zip", FileType: domain.FileTypeCBX, SizeBytes: 9, ModifiedAt: now},
		}})
	if err != nil {
		t.Fatal(err)
	}
	ex, err := s.ExistingFiles(ctx, libID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ex) != 3 {
		t.Fatalf("got %d rows, want 3: %+v", len(ex), ex)
	}
	a := ex[domain.FileKey{SubPath: "z/books.zip", Entry: "a/Dune.epub"}]
	if a.ArchiveEntry == nil || *a.ArchiveEntry != "a/Dune.epub" || a.FileHash != "crc32:00000001" || a.Size != 5 {
		t.Fatalf("entry row = %+v", a)
	}
	loose := ex[domain.FileKey{SubPath: "z/books.zip"}]
	if loose.FileID == 0 || loose.ArchiveEntry != nil || loose.FileHash != "" {
		t.Fatalf("loose row = %+v", loose)
	}

	// Re-attaching the same entry upserts in place (same id, new values).
	if err := s.AttachFile(ctx, id, entry("a/Dune.epub", "crc32:0000000f", 7)); err != nil {
		t.Fatal(err)
	}
	ex2, _ := s.ExistingFiles(ctx, libID)
	a2 := ex2[domain.FileKey{SubPath: "z/books.zip", Entry: "a/Dune.epub"}]
	if len(ex2) != 3 || a2.FileID != a.FileID || a2.Size != 7 || a2.FileHash != "crc32:0000000f" {
		t.Fatalf("after upsert: n=%d row=%+v", len(ex2), a2)
	}

	// RefreshFile writes file_hash.
	if _, err := s.RefreshFile(ctx, a.FileID, 8, now, false, "crc32:000000aa"); err != nil {
		t.Fatal(err)
	}
	ex3, _ := s.ExistingFiles(ctx, libID)
	if got := ex3[domain.FileKey{SubPath: "z/books.zip", Entry: "a/Dune.epub"}].FileHash; got != "crc32:000000aa" {
		t.Fatalf("file_hash = %q", got)
	}

	// The read path returns ArchiveEntry for entry rows and nil for loose.
	f, err := s.FileByID(ctx, admin(), id, a.FileID)
	if err != nil {
		t.Fatal(err)
	}
	if f.ArchiveEntry == nil || *f.ArchiveEntry != "a/Dune.epub" {
		t.Fatalf("FileByID ArchiveEntry = %v", f.ArchiveEntry)
	}
	lf, err := s.FileByID(ctx, admin(), id, loose.FileID)
	if err != nil || lf.ArchiveEntry != nil {
		t.Fatalf("loose FileByID: %v %v", lf, err)
	}
}
