package postgres_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/dedup"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// T009 (red until T010): store reads behind the duplicate review list.
// DuplicateRows (FR-014, FR-016, FR-017, A2, A3) and Dismissals (FR-003).
// Fixtures are synthetic.

type dupReadEnv struct {
	ctx   context.Context
	pool  *pgxpool.Pool
	books *postgres.BookStore
	lib   int64
}

func newDupReadEnv(t *testing.T, priority ...domain.FileType) *dupReadEnv {
	t.Helper()
	pool := postgres.TestPool(t)
	ctx := context.Background()
	lib, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "dup-reads", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
		FormatPriority: priority,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &dupReadEnv{ctx: ctx, pool: pool, books: postgres.NewBookStore(pool), lib: lib}
}

var dupT0 = time.Unix(1_700_000_000, 0).UTC()

func dupLoose(name string, ft domain.FileType, size int64) postgres.NewFile {
	return postgres.NewFile{SubPath: name, FileName: name, FileType: ft, SizeBytes: size, ModifiedAt: dupT0}
}

func dupEntry(zip, entry string, ft domain.FileType, size int64) postgres.NewFile {
	return postgres.NewFile{
		SubPath: zip, FileName: entry, FileType: ft, SizeBytes: size, ModifiedAt: dupT0,
		ArchiveEntry: &entry, FileHash: "crc32:00000001",
	}
}

