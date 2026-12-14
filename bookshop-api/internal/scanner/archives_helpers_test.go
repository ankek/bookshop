package scanner

// Shared fixtures for the archive scan tests (T012). Everything is synthetic:
// zips are built in memory with archivetest.Build, EPUBs are generated here,
// and the DRM bodies are the repository's own tiny format fixtures. Nothing
// from example-docker/library is ever read.

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// archiveFixture is a Scanner wired for archive scanning against the real
// Postgres store: the library store doubles as the ArchiveRepo.
type archiveFixture struct {
	s       *Scanner
	lib     *domain.Library
	root    string
	dataDir string
	pool    *pgxpool.Pool
	libs    *postgres.LibraryStore
	books   *postgres.BookStore
}

type archiveOpts struct {
	mode     domain.OrganizationMode
	allowed  []domain.FileType
	priority []domain.FileType
	off      bool // scanArchives false (default is on)
	registry *format.Registry
}

func newArchiveFixture(t *testing.T, o archiveOpts) *archiveFixture {
	t.Helper()

	pool := postgres.TestPool(t)

	base := t.TempDir()
	root := filepath.Join(base, "library")
	imp := filepath.Join(base, "import")
	dataDir := filepath.Join(base, "data")
	for _, d := range []string{root, imp, filepath.Join(dataDir, "tmp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := pathx.New(root, imp, false)
	if err != nil {
		t.Fatal(err)
	}

	if o.mode == "" {
		o.mode = domain.ModeAutoDetect
	}
	if o.allowed == nil {
		o.allowed = []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF, domain.FileTypeCBX}
	}
	if o.priority == nil {
		o.priority = []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF}
	}
	if o.registry == nil {
		o.registry = format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{})
	}

	libs := postgres.NewLibraryStore(pool)
	on := !o.off
	id, err := libs.Create(context.Background(), postgres.CreateLibraryParams{
		Name:             "Zipped",
		Paths:            []string{"."},
		OrganizationMode: o.mode,
		AllowedFormats:   o.allowed,
		FormatPriority:   o.priority,
		ScanArchives:     &on,
	})
	if err != nil {
		t.Fatal(err)
	}
	lib, err := libs.ByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	covers, err := cover.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}

	books := postgres.NewBookStore(pool)
	s := &Scanner{
		Paths:      resolver,
		Books:      books,
		Extractors: o.registry,
		Covers:     covers,
		Archives:   libs,
		Opener: &archive.Opener{
			Paths:   resolver,
			TempDir: filepath.Join(dataDir, "tmp"),
			Limits:  archive.DefaultLimits(),
		},
		TempDir: filepath.Join(dataDir, "tmp"),
	}
	return &archiveFixture{s: s, lib: lib, root: root, dataDir: dataDir, pool: pool, libs: libs, books: books}
}

func (fx *archiveFixture) scan(t *testing.T, progress Progress) Result {
	t.Helper()
	res, err := fx.s.Scan(context.Background(), fx.lib, progress)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return res
}

