package scanner

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func newFixture(t *testing.T) (*Scanner, *domain.Library, string, *postgres.BookStore) {
	t.Helper()

	pool := postgres.TestPool(t)

	base := t.TempDir()
	root := filepath.Join(base, "library")
	imp := filepath.Join(base, "import")
	for _, d := range []string{root, imp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	resolver, err := pathx.New(root, imp, false)
	if err != nil {
		t.Fatal(err)
	}

	libraries := postgres.NewLibraryStore(pool)
	id, err := libraries.Create(context.Background(), postgres.CreateLibraryParams{
		Name:             "Fiction",
		Paths:            []string{"."},
		OrganizationMode: domain.ModeAutoDetect,
		AllowedFormats:   []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF, domain.FileTypeCBX},
		FormatPriority:   []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF},
	})
	if err != nil {
		t.Fatal(err)
	}

	lib, err := libraries.ByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}

	books := postgres.NewBookStore(pool)
	s := &Scanner{
		Paths:      resolver,
		Books:      books,
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}),
	}
	return s, lib, root, books
}

// writeEPUB puts a real EPUB on disk so the scanner exercises the actual
// extractor rather than a stub.
func writeEPUB(t *testing.T, root, relPath, title string) {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	add("mimetype", "application/epub+zip")
	add("META-INF/container.xml", `<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`)
	add("content.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
    <dc:creator>Frank Herbert</dc:creator>
    <dc:language>en</dc:language>
  </metadata>
  <manifest/>
</package>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	full := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, root, relPath, contents string) {
	t.Helper()
	full := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanCreatesBooksAndReadsEmbeddedMetadata(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeEPUB(t, root, "fiction/Messiah.epub", "Dune Messiah")
	// Not a book file: must be ignored, not counted, not turned into a book.
	writeFile(t, root, "fiction/cover.jpg", "not a book")
	writeFile(t, root, "fiction/notes.txt", "not a book")

	result, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}

	if result.FilesFound != 2 {
		t.Errorf("filesFound = %d, want 2 (non-book files must be skipped)", result.FilesFound)
	}
	if result.BooksCreated != 2 {
		t.Errorf("booksCreated = %d, want 2", result.BooksCreated)
	}
}

// The headline M1 criterion: the same title as EPUB and PDF appears once, with
// both files listed (input.md §2B).
func TestScanGroupsMultiFormatIntoOneBook(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeFile(t, root, "fiction/Dune.pdf", "%PDF-1.4 fake")

	result, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}

	if result.BooksCreated != 1 {
		t.Fatalf("booksCreated = %d, want 1 — EPUB and PDF are one book", result.BooksCreated)
	}
	if result.FilesFound != 2 {
		t.Errorf("filesFound = %d, want 2", result.FilesFound)
	}
}

