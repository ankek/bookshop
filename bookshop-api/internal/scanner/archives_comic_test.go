package scanner

// T029 (red until T030): image-only zips as comics and the COMIC <-> CONTAINER
// kind flip (FR-010, FR-013, SC-001; A2, A8, A11, A13, A26, A28). Real
// Postgres, synthetic zips built in memory with archivetest.Build, JPEG pages
// that really decode. A COMIC zip is ONE loose CBX book: archive_entry NULL,
// file_sub_path the zip, size and mtime the zip's, read by the CBX extractor.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const comicInfoXML = `<?xml version="1.0"?>
<ComicInfo>
  <Title>Galactus Zine</Title>
  <Series>Zine Series</Series>
  <Writer>Stan Lee</Writer>
</ComicInfo>`

var comicZipMtime = time.Date(2022, 5, 6, 7, 8, 10, 0, time.UTC)

// comicPages returns n JPEG page specs (page01.jpg ...).
func comicPages(t *testing.T, n int) []archivetest.Spec {
	t.Helper()
	body := jpegBytes(t)
	out := make([]archivetest.Spec, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, archivetest.Spec{
			Name:   "page" + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ".jpg",
			Body:   body,
			Method: archivetest.Store,
		})
	}
	return out
}

// putComicZip writes the zip with a fixed mtime and returns its bytes.
func (fx *archiveFixture) putComicZip(t *testing.T, sub string, mtime time.Time, specs ...archivetest.Spec) []byte {
	t.Helper()
	b := archivetest.Build(specs...)
	full := fx.put(t, sub, b)
	if err := os.Chtimes(full, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return b
}

// visibleRows are the rows that are present and whose book is not hidden.
func visibleRows(rows []fileRow) []fileRow {
	var out []fileRow
	for _, r := range rows {
		if !r.Missing && !r.Deleted {
			out = append(out, r)
		}
	}
	return out
}

// requireArchiveKind fails unless the archive row exists with the kind.
func (fx *archiveFixture) requireArchiveKind(t *testing.T, sub string, want domain.ArchiveKind) {
	t.Helper()
	a, ok := fx.rawArchive(t, sub)
	if !ok {
		t.Errorf("no library_archives row for %s, want kind %s", sub, want)
		return
	}
	if a.Kind != string(want) {
		t.Errorf("archive %s kind = %s, want %s", sub, a.Kind, want)
	}
	if a.Status != "OK" {
		t.Errorf("archive %s status = %s, want OK", sub, a.Status)
	}
}

func TestArchiveComicClassification(t *testing.T) {
	const sub = "comics/Zine.zip"
	ctx := context.Background()

	t.Run("three-jpegs-and-comicinfo-is-one-loose-cbx-book", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{})
		specs := append(comicPages(t, 3), archivetest.Spec{Name: "ComicInfo.xml", Body: []byte(comicInfoXML)})
		zipBytes := fx.putComicZip(t, sub, comicZipMtime, specs...)

		fx.scan(t, nil)

		rows := fx.fileRows(t)
		if len(rows) != 1 {
			t.Fatalf("book_files rows = %d, want exactly 1 loose CBX row: %+v", len(rows), rows)
		}
		r := rows[0]
		if r.Entry != nil {
			t.Errorf("archive_entry = %q, want NULL (a comic zip is a loose file)", *r.Entry)
		}
		if r.SubPath != sub {
			t.Errorf("file_sub_path = %q, want the zip %q", r.SubPath, sub)
		}
		if r.Type != "CBX" {
			t.Errorf("file_type = %q, want CBX", r.Type)
		}
		if r.Size != int64(len(zipBytes)) {
			t.Errorf("size_bytes = %d, want the zip's %d", r.Size, len(zipBytes))
		}
		if r.ModUnix != comicZipMtime.Unix() {
			t.Errorf("modified_at = %d, want the zip's mtime %d", r.ModUnix, comicZipMtime.Unix())
		}
		if r.Name != "Zine.zip" {
			t.Errorf("file_name = %q, want Zine.zip", r.Name)
		}
		if r.Missing || r.Deleted {
			t.Errorf("row missing=%v deleted=%v, want a live book", r.Missing, r.Deleted)
		}
		fx.requireArchiveKind(t, sub, domain.ArchiveKindComic)

		// Read by the CBX extractor: title from ComicInfo, pages = images, cover.
		if got := fx.titlesByFile(t)["Zine.zip"]; got != "Galactus Zine" {
			t.Errorf("title = %q, want %q (ComicInfo.xml read by the CBX extractor)", got, "Galactus Zine")
		}
		if n := fx.count(t, `SELECT COALESCE(max(m.page_count), 0) FROM book_metadata m
		                      JOIN book_files bf ON bf.book_id = m.book_id WHERE bf.file_name = 'Zine.zip'`); n != 3 {
			t.Errorf("page_count = %d, want 3 (the JPEGs)", n)
		}
		if n := fx.count(t, `SELECT count(*) FROM book_covers`); n != 1 {
			t.Errorf("book_covers rows = %d, want 1 (first page)", n)
		}

		// A28: the health count includes COMIC zips.
		h, err := fx.libs.ArchiveHealth(ctx, fx.lib.ID)
		if err != nil {
			t.Fatal(err)
		}
		if h.Count != 1 {
			t.Errorf("ArchiveHealth.Count = %d, want 1 (the COMIC zip counts)", h.Count)
		}
		if h.Unreadable != 0 {
			t.Errorf("ArchiveHealth.Unreadable = %d, want 0", h.Unreadable)
		}
	})

	t.Run("one-jpeg-is-nothing", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{})
		fx.putComicZip(t, sub, comicZipMtime, comicPages(t, 1)...)

		fx.scan(t, nil)

		if rows := fx.fileRows(t); len(rows) != 0 {
			t.Errorf("book_files rows = %+v, want none for a one-image zip", rows)
		}
		a, ok := fx.rawArchive(t, sub)
		if !ok {
			t.Fatalf("no archive row: a one-image zip is recorded EMPTY")
		}
		if a.Kind == "COMIC" {
			// The schema stores an EMPTY zip under CONTAINER with no entries.
			t.Errorf("kind = COMIC for a one-image zip, want the EMPTY record")
		}
		if a.Entries != 0 {
			t.Errorf("entry_count = %d, want 0", a.Entries)
		}
	})

	t.Run("three-jpegs-and-an-epub-is-one-epub-entry-book", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{})
		specs := append(comicPages(t, 3), archivetest.Spec{Name: "Book.epub", Body: epubWith(t, "Inner Book", false, 0)})
		fx.putComicZip(t, sub, comicZipMtime, specs...)

		fx.scan(t, nil)

		if got, want := fx.bookGroups(t), []string{sub + "!Book.epub"}; !sameStrings(got, want) {
			t.Errorf("books = %v, want %v (the images are ignored, no CBX row)", got, want)
		}
		if n := len(entryRows(fx.fileRows(t))); n != 1 {
			t.Errorf("entry rows = %d, want 1", n)
		}
		fx.requireArchiveKind(t, sub, domain.ArchiveKindContainer)
	})

	t.Run("cbx-not-allowed-is-nothing", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{
			allowed:  []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF},
			priority: []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF},
		})
		fx.putComicZip(t, sub, comicZipMtime, comicPages(t, 3)...)

		fx.scan(t, nil)

		if rows := fx.fileRows(t); len(rows) != 0 {
			t.Errorf("book_files rows = %+v, want none when CBX is not allowed", rows)
		}
		if a, ok := fx.rawArchive(t, sub); ok && a.Kind == "COMIC" {
			t.Errorf("archive kind = COMIC with CBX not allowed")
		}
	})

	t.Run("scan-archives-off-is-nothing", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{off: true})
		fx.putComicZip(t, sub, comicZipMtime, comicPages(t, 3)...)

		fx.scan(t, nil)

		if rows := fx.fileRows(t); len(rows) != 0 {
			t.Errorf("book_files rows = %+v, want none with scanArchives off", rows)
		}
		if n := fx.count(t, `SELECT count(*) FROM library_archives`); n != 0 {
			t.Errorf("library_archives rows = %d, want 0 with scanArchives off", n)
		}
	})
}

func TestArchiveKindFlip(t *testing.T) {
	const sub = "flip.zip"
	t0 := comicZipMtime
	pages := func(t *testing.T) []archivetest.Spec { return comicPages(t, 3) }

	t.Run("comic-container-comic", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{})
		fx.putComicZip(t, sub, t0, pages(t)...)
		fx.scan(t, nil)

		vis := visibleRows(fx.fileRows(t))
		if len(vis) != 1 || vis[0].Entry != nil || vis[0].SubPath != sub {
			t.Fatalf("after the image-only scan: visible rows = %+v, want one loose CBX row for %s", vis, sub)
		}
		fx.requireArchiveKind(t, sub, domain.ArchiveKindComic)
		comicBook := vis[0].BookID

		// The zip gains a book entry: COMIC -> CONTAINER.
		fx.putComicZip(t, sub, t0.Add(time.Hour),
			append(pages(t), archivetest.Spec{Name: "Book.epub", Body: epubWith(t, "Gained", false, 0)})...)
		fx.scan(t, nil)

		rows := fx.fileRows(t)
		var loose *fileRow
		for i := range rows {
			if rows[i].Entry == nil && rows[i].SubPath == sub {
				loose = &rows[i]
			}
		}
		if loose == nil {
			t.Fatalf("the loose CBX row vanished; it must stay as a missing row: %+v", rows)
		}
		if !loose.Missing {
			t.Errorf("loose CBX row is not marked missing after the zip became a CONTAINER (A8)")
		}
		if !loose.Deleted {
			t.Errorf("the comic book %d is not hidden after the flip (A8)", comicBook)
		}
		vis = visibleRows(rows)
		if len(vis) != 1 || vis[0].Entry == nil || *vis[0].Entry != "Book.epub" {
			t.Errorf("visible rows after COMIC -> CONTAINER = %+v, want only the Book.epub entry", vis)
		}
		fx.requireArchiveKind(t, sub, domain.ArchiveKindContainer)

		// The zip loses it again: CONTAINER -> COMIC.
		fx.putComicZip(t, sub, t0.Add(2*time.Hour), pages(t)...)
		fx.scan(t, nil)

		rows = fx.fileRows(t)
		for _, r := range rows {
			if r.Entry != nil && (!r.Missing || !r.Deleted) {
				t.Errorf("entry row %s missing=%v deleted=%v after CONTAINER -> COMIC, want missing and hidden (A8)",
					r.key(), r.Missing, r.Deleted)
			}
		}
		vis = visibleRows(rows)
		if len(vis) != 1 || vis[0].Entry != nil || vis[0].SubPath != sub {
			t.Errorf("visible rows after CONTAINER -> COMIC = %+v, want one loose CBX row", vis)
		}
		fx.requireArchiveKind(t, sub, domain.ArchiveKindComic)
	})

	t.Run("cbx-toggled-out-and-back", func(t *testing.T) {
		ctx := context.Background()
		fx := newArchiveFixture(t, archiveOpts{})
		fx.putComicZip(t, sub, t0, pages(t)...)
		fx.scan(t, nil)
		if vis := visibleRows(fx.fileRows(t)); len(vis) != 1 {
			t.Fatalf("precondition: want the comic visible after the first scan, got %+v", vis)
		}
		sigBefore, _ := fx.rawArchive(t, sub)

		setAllowed := func(allowed ...domain.FileType) {
			t.Helper()
			if err := fx.libs.Update(ctx, fx.lib.ID, postgres.UpdateLibraryParams{AllowedFormats: allowed}); err != nil {
				t.Fatal(err)
			}
			lib, err := fx.libs.ByID(ctx, fx.lib.ID)
			if err != nil {
				t.Fatal(err)
			}
			fx.lib = lib
		}

		// The zip itself is untouched (size and mtime equal); only the
		// allowed formats, hence the index signature, change (A2).
		setAllowed(domain.FileTypeEPUB, domain.FileTypePDF)
		fx.scan(t, nil)

		if vis := visibleRows(fx.fileRows(t)); len(vis) != 0 {
			t.Errorf("after CBX left allowedFormats the comic is still visible: %+v", vis)
		}
		if a, ok := fx.rawArchive(t, sub); ok {
			if a.Kind == "COMIC" {
				t.Errorf("archive kind = COMIC with CBX not allowed")
			}
			if a.Sig == sigBefore.Sig {
				t.Errorf("index signature unchanged (%s) after allowedFormats changed", a.Sig)
			}
		}

		setAllowed(domain.FileTypeEPUB, domain.FileTypePDF, domain.FileTypeCBX)
		fx.scan(t, nil)

		vis := visibleRows(fx.fileRows(t))
		if len(vis) != 1 || vis[0].Entry != nil || vis[0].SubPath != sub {
			t.Errorf("after CBX returned the comic is back as %+v, want one loose CBX row", vis)
		}
		fx.requireArchiveKind(t, sub, domain.ArchiveKindComic)
	})
}