// put writes bytes under the library root.
func (fx *archiveFixture) put(t *testing.T, rel string, b []byte) string {
	t.Helper()
	full := filepath.Join(fx.root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

// fileRow is one book_files row as the scan left it.
type fileRow struct {
	BookID  int64
	SubPath string
	Entry   *string
	Size    int64
	Hash    string
	Name    string
	Type    string
	ModUnix int64
	Missing bool
	DRM     bool
	Deleted bool
}

func (r fileRow) key() string {
	if r.Entry == nil {
		return r.SubPath
	}
	return r.SubPath + "!" + *r.Entry
}

func (fx *archiveFixture) fileRows(t *testing.T) []fileRow {
	t.Helper()
	rows, err := fx.pool.Query(context.Background(),
		`SELECT bf.book_id, bf.file_sub_path, bf.archive_entry, bf.size_bytes, bf.file_hash, bf.file_name,
		        bf.file_type, floor(extract(epoch FROM bf.modified_at))::bigint, bf.missing, bf.drm_protected, b.deleted
		   FROM book_files bf JOIN books b ON b.id = bf.book_id
		  ORDER BY bf.file_sub_path, COALESCE(bf.archive_entry, '')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []fileRow
	for rows.Next() {
		var r fileRow
		if err := rows.Scan(&r.BookID, &r.SubPath, &r.Entry, &r.Size, &r.Hash, &r.Name, &r.Type, &r.ModUnix, &r.Missing, &r.DRM, &r.Deleted); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func entryRows(rows []fileRow) []fileRow {
	var out []fileRow
	for _, r := range rows {
		if r.Entry != nil {
			out = append(out, r)
		}
	}
	return out
}

// bookGroups returns one string per visible book: its file keys sorted and
// joined with "|". A loose file is its sub-path, an entry is "zip!entry".
func (fx *archiveFixture) bookGroups(t *testing.T) []string {
	t.Helper()
	byBook := map[int64][]string{}
	for _, r := range fx.fileRows(t) {
		if r.Deleted {
			continue
		}
		byBook[r.BookID] = append(byBook[r.BookID], r.key())
	}
	out := make([]string, 0, len(byBook))
	for _, keys := range byBook {
		sort.Strings(keys)
		out = append(out, strings.Join(keys, "|"))
	}
	sort.Strings(out)
	return out
}

// titlesByFile maps file_name to the book title.
func (fx *archiveFixture) titlesByFile(t *testing.T) map[string]string {
	t.Helper()
	rows, err := fx.pool.Query(context.Background(),
		`SELECT bf.file_name, m.title FROM book_files bf JOIN book_metadata m ON m.book_id = bf.book_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, title string
		if err := rows.Scan(&n, &title); err != nil {
			t.Fatal(err)
		}
		out[n] = title
	}
	return out
}

func (fx *archiveFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := fx.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (fx *archiveFixture) archiveRows(t *testing.T) map[string]domain.Archive {
	t.Helper()
	m, err := fx.libs.ArchivesFor(context.Background(), fx.lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	for i := range g {
		if g[i] != w[i] {
			return false
		}
	}
	return true
}

func crcHash(b []byte) string { return fmt.Sprintf("crc32:%08x", crc32.ChecksumIEEE(b)) }

// jpegBytes is a tiny real JPEG (the stored cover must be an image).
func jpegBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			img.Set(x, y, color.RGBA{R: uint8(x * 30), G: uint8(y * 30), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// epubWith builds a real EPUB with an embedded title. withCover adds an
// EPUB 3 cover-image item; pad appends that many bytes of an extra stored
// member so the file exceeds a size cap while staying a valid EPUB.
func epubWith(t *testing.T, title string, withCover bool, pad int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, body []byte) {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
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
	manifest := ""
	if withCover {
		manifest = `<item id="cover-img" href="cover.jpg" media-type="image/jpeg" properties="cover-image"/>`
	}
	add("content.opf", []byte(`<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
    <dc:creator>Frank Herbert</dc:creator>
    <dc:language>en</dc:language>
  </metadata>
  <manifest>`+manifest+`</manifest>
</package>`))
	if withCover {
		add("cover.jpg", jpegBytes(t))
	}
	if pad > 0 {
		add("padding.bin", bytes.Repeat([]byte{0x5a}, pad))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pdfBytes is a syntactically minimal PDF; extraction of it is not under test.
func pdfBytes() []byte {
	return []byte("%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n")
}

// pdfStub is a PDF extractor with a fixed title, used to observe which file
// of a group supplies the book's metadata (format priority).
type pdfStub struct{ title string }

func (pdfStub) FileType() domain.FileType { return domain.FileTypePDF }
func (p pdfStub) Extract(context.Context, io.ReaderAt, int64) (format.Metadata, error) {
	return format.Metadata{Title: p.title}, nil
}
func (pdfStub) Cover(context.Context, io.ReaderAt, int64) (format.Cover, error) {
	return format.Cover{}, format.ErrNoMetadata
}

// treeSnapshot records every file under dir (relative path -> size and mtime)
// so a test can prove a scan wrote nothing new.
func treeSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[rel] = fmt.Sprintf("%d@%d", info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return out
}