// THE GUARD. This is the single most important safety property in M1.
// Unplugging the disk and rescanning must destroy no data (input.md §2B).
func TestRescanWithZeroFilesAbortsAndChangesNothing(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeEPUB(t, root, "fiction/Messiah.epub", "Dune Messiah")

	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}

	before, err := books.ExistingFiles(ctx, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 2 {
		t.Fatalf("setup: expected 2 files, got %d", len(before))
	}

	// Simulate the disk vanishing: the folder is still there (the mount point
	// exists) but every file is gone. This is exactly what an unmounted NAS
	// looks like.
	if err := os.RemoveAll(filepath.Join(root, "fiction")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "fiction"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err = s.Scan(ctx, lib, nil)
	if !errors.Is(err, ErrLibraryUnreachable) {
		t.Fatalf("want ErrLibraryUnreachable, got %v", err)
	}

	after, err := books.ExistingFiles(ctx, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("the guard let the scan delete data: %d files before, %d after",
			len(before), len(after))
	}
	for path, f := range after {
		if f.Deleted {
			t.Errorf("book for %s was soft-deleted despite the guard", path)
		}
	}
}

// An empty library that has never held books is legitimate and must scan
// cleanly — the guard keys on "books exist but no files were found", not on
// emptiness alone.
func TestScanOfGenuinelyEmptyLibrarySucceeds(t *testing.T) {
	s, lib, _, _ := newFixture(t)

	result, err := s.Scan(context.Background(), lib, nil)
	if err != nil {
		t.Fatalf("an empty library must scan cleanly, got %v", err)
	}
	if result.BooksCreated != 0 || result.FilesFound != 0 {
		t.Errorf("unexpected result %+v", result)
	}
}

// Rescanning reconciles rather than rebuilds: unchanged books are untouched.
func TestRescanIsIdempotent(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")

	first, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.BooksCreated != 1 {
		t.Fatalf("first scan created %d books, want 1", first.BooksCreated)
	}

	second, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.BooksCreated != 0 {
		t.Errorf("rescan created %d books, want 0 — it must reconcile, not rebuild", second.BooksCreated)
	}
	if second.BooksRemoved != 0 {
		t.Errorf("rescan removed %d books, want 0", second.BooksRemoved)
	}
}

// A new file next to an existing book attaches to it rather than becoming a
// duplicate (input.md §2B).
func TestRescanAttachesNewFileToExistingBook(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}

	writeFile(t, root, "fiction/Dune.pdf", "%PDF-1.4 fake")

	result, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.BooksCreated != 0 {
		t.Errorf("booksCreated = %d, want 0 — the PDF must attach, not duplicate", result.BooksCreated)
	}
	if result.FilesAttached != 1 {
		t.Errorf("filesAttached = %d, want 1", result.FilesAttached)
	}
}

// A book whose file vanishes is hidden and retained; when the file comes back
// the book is restored with its history rather than recreated.
func TestVanishedBookIsSoftDeletedThenRestored(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeEPUB(t, root, "fiction/Messiah.epub", "Dune Messiah")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}

	before, err := books.ExistingFiles(ctx, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	duneBookID := before[domain.FileKey{SubPath: "fiction/Dune.epub"}].BookID

	// One file vanishes. The other remains, so the library is not unreachable
	// and the guard correctly does not fire.
	if err := os.Remove(filepath.Join(root, "fiction/Dune.epub")); err != nil {
		t.Fatal(err)
	}

	result, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.BooksRemoved != 1 {
		t.Fatalf("booksRemoved = %d, want 1", result.BooksRemoved)
	}

	// The file comes back.
	writeEPUB(t, root, "fiction/Dune.epub", "Dune")

	result, err = s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.BooksRestored != 1 {
		t.Errorf("booksRestored = %d, want 1", result.BooksRestored)
	}
	if result.BooksCreated != 0 {
		t.Errorf("booksCreated = %d, want 0 — the book must be restored, not recreated", result.BooksCreated)
	}

	after, err := books.ExistingFiles(ctx, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := after[domain.FileKey{SubPath: "fiction/Dune.epub"}].BookID; got != duneBookID {
		t.Errorf("restored book has id %d, want the original %d — history was lost", got, duneBookID)
	}
}

// A book that loses one format but keeps another stays visible.
func TestBookWithRemainingFileStaysVisible(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeFile(t, root, "fiction/Dune.pdf", "%PDF-1.4 fake")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(root, "fiction/Dune.pdf")); err != nil {
		t.Fatal(err)
	}

	result, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.FilesRemoved != 1 {
		t.Errorf("filesRemoved = %d, want 1", result.FilesRemoved)
	}
	if result.BooksRemoved != 0 {
		t.Errorf("booksRemoved = %d, want 0 — the book still has its EPUB", result.BooksRemoved)
	}
}