func (e *dupReadEnv) add(t *testing.T, lib int64, md domain.BookMetadata, authors []string, files ...postgres.NewFile) int64 {
	t.Helper()
	id, err := e.books.InsertBook(e.ctx, postgres.NewBook{LibraryID: lib, Metadata: md, Authors: authors, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *dupReadEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (e *dupReadEnv) rows(t *testing.T) (map[int64]dedup.Row, []string) {
	t.Helper()
	rows, prio, err := e.books.DuplicateRows(e.ctx, e.lib)
	if err != nil {
		t.Fatalf("DuplicateRows: %v", err)
	}
	m := make(map[int64]dedup.Row, len(rows))
	for _, r := range rows {
		m[r.ID] = r
	}
	return m, prio
}

func TestDuplicateRowsHiddenAndDeleted(t *testing.T) {
	e := newDupReadEnv(t, domain.FileTypeEPUB)
	f := func(n string) postgres.NewFile { return dupLoose(n+".epub", domain.FileTypeEPUB, 10) }

	keeper := e.add(t, e.lib, domain.BookMetadata{Title: "Keeper"}, []string{"A"}, f("keeper"))
	hidden := e.add(t, e.lib, domain.BookMetadata{Title: "Hidden"}, []string{"A"}, f("hidden"))
	deletedCopy := e.add(t, e.lib, domain.BookMetadata{Title: "DeletedCopy"}, []string{"A"}, f("deletedcopy"))
	goneKeeper := e.add(t, e.lib, domain.BookMetadata{Title: "GoneKeeper"}, []string{"B"}, f("gonekeeper"))
	orphanCopy := e.add(t, e.lib, domain.BookMetadata{Title: "OrphanCopy"}, []string{"B"}, f("orphancopy"))
	plain := e.add(t, e.lib, domain.BookMetadata{Title: "Plain"}, []string{"C"}, f("plain"))
	other, err := postgres.NewLibraryStore(e.pool).Create(e.ctx, postgres.CreateLibraryParams{
		Name: "other", Paths: []string{"/other"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	foreign := e.add(t, other, domain.BookMetadata{Title: "Foreign"}, []string{"A"}, f("foreign"))

	e.exec(t, `UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = ANY($1)`,
		[]int64{hidden, deletedCopy}, keeper)
	e.exec(t, `UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = $1`, orphanCopy, goneKeeper)
	e.exec(t, `UPDATE books SET deleted = true, deleted_at = now() WHERE id = ANY($1)`, []int64{deletedCopy, goneKeeper})

	got, _ := e.rows(t)

	for _, id := range []int64{keeper, hidden, plain, goneKeeper, orphanCopy} {
		if _, ok := got[id]; !ok {
			t.Errorf("book %d missing from DuplicateRows", id)
		}
	}
	if _, ok := got[deletedCopy]; ok {
		t.Errorf("soft-deleted copy %d must be excluded", deletedCopy)
	}
	if _, ok := got[foreign]; ok {
		t.Errorf("book %d of another library must be excluded (FR-014)", foreign)
	}
	if r := got[hidden]; r.KeeperID == nil || *r.KeeperID != keeper {
		t.Errorf("hidden copy KeeperID = %v, want %d (hidden rows are included for FR-016)", r.KeeperID, keeper)
	}
	if r := got[keeper]; r.KeeperID != nil || r.Deleted {
		t.Errorf("keeper row = KeeperID %v Deleted %v, want nil/false", r.KeeperID, r.Deleted)
	}
	if r := got[plain]; r.KeeperID != nil || r.Deleted {
		t.Errorf("plain row = KeeperID %v Deleted %v, want nil/false", r.KeeperID, r.Deleted)
	}
	if r, ok := got[goneKeeper]; !ok || !r.Deleted {
		t.Errorf("soft-deleted keeper must be present and flagged Deleted (A16), got %+v ok=%v", r, ok)
	}
	if r := got[orphanCopy]; r.KeeperID == nil || *r.KeeperID != goneKeeper {
		t.Errorf("copy under a soft-deleted keeper KeeperID = %v, want %d", r.KeeperID, goneKeeper)
	}
}

func TestDuplicateRowsAuthorsOrdered(t *testing.T) {
	e := newDupReadEnv(t, domain.FileTypeEPUB)
	want := []string{"Zed Last", "Alpha First", "Mid Name"} // position order, not alphabetical
	id := e.add(t, e.lib, domain.BookMetadata{Title: "Anthology"}, want,
		dupLoose("anthology.epub", domain.FileTypeEPUB, 1))
	none := e.add(t, e.lib, domain.BookMetadata{Title: "Anonymous"}, nil,
		dupLoose("anonymous.epub", domain.FileTypeEPUB, 1))

	got, _ := e.rows(t)
	if r, ok := got[id]; !ok || !slices.Equal(r.Authors, want) {
		t.Errorf("Authors = %v (present %v), want %v in position order", r.Authors, ok, want)
	}
	if r, ok := got[none]; !ok || len(r.Authors) != 0 {
		t.Errorf("book without authors: Authors = %v (present %v), want empty", r.Authors, ok)
	}
}

func TestDuplicateRowsPrimaryFile(t *testing.T) {
	// Priority PDF before EPUB; FB2 is not listed and so ranks after both.
	e := newDupReadEnv(t, domain.FileTypePDF, domain.FileTypeEPUB)

	multi := e.add(t, e.lib, domain.BookMetadata{Title: "Multi"}, []string{"A"},
		dupLoose("multi.epub", domain.FileTypeEPUB, 100),
		dupLoose("multi.pdf", domain.FileTypePDF, 7),
		dupEntry("multi.zip", "multi.fb2", domain.FileTypeFB2, 900))
	inZip := e.add(t, e.lib, domain.BookMetadata{Title: "In Zip"}, []string{"A"},
		dupEntry("pack.zip", "inzip.fb2", domain.FileTypeFB2, 555))
	drm := e.add(t, e.lib, domain.BookMetadata{Title: "Locked"}, []string{"A"},
		postgres.NewFile{SubPath: "locked.epub", FileName: "locked.epub", FileType: domain.FileTypeEPUB,
			SizeBytes: 42, ModifiedAt: dupT0, DRMProtected: true})
	fallback := e.add(t, e.lib, domain.BookMetadata{Title: "Fallback"}, []string{"A"},
		dupLoose("fallback.pdf", domain.FileTypePDF, 1000),
		dupLoose("fallback.epub", domain.FileTypeEPUB, 20))
	noFile := e.add(t, e.lib, domain.BookMetadata{Title: "No File"}, []string{"A"},
		dupLoose("nofile.epub", domain.FileTypeEPUB, 5))

	e.exec(t, `UPDATE book_files SET missing = true WHERE file_sub_path = 'fallback.pdf'`)
	e.exec(t, `UPDATE book_files SET missing = true WHERE book_id = $1`, noFile)

	got, prio := e.rows(t)
	if !slices.Equal(prio, []string{"PDF", "EPUB"}) {
		t.Errorf("format priority = %v, want [PDF EPUB]", prio)
	}

	check := func(name string, id int64, ft string, size int64, inArchive, isDRM bool) {
		t.Helper()
		r, ok := got[id]
		if !ok {
			t.Errorf("%s: row missing", name)
			return
		}
		if r.FileType != ft || r.PrimarySize != size || r.InArchive != inArchive || r.DRM != isDRM {
			t.Errorf("%s: primary = {type %q size %d inArchive %v drm %v}, want {%q %d %v %v}",
				name, r.FileType, r.PrimarySize, r.InArchive, r.DRM, ft, size, inArchive, isDRM)
		}
	}
	check("priority picks PDF over larger EPUB and FB2 entry", multi, "PDF", 7, false, false)
	check("zip entry is archive-resident", inZip, "FB2", 555, true, false)
	check("DRM flag follows the primary file", drm, "EPUB", 42, false, true)
	check("missing preferred file is skipped", fallback, "EPUB", 20, false, false)
	// A2: no present file -> empty type, ranks last in SuggestKeeper.
	check("no present file", noFile, "", 0, false, false)
}

func TestDuplicateRowsCompleteness(t *testing.T) {
	e := newDupReadEnv(t, domain.FileTypeEPUB)
	f := func(n string) postgres.NewFile { return dupLoose(n+".epub", domain.FileTypeEPUB, 1) }
	str := func(s string) *string { return &s }
	pub := time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC)
	pages := int32(321)

	empty := e.add(t, e.lib, domain.BookMetadata{Title: "Empty"}, []string{"A"}, f("empty"))
	full := e.add(t, e.lib, domain.BookMetadata{
		Title: "Full", Description: str("d"), Publisher: str("p"), PublishedDate: &pub,
		SeriesName: str("s"), ISBN13: str("9780306406157"), Language: str("en"), PageCount: &pages,
	}, []string{"A"}, f("full"))
	coverOnly := e.add(t, e.lib, domain.BookMetadata{Title: "CoverOnly"}, []string{"A"}, f("coveronly"))
	isbn10 := e.add(t, e.lib, domain.BookMetadata{Title: "Isbn10", ISBN10: str("0306406152")}, []string{"A"}, f("isbn10"))
	stamp := e.add(t, e.lib, domain.BookMetadata{Title: "StampOnly"}, []string{"A"}, f("stamp"))

	e.exec(t, `INSERT INTO book_covers (book_id, cover_hash) VALUES ($1,'h'), ($2,'h')`, full, coverOnly)
	// A3: the cover counts through a book_covers row, not through cover_updated_at.
	e.exec(t, `UPDATE book_metadata SET cover_updated_at = now() WHERE book_id = $1`, stamp)

	got, _ := e.rows(t)
	for _, tc := range []struct {
		name string
		id   int64
		want int
	}{
		{"nothing filled", empty, 0},
		{"all eight fields (cover row, description, ISBN, publisher, date, series, language, pages)", full, 8},
		{"cover row only", coverOnly, 1},
		{"ISBN-10 alone counts as the ISBN field", isbn10, 1},
		{"cover_updated_at without a book_covers row does not count (A3)", stamp, 0},
	} {
		r, ok := got[tc.id]
		if !ok {
			t.Errorf("%s: row missing", tc.name)
			continue
		}
		if r.Completeness != tc.want {
			t.Errorf("%s: Completeness = %d, want %d", tc.name, r.Completeness, tc.want)
		}
	}
}

func TestDuplicateRowsMetadataFields(t *testing.T) {
	e := newDupReadEnv(t, domain.FileTypeEPUB)
	str := func(s string) *string { return &s }
	num := 2.0
	id := e.add(t, e.lib, domain.BookMetadata{
		Title: "Series Book", ISBN13: str("9780306406157"), ISBN10: str("0306406152"),
		Language: str("ru"), SeriesName: str("Saga"), SeriesNumber: &num,
	}, []string{"A"}, dupLoose("sb.epub", domain.FileTypeEPUB, 1))
	bare := e.add(t, e.lib, domain.BookMetadata{Title: "Bare"}, []string{"A"}, dupLoose("bare.epub", domain.FileTypeEPUB, 1))

	got, _ := e.rows(t)
	r := got[id]
	if r.Title != "Series Book" || r.ISBN13 != "9780306406157" || r.ISBN10 != "0306406152" ||
		r.Language != "ru" || r.SeriesNumber == "" || r.AddedAt.IsZero() {
		t.Errorf("row = %+v, want title, both ISBNs, language, a series number and added_at filled", r)
	}
	if b := got[bare]; b.ISBN13 != "" || b.ISBN10 != "" || b.Language != "" || b.SeriesNumber != "" {
		t.Errorf("unset metadata must be empty strings, got %+v", b)
	}
}

func TestDismissals(t *testing.T) {
	e := newDupReadEnv(t, domain.FileTypeEPUB)
	other, err := postgres.NewLibraryStore(e.pool).Create(e.ctx, postgres.CreateLibraryParams{
		Name: "other", Paths: []string{"/other"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(lib int64, n string) int64 {
		return e.add(t, lib, domain.BookMetadata{Title: n}, []string{"A"}, dupLoose(n+".epub", domain.FileTypeEPUB, 1))
	}
	a, b, c := mk(e.lib, "a"), mk(e.lib, "b"), mk(e.lib, "c")
	x, y := mk(other, "x"), mk(other, "y")
	for _, p := range [][3]int64{{e.lib, a, b}, {e.lib, b, c}, {other, x, y}} {
		e.exec(t, `INSERT INTO book_duplicate_dismissals (book_a, book_b, library_id) VALUES ($1,$2,$3)`, p[1], p[2], p[0])
	}

	got, err := e.books.Dismissals(e.ctx, e.lib)
	if err != nil {
		t.Fatalf("Dismissals: %v", err)
	}
	want := map[[2]int64]struct{}{{a, b}: {}, {b, c}: {}}
	if len(got) != len(want) {
		t.Fatalf("Dismissals = %v, want exactly %v (own library only)", got, want)
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("pair %v missing from %v", k, got)
		}
	}

	empty, err := e.books.Dismissals(e.ctx, other+1000)
	if err != nil || len(empty) != 0 {
		t.Errorf("Dismissals of a library with none = %v, %v; want empty and no error", empty, err)
	}
}