// Formats outside the library's allowed set are not turned into books.
func TestDisallowedFormatsAreSkipped(t *testing.T) {
	s, lib, root, _ := newFixture(t)

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeFile(t, root, "fiction/Dune.mobi", "fake mobi")

	result, err := s.Scan(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	// MOBI is recognized by the walker but not in allowedFormats, so it is
	// filtered before grouping.
	if result.BooksCreated != 1 {
		t.Errorf("booksCreated = %d, want 1", result.BooksCreated)
	}
}

// A cancelled scan stops promptly and leaves consistent state.
func TestScanRespectsCancellation(t *testing.T) {
	s, lib, root, _ := newFixture(t)

	for _, name := range []string{"a", "b", "c", "d", "e"} {
		writeEPUB(t, root, "fiction/"+name+".epub", name)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.Scan(ctx, lib, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

// Progress must reach the caller so the UI can show a live scan, and it counts
// FILES — the unit the client labels and api-structure.md §7.3 documents.
//
// The fixture deliberately groups: four files collapse into three books, so a
// count of groups and a count of files are different numbers. The previous
// fixture used three files that formed three books, which passed either way and
// let a four-file library report "Scanned 3 files" in the UI.
func TestScanReportsProgressInFiles(t *testing.T) {
	s, lib, root, _ := newFixture(t)

	writeEPUB(t, root, "fiction/a.epub", "a")
	writeEPUB(t, root, "fiction/b.epub", "b")
	// Same base name, two formats: one book, two files.
	writeEPUB(t, root, "fiction/c.epub", "c")
	writeFile(t, root, "fiction/c.pdf", "%PDF-1.4 fake")

	var calls int
	var lastProcessed, lastTotal int64
	_, err := s.Scan(context.Background(), lib, func(processed, total int64, current string) {
		calls++
		lastProcessed, lastTotal = processed, total
	})
	if err != nil {
		t.Fatal(err)
	}

	if calls == 0 {
		t.Fatal("progress was never reported")
	}
	if lastProcessed != lastTotal || lastTotal != 4 {
		t.Errorf("final progress = %d/%d, want 4/4 — four files in three books",
			lastProcessed, lastTotal)
	}
}

// recordingCovers stands in for the on-disk cover store so the test asserts
// what the scanner extracted without touching the filesystem twice.
type recordingCovers struct {
	stored map[int64][]byte
}

func (c *recordingCovers) Put(bookID int64, data []byte) (cover.Info, error) {
	if c.stored == nil {
		c.stored = map[int64][]byte{}
	}
	c.stored[bookID] = data
	return cover.Info{Hash: fmt.Sprintf("hash-%d", bookID), Width: 60, Height: 90}, nil
}

// writeEPUBWithCover embeds a real PNG so the extractor is exercised rather
// than stubbed.
func writeEPUBWithCover(t *testing.T, root, relPath, title string) {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 60, 90))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, body []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	add("mimetype", []byte("application/epub+zip"))
	add("META-INF/container.xml", []byte(`<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`))
	add("content.opf", []byte(`<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
  </metadata>
  <manifest>
    <item id="cover-image" href="cover.png" media-type="image/png" properties="cover-image"/>
  </manifest>
</package>`))
	add("cover.png", pngBuf.Bytes())
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	full := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanStoresEmbeddedCovers(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	covers := &recordingCovers{}
	s.Covers = covers

	writeEPUBWithCover(t, root, "fiction/Dune.epub", "Dune")

	result, err := s.Scan(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.CoversStored != 1 {
		t.Fatalf("coversStored = %d, want 1", result.CoversStored)
	}
	if len(covers.stored) != 1 {
		t.Fatalf("cover store holds %d entries, want 1", len(covers.stored))
	}
	for _, data := range covers.stored {
		if len(data) == 0 {
			t.Error("stored cover is empty")
		}
	}
}

// A cover is enrichment, not identity: a book whose cover cannot be read is
// still a book.
func TestBookWithNoCoverIsStillScanned(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	s.Covers = &recordingCovers{}

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")

	result, err := s.Scan(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.BooksCreated != 1 {
		t.Errorf("booksCreated = %d, want 1", result.BooksCreated)
	}
	if result.CoversStored != 0 {
		t.Errorf("coversStored = %d, want 0", result.CoversStored)
	}
}
