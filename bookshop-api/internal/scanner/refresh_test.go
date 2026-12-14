package scanner

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Red tests for the changed-file refresh (spec 002-scan-followups: FR-001..
// FR-012, FR-016, SC-001..SC-004, SC-007). A known file whose size or
// whole-second mtime differs from the index is re-processed by the shared
// reconcile path (Scan and ReconcileChanges).
//
// Decisions encoded here (assumptions A7, A10, A12-A14, A17, A18, A21):
//   - a changed file stores its new size/mtime even when extraction fails, and
//     is then not retried until it changes again (A10);
//   - ErrNoMetadata keeps old data silently and stores the DRM value of the
//     empty result (false); a genuine failure logs one WARN and keeps the old
//     DRM flag too (A14, A18);
//   - the push goes out only on a real difference (FR-009).

const rfBase int64 = 1_700_000_000 // base mtime of every fixture file

// ---- extractor wrapper -----------------------------------------------------

// rfCounting wraps an extractor, counts calls, and can be told to fail.
type rfCounting struct {
	inner format.Extractor
	mu    sync.Mutex
	nExt  int
	nCov  int
	err   error
}

func (c *rfCounting) FileType() domain.FileType { return c.inner.FileType() }

func (c *rfCounting) Extract(ctx context.Context, r io.ReaderAt, size int64) (format.Metadata, error) {
	c.mu.Lock()
	c.nExt++
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return format.Metadata{}, err
	}
	return c.inner.Extract(ctx, r, size)
}

func (c *rfCounting) Cover(ctx context.Context, r io.ReaderAt, size int64) (format.Cover, error) {
	c.mu.Lock()
	c.nCov++
	c.mu.Unlock()
	return c.inner.Cover(ctx, r, size)
}

func (c *rfCounting) failWith(err error) { c.mu.Lock(); c.err = err; c.mu.Unlock() }
func (c *rfCounting) extracts() int      { c.mu.Lock(); defer c.mu.Unlock(); return c.nExt }
func (c *rfCounting) covers() int        { c.mu.Lock(); defer c.mu.Unlock(); return c.nCov }

// rfCovers is a cover store whose hash follows the image bytes, so a changed
// image is a changed hash.
type rfCovers struct {
	mu   sync.Mutex
	puts int
}

func (c *rfCovers) Put(_ int64, data []byte) (cover.Info, error) {
	c.mu.Lock()
	c.puts++
	c.mu.Unlock()
	sum := sha256.Sum256(data)
	return cover.Info{Hash: hex.EncodeToString(sum[:8]), Width: 60, Height: 90}, nil
}

// ---- environment -----------------------------------------------------------

type rfEnv struct {
	s      *Scanner
	lib    *domain.Library
	root   string
	books  *postgres.BookStore
	ev     *recEvents
	covers *rfCovers
	epub   *rfCounting
	pdf    *rfCounting
	logs   *bytes.Buffer
}

func rfSetup(t *testing.T, withMOBI bool) *rfEnv {
	t.Helper()
	s, lib, root, books := newFixture(t)
	e := &rfEnv{
		s: s, lib: lib, root: root, books: books,
		ev: &recEvents{}, covers: &rfCovers{},
		epub: &rfCounting{inner: format.EPUB{}},
		pdf:  &rfCounting{inner: format.PDF{}},
	}
	exts := []format.Extractor{e.epub, e.pdf, format.CBZ{}}
	if withMOBI {
		exts = append(exts, format.MOBI{})
		lib.AllowedFormats = append(lib.AllowedFormats, domain.FileTypeMOBI)
	}
	s.Extractors = format.NewRegistry(exts...)
	s.Events = e.ev
	s.Covers = e.covers
	e.logs = captureAll(t)
	return e
}

func (e *rfEnv) scan(t *testing.T) Result {
	t.Helper()
	res, err := e.s.Scan(context.Background(), e.lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (e *rfEnv) reconcile(t *testing.T, subs ...string) Result {
	t.Helper()
	var ch []FileChange
	for _, s := range subs {
		ch = append(ch, FileChange{Kind: ChangeModified, SubPath: s})
	}
	res, err := e.s.ReconcileChanges(context.Background(), e.lib, ch)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (e *rfEnv) bookID(t *testing.T, sub string) int64 {
	t.Helper()
	ex, err := e.books.ExistingFiles(context.Background(), e.lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := ex[domain.FileKey{SubPath: sub}]
	if !ok {
		t.Fatalf("%s is not indexed", sub)
	}
	return f.BookID
}

// warnCount counts WARN records about failed extraction.
func (e *rfEnv) warnCount() int {
	n := 0
	for l := range strings.SplitSeq(e.logs.String(), "\n") {
		if strings.Contains(l, "level=WARN") && strings.Contains(l, "extraction failed") {
			n++
		}
	}
	return n
}

func (e *rfEnv) anyWarn() bool {
	return strings.Contains(e.logs.String(), "level=WARN")
}

// ---- fixtures --------------------------------------------------------------

type rfSpec struct {
	Title      string
	Authors    []string
	Categories []string
	Cover      uint8 // 0 = no cover, else the red component of the image
	DRM        bool  // adds META-INF/rights.xml (Adobe ADEPT marker)
	Pad        int   // uncompressed filler, to control the file size
}

// rfWriteEPUB writes a real EPUB and pins its mtime.
func rfWriteEPUB(t *testing.T, root, rel string, sp rfSpec, mtime int64) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, body []byte, method uint16) {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	add("mimetype", []byte("application/epub+zip"), zip.Store)
	add("META-INF/container.xml", []byte(`<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`), zip.Deflate)
	if sp.DRM {
		add("META-INF/rights.xml", []byte(`<rights/>`), zip.Deflate)
	}
	var md strings.Builder
	md.WriteString("<dc:title>" + sp.Title + "</dc:title>")
	for _, a := range sp.Authors {
		md.WriteString("<dc:creator>" + a + "</dc:creator>")
	}
	for _, c := range sp.Categories {
		md.WriteString("<dc:subject>" + c + "</dc:subject>")
	}
	manifest := ""
	if sp.Cover != 0 {
		manifest = `<item id="cover-image" href="cover.png" media-type="image/png" properties="cover-image"/>`
		img := image.NewRGBA(image.Rect(0, 0, 60, 90))
		img.Set(0, 0, color.RGBA{R: sp.Cover, A: 255})
		var pb bytes.Buffer
		if err := png.Encode(&pb, img); err != nil {
			t.Fatal(err)
		}
		add("cover.png", pb.Bytes(), zip.Store)
	}
	add("content.opf", []byte(`<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">`+md.String()+`</metadata>
  <manifest>`+manifest+`</manifest>
</package>`), zip.Deflate)
	if sp.Pad > 0 {
		add("pad.bin", bytes.Repeat([]byte{'x'}, sp.Pad), zip.Store)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	rfPut(t, root, rel, buf.Bytes(), mtime)
}

// rfPut writes bytes and pins the file's mtime to a whole second.
func rfPut(t *testing.T, root, rel string, b []byte, mtime int64) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, b, 0o644); err != nil {
		t.Fatal(err)
	}
	rfSetMtime(t, root, rel, mtime)
}

func rfSetMtime(t *testing.T, root, rel string, unix int64) {
	t.Helper()
	ts := time.Unix(unix, 0)
	if err := os.Chtimes(filepath.Join(root, rel), ts, ts); err != nil {
		t.Fatal(err)
	}
}

// rfStat returns the on-disk size and whole-second mtime.
func rfStat(t *testing.T, root, rel string) (int64, int64) {
	t.Helper()
	fi, err := os.Stat(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size(), fi.ModTime().Unix()
}

// ---- database view ---------------------------------------------------------

type rfFile struct {
	Size, ModUnix int64
	DRM, Missing  bool
}

type rfBookRow struct {
	Deleted    bool
	Title      string
	Authors    []string
	Categories []string
	CoverHash  string
	CoverAt    time.Time
	Files      map[string]rfFile
}

// rfLoad reads a book straight from the tables. It opens its own pool because
// postgres.TestPool truncates.
func rfLoad(t *testing.T, id int64) rfBookRow {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	var r rfBookRow
	var at *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT b.deleted, m.title, m.cover_updated_at
		   FROM books b JOIN book_metadata m ON m.book_id = b.id WHERE b.id = $1`, id).
		Scan(&r.Deleted, &r.Title, &at); err != nil {
		t.Fatal(err)
	}
	if at != nil {
		r.CoverAt = *at
	}
	names := func(q string) []string {
		rows, err := pool.Query(ctx, q, id)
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
		return out
	}
	r.Authors = names(`SELECT a.name FROM book_authors ba JOIN authors a ON a.id = ba.author_id
	                    WHERE ba.book_id = $1 ORDER BY ba.position`)
	r.Categories = names(`SELECT c.name FROM book_categories bc JOIN categories c ON c.id = bc.category_id
	                       WHERE bc.book_id = $1 ORDER BY c.name`)
	if h := names(`SELECT cover_hash FROM book_covers WHERE book_id = $1`); len(h) > 0 {
		r.CoverHash = h[0]
	}
	r.Files = map[string]rfFile{}
	rows, err := pool.Query(ctx,
		`SELECT file_sub_path, size_bytes, floor(extract(epoch FROM modified_at))::bigint, drm_protected, missing
		   FROM book_files WHERE book_id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var sub string
		var f rfFile
		if err := rows.Scan(&sub, &f.Size, &f.ModUnix, &f.DRM, &f.Missing); err != nil {
			t.Fatal(err)
		}
		r.Files[sub] = f
	}
	return r
}

func rfExec(t *testing.T, q string, args ...any) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, q, args...); err != nil {
		t.Fatal(err)
	}
}

func (e *rfEnv) wantNoPush(t *testing.T, added, updated int) {
	t.Helper()
	if len(e.ev.added) != added || len(e.ev.updated) != updated || len(e.ev.removed) != 0 {
		t.Errorf("events: added=%v updated=%v removed=%v, want %d adds / %d updates / 0 removes",
			e.ev.added, e.ev.updated, e.ev.removed, added, updated)
	}
}

func (e *rfEnv) wantOneUpdate(t *testing.T, id int64) {
	t.Helper()
	if len(e.ev.updated) != 1 || !slices.Equal(e.ev.updated[0], []int64{id}) {
		t.Errorf("updated events = %v, want exactly one BooksUpdated for [%d]", e.ev.updated, id)
	}
}

var (
	rfOld = rfSpec{Title: "Old Title", Authors: []string{"Old Author"}, Categories: []string{"OldCat"}, Cover: 200, Pad: 10}
	rfNew = rfSpec{Title: "New Title", Authors: []string{"New A", "New B"}, Categories: []string{"NewCat"}, Cover: 90, DRM: true, Pad: 500}
)

// ---- tests -----------------------------------------------------------------

// FR-002/003/004/005/009, SC-001: a changed primary file (size only, mtime
// kept) refreshes title, authors, categories, DRM and cover, stores the new
// stats and pushes exactly one BooksUpdated.
func TestRefreshChangedSizeRefreshesPrimary(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "fiction/Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "fiction/Dune.epub")
	before := rfLoad(t, id)
	if before.Title != "Old Title" || before.Files["fiction/Dune.epub"].DRM || before.CoverHash == "" {
		t.Fatalf("precondition: %+v", before)
	}

	rfWriteEPUB(t, e.root, "fiction/Dune.epub", rfNew, rfBase) // same mtime, bigger file
	e.scan(t)

	got := rfLoad(t, id)
	if got.Title != "New Title" {
		t.Errorf("title = %q, want New Title", got.Title)
	}
	if !slices.Equal(got.Authors, []string{"New A", "New B"}) {
		t.Errorf("authors = %v, want [New A New B]", got.Authors)
	}
	if !slices.Equal(got.Categories, []string{"NewCat"}) {
		t.Errorf("categories = %v, want [NewCat]", got.Categories)
	}
	f := got.Files["fiction/Dune.epub"]
	size, mtime := rfStat(t, e.root, "fiction/Dune.epub")
	if f.Size != size || f.ModUnix != mtime {
		t.Errorf("stored size/mtime = %d/%d, want %d/%d", f.Size, f.ModUnix, size, mtime)
	}
	if !f.DRM {
		t.Error("DRM flag not refreshed to true")
	}
	if got.CoverHash == "" || got.CoverHash == before.CoverHash {
		t.Errorf("cover hash = %q (was %q), want a new one", got.CoverHash, before.CoverHash)
	}
	if !got.CoverAt.After(before.CoverAt) {
		t.Errorf("cover_updated_at not bumped: %v -> %v", before.CoverAt, got.CoverAt)
	}
	e.wantNoPush(t, 1, 1)
	e.wantOneUpdate(t, id)
	if e.anyWarn() {
		t.Errorf("unexpected WARN:\n%s", e.logs.String())
	}
}

// FR-002: a changed mtime alone is a change too, and a cover-only difference
// is a real difference that pushes.
func TestRefreshCoverOnlyChangePushesOnce(t *testing.T) {
	e := rfSetup(t, false)
	spec := rfOld
	rfWriteEPUB(t, e.root, "Dune.epub", spec, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)

	spec.Cover = 77
	rfWriteEPUB(t, e.root, "Dune.epub", spec, rfBase+120)
	e.scan(t)

	got := rfLoad(t, id)
	if got.CoverHash == before.CoverHash {
		t.Error("cover hash unchanged after the cover image changed")
	}
	if got.Title != "Old Title" {
		t.Errorf("title = %q, want unchanged", got.Title)
	}
	e.wantNoPush(t, 1, 1)
	e.wantOneUpdate(t, id)
}

// FR-002/FR-009, SC-002: an mtime-only touch (identical content) refreshes the
// stored mtime and pushes nothing, and an identical cover is not rewritten.
func TestRefreshMtimeOnlyTouchStoresMtimeAndPushesNothing(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)
	extractsBefore := e.epub.extracts()

	rfSetMtime(t, e.root, "Dune.epub", rfBase+3600)
	e.scan(t)

	got := rfLoad(t, id)
	if f := got.Files["Dune.epub"]; f.ModUnix != rfBase+3600 {
		t.Errorf("stored mtime = %d, want %d", f.ModUnix, rfBase+3600)
	}
	if got.Title != before.Title || got.CoverHash != before.CoverHash {
		t.Errorf("content changed on a touch: %+v -> %+v", before, got)
	}
	if !got.CoverAt.Equal(before.CoverAt) {
		t.Errorf("cover_updated_at bumped by an identical cover: %v -> %v", before.CoverAt, got.CoverAt)
	}
	if e.epub.extracts() != extractsBefore+1 {
		t.Errorf("extract calls = %d, want %d (a touched file is re-extracted once)", e.epub.extracts(), extractsBefore+1)
	}
	e.wantNoPush(t, 1, 0)

	// The new mtime is now the baseline: the next scan does no work.
	extractsAfter := e.epub.extracts()
	e.scan(t)
	if e.epub.extracts() != extractsAfter {
		t.Error("file re-extracted again although the stored mtime was refreshed")
	}
}

// FR-007, SC-003: an extractor failure keeps old metadata, cover and DRM flag,
// stores the new size/mtime, logs one WARN and is not retried.
func TestRefreshExtractorFailureKeepsOldDataAndIsNotRetried(t *testing.T) {
	e := rfSetup(t, false)
	old := rfOld
	old.DRM = true
	rfWriteEPUB(t, e.root, "Dune.epub", old, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)
	if !before.Files["Dune.epub"].DRM {
		t.Fatal("precondition: DRM true")
	}

	e.epub.failWith(errors.New("boom: corrupt container"))
	rfWriteEPUB(t, e.root, "Dune.epub", rfSpec{Title: "Broken", Pad: 900}, rfBase+60)
	e.scan(t)

	got := rfLoad(t, id)
	if got.Title != "Old Title" || !slices.Equal(got.Authors, []string{"Old Author"}) ||
		!slices.Equal(got.Categories, []string{"OldCat"}) {
		t.Errorf("old metadata not kept: %+v", got)
	}
	if got.CoverHash != before.CoverHash {
		t.Errorf("cover hash = %q, want kept %q", got.CoverHash, before.CoverHash)
	}
	f := got.Files["Dune.epub"]
	size, mtime := rfStat(t, e.root, "Dune.epub")
	if f.Size != size || f.ModUnix != mtime {
		t.Errorf("stored size/mtime = %d/%d, want new %d/%d", f.Size, f.ModUnix, size, mtime)
	}
	if !f.DRM {
		t.Error("DRM flag changed on a failed extraction; A18 keeps the old flag")
	}
	if n := e.warnCount(); n != 1 {
		t.Errorf("extraction WARN count = %d, want 1:\n%s", n, e.logs.String())
	}
	e.wantNoPush(t, 1, 0)

	// Not retried on the next scan, and no second WARN.
	calls := e.epub.extracts()
	e.scan(t)
	if e.epub.extracts() != calls {
		t.Error("failed file was retried on the next scan")
	}
	if n := e.warnCount(); n != 1 {
		t.Errorf("WARN count after rescan = %d, want still 1", n)
	}
}

// A14: ErrNoMetadata means nothing extractable: old metadata and cover kept,
// stats stored, DRM taken from the empty result, no WARN.
func TestRefreshErrNoMetadataKeepsOldDataWithoutWarn(t *testing.T) {
	e := rfSetup(t, false)
	old := rfOld
	old.DRM = true
	rfWriteEPUB(t, e.root, "Dune.epub", old, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)

	e.epub.failWith(format.ErrNoMetadata)
	rfWriteEPUB(t, e.root, "Dune.epub", rfSpec{Title: "Whatever", Pad: 900}, rfBase+60)
	e.scan(t)

	got := rfLoad(t, id)
	if got.Title != "Old Title" || !slices.Equal(got.Authors, []string{"Old Author"}) ||
		!slices.Equal(got.Categories, []string{"OldCat"}) || got.CoverHash != before.CoverHash {
		t.Errorf("old data not kept: %+v", got)
	}
	f := got.Files["Dune.epub"]
	size, mtime := rfStat(t, e.root, "Dune.epub")
	if f.Size != size || f.ModUnix != mtime {
		t.Errorf("stored size/mtime = %d/%d, want %d/%d", f.Size, f.ModUnix, size, mtime)
	}
	if f.DRM {
		t.Error("DRM = true, want false (value of the empty result, A14)")
	}
	if e.anyWarn() {
		t.Errorf("ErrNoMetadata must not WARN:\n%s", e.logs.String())
	}
	// The DRM flag did change, so one update is a real difference.
	e.wantNoPush(t, 1, 1)
	e.wantOneUpdate(t, id)

	calls := e.epub.extracts()
	e.scan(t)
	if e.epub.extracts() != calls {
		t.Error("file retried on the next scan")
	}
}

// FR-003/FR-004: a changed non-primary file updates only size, mtime and DRM;
// the book's metadata and cover are untouched and the primary is not
// re-extracted.
func TestRefreshNonPrimaryUpdatesOnlyStatsAndDRM(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	rfPut(t, e.root, "Dune.pdf", minimalPDFBytes(), rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)
	epubCalls, epubCovers := e.epub.extracts(), e.epub.covers()
	putsBefore := e.covers.puts

	rfPut(t, e.root, "Dune.pdf", append(minimalPDFBytes(), []byte("\n% trailing comment\n")...), rfBase+600)
	e.scan(t)

	got := rfLoad(t, id)
	pdf := got.Files["Dune.pdf"]
	size, mtime := rfStat(t, e.root, "Dune.pdf")
	if pdf.Size != size || pdf.ModUnix != mtime {
		t.Errorf("pdf stored size/mtime = %d/%d, want %d/%d", pdf.Size, pdf.ModUnix, size, mtime)
	}
	if got.Title != before.Title || got.CoverHash != before.CoverHash ||
		!slices.Equal(got.Authors, before.Authors) || !slices.Equal(got.Categories, before.Categories) {
		t.Errorf("book data changed by a non-primary file: %+v -> %+v", before, got)
	}
	if got.Files["Dune.epub"] != before.Files["Dune.epub"] {
		t.Errorf("primary row changed: %+v -> %+v", before.Files["Dune.epub"], got.Files["Dune.epub"])
	}
	if e.epub.extracts() != epubCalls || e.epub.covers() != epubCovers || e.covers.puts != putsBefore {
		t.Error("primary was re-extracted or its cover rewritten for a non-primary change")
	}
	e.wantNoPush(t, 1, 0)
}

// FR-003/FR-009: a DRM flip on a non-primary file is a real difference.
func TestRefreshNonPrimaryDRMChangePushes(t *testing.T) {
	e := rfSetup(t, true)
	rfWriteEPUB(t, e.root, "Same.epub", rfOld, rfBase)
	rfPut(t, e.root, "Same.mobi", []byte("not a real mobi"), rfBase)
	e.scan(t)
	id := e.bookID(t, "Same.epub")
	if rfLoad(t, id).Files["Same.mobi"].DRM {
		t.Fatal("precondition: mobi not DRM")
	}

	rfPut(t, e.root, "Same.mobi", drmFixture(t, "mobi-encrypted-type2.mobi"), rfBase+60)
	e.scan(t)

	got := rfLoad(t, id)
	if !got.Files["Same.mobi"].DRM {
		t.Error("mobi DRM flag not refreshed")
	}
	if got.Title != "Old Title" {
		t.Errorf("title = %q, want unchanged", got.Title)
	}
	e.wantNoPush(t, 1, 1)
	e.wantOneUpdate(t, id)
}

// FR-005, SC-007: an unchanged library makes zero extractor calls for known
// files, on a full scan and on a no-op ReconcileChanges.
func TestRefreshUnchangedLibraryMakesNoExtractorCalls(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "a/One.epub", rfOld, rfBase)
	rfWriteEPUB(t, e.root, "a/Two.epub", rfSpec{Title: "Two", Cover: 50}, rfBase+5)
	rfPut(t, e.root, "a/Two.pdf", minimalPDFBytes(), rfBase+9)
	e.scan(t)
	ext, cov := e.epub.extracts()+e.pdf.extracts(), e.epub.covers()+e.pdf.covers()
	puts := e.covers.puts

	e.scan(t)
	e.scan(t)
	e.reconcile(t, "a/One.epub", "a/Two.epub", "a/Two.pdf") // modified events, nothing really modified

	if got := e.epub.extracts() + e.pdf.extracts(); got != ext {
		t.Errorf("extract calls grew %d -> %d on unchanged files", ext, got)
	}
	if got := e.epub.covers() + e.pdf.covers(); got != cov {
		t.Errorf("cover calls grew %d -> %d on unchanged files", cov, got)
	}
	if e.covers.puts != puts {
		t.Error("cover rewritten for unchanged files")
	}
	e.wantNoPush(t, 2, 0)
}

// A10: a changed primary that yields no cover keeps the previous cover.
func TestRefreshChangedPrimaryWithoutCoverKeepsPreviousCover(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)

	rfWriteEPUB(t, e.root, "Dune.epub", rfSpec{Title: "Coverless Edition", Authors: []string{"Old Author"}, Categories: []string{"OldCat"}, Pad: 77}, rfBase+60)
	e.scan(t)

	got := rfLoad(t, id)
	if got.Title != "Coverless Edition" {
		t.Errorf("title = %q, want refreshed", got.Title)
	}
	if got.CoverHash != before.CoverHash || !got.CoverAt.Equal(before.CoverAt) {
		t.Errorf("previous cover not kept: hash %q -> %q, at %v -> %v",
			before.CoverHash, got.CoverHash, before.CoverAt, got.CoverAt)
	}
	e.wantNoPush(t, 1, 1)
}

// A21 and the "no backfill" rule: a legacy row (DRM false in the row, a
// DRM-protected file) keeps the old flag until its file is touched.
func TestRefreshLegacyDRMRowRefreshesOnlyWhenFileTouched(t *testing.T) {
	e := rfSetup(t, false)
	rfPut(t, e.root, "Locked.epub", drmFixture(t, "epub-content-encrypted.epub"), rfBase)
	e.scan(t)
	id := e.bookID(t, "Locked.epub")
	if !rfLoad(t, id).Files["Locked.epub"].DRM {
		t.Fatal("precondition: scan flags the fixture DRM")
	}
	rfExec(t, `UPDATE book_files SET drm_protected = false WHERE book_id = $1`, id) // simulate a pre-DRM-column row

	calls := e.epub.extracts()
	e.scan(t)
	if rfLoad(t, id).Files["Locked.epub"].DRM {
		t.Error("untouched legacy row was backfilled")
	}
	if e.epub.extracts() != calls {
		t.Error("untouched legacy file was re-extracted")
	}
	e.wantNoPush(t, 1, 0)

	rfSetMtime(t, e.root, "Locked.epub", rfBase+3600)
	e.scan(t)
	if !rfLoad(t, id).Files["Locked.epub"].DRM {
		t.Error("touched legacy row not refreshed to DRM true")
	}
	e.wantNoPush(t, 1, 1)
	e.wantOneUpdate(t, id)
}

// A10: a soft-deleted book whose file returns changed is refreshed, then
// restored (announced as an add, not an update).
func TestRefreshSoftDeletedBookIsRefreshedThenRestored(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")

	if err := os.Remove(filepath.Join(e.root, "Dune.epub")); err != nil {
		t.Fatal(err)
	}
	// A second book keeps the library non-empty so the unreachable guard
	// does not fire.
	rfWriteEPUB(t, e.root, "Other.epub", rfSpec{Title: "Other"}, rfBase)
	e.scan(t)
	if !rfLoad(t, id).Deleted {
		t.Fatal("precondition: book soft-deleted")
	}
	removedBefore, addedBefore := len(e.ev.removed), len(e.ev.added)

	rfWriteEPUB(t, e.root, "Dune.epub", rfNew, rfBase+7200)
	e.scan(t)

	got := rfLoad(t, id)
	if got.Deleted {
		t.Error("book not restored")
	}
	if got.Title != "New Title" || !slices.Equal(got.Authors, []string{"New A", "New B"}) {
		t.Errorf("not refreshed before restore: %q %v", got.Title, got.Authors)
	}
	f := got.Files["Dune.epub"]
	if f.Missing {
		t.Error("file still marked missing")
	}
	size, mtime := rfStat(t, e.root, "Dune.epub")
	if f.Size != size || f.ModUnix != mtime {
		t.Errorf("stored size/mtime = %d/%d, want %d/%d", f.Size, f.ModUnix, size, mtime)
	}
	if len(e.ev.added) != addedBefore+1 || !slices.Equal(e.ev.added[addedBefore], []int64{id}) {
		t.Errorf("restore must announce one add for %d, got %v", id, e.ev.added[addedBefore:])
	}
	if len(e.ev.updated) != 0 || len(e.ev.removed) != removedBefore {
		t.Errorf("unexpected updates/removals: updated=%v removed=%v", e.ev.updated, e.ev.removed)
	}
}

// A10: a Missing file that returns changed is refreshed, then cleared.
func TestRefreshMissingFileIsRefreshedThenCleared(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	rfPut(t, e.root, "Dune.pdf", minimalPDFBytes(), rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")

	if err := os.Remove(filepath.Join(e.root, "Dune.epub")); err != nil {
		t.Fatal(err)
	}
	e.scan(t)
	if !rfLoad(t, id).Files["Dune.epub"].Missing {
		t.Fatal("precondition: epub marked missing")
	}

	rfWriteEPUB(t, e.root, "Dune.epub", rfNew, rfBase+7200)
	e.scan(t)

	got := rfLoad(t, id)
	if got.Files["Dune.epub"].Missing {
		t.Error("epub still marked missing")
	}
	if got.Deleted {
		t.Error("book deleted")
	}
	if got.Title != "New Title" || !slices.Equal(got.Authors, []string{"New A", "New B"}) {
		t.Errorf("not refreshed: %q %v", got.Title, got.Authors)
	}
	size, mtime := rfStat(t, e.root, "Dune.epub")
	if f := got.Files["Dune.epub"]; f.Size != size || f.ModUnix != mtime || !f.DRM {
		t.Errorf("epub row = %+v, want size/mtime %d/%d and DRM", f, size, mtime)
	}
}

// rfSnapshot is what the Scan/ReconcileChanges parity test compares.
type rfSnapshot struct {
	Book    rfBookRow
	Updated [][]int64
	Added   [][]int64
}

func rfChangedGroupScenario(t *testing.T, apply func(e *rfEnv, t *testing.T)) (rfSnapshot, *rfEnv) {
	t.Helper()
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "g/Dune.epub", rfOld, rfBase)
	rfPut(t, e.root, "g/Dune.pdf", minimalPDFBytes(), rfBase+1)
	e.scan(t)
	id := e.bookID(t, "g/Dune.epub")
	pdfCalls := e.pdf.extracts()
	if pdfCalls == 0 {
		t.Fatal("precondition: pdf counted at creation")
	}

	rfWriteEPUB(t, e.root, "g/Dune.epub", rfNew, rfBase+1800)
	apply(e, t)

	if e.pdf.extracts() != pdfCalls {
		t.Errorf("unchanged sibling pdf was re-extracted (%d -> %d calls)", pdfCalls, e.pdf.extracts())
	}
	snap := rfSnapshot{Book: rfLoad(t, id), Updated: e.ev.updated, Added: e.ev.added}
	snap.Book.CoverAt = time.Time{} // wall-clock, differs between runs
	return snap, e
}

// FR-010/FR-011, SC-004: ReconcileChanges with a ChangeModified yields the same
// result as Scan, and unchanged siblings in the group are not re-extracted.
func TestRefreshReconcileChangesMatchesScan(t *testing.T) {
	viaScan, _ := rfChangedGroupScenario(t, func(e *rfEnv, t *testing.T) { e.scan(t) })
	viaChanges, e := rfChangedGroupScenario(t, func(e *rfEnv, t *testing.T) { e.reconcile(t, "g/Dune.epub") })

	if viaScan.Book.Title != "New Title" || !slices.Equal(viaScan.Book.Authors, []string{"New A", "New B"}) ||
		!slices.Equal(viaScan.Book.Categories, []string{"NewCat"}) || !viaScan.Book.Files["g/Dune.epub"].DRM {
		t.Errorf("scan result not refreshed: %+v", viaScan.Book)
	}
	if !reflect.DeepEqual(viaScan, viaChanges) {
		t.Errorf("ReconcileChanges differs from Scan:\n scan:    %+v\n changes: %+v", viaScan, viaChanges)
	}
	if len(e.ev.updated) != 1 {
		t.Errorf("updated events = %v, want exactly one", e.ev.updated)
	}
	// The sibling pdf keeps its stored stats: its pool entry carried them.
	pdf := viaChanges.Book.Files["g/Dune.pdf"]
	if pdf.ModUnix != rfBase+1 {
		t.Errorf("pdf mtime = %d, want untouched %d", pdf.ModUnix, rfBase+1)
	}
}

// FR-016: a title the user locked survives a primary-file change, while the
// other fields still refresh and the new stats are stored.
func TestRefreshLockedTitleSurvivesPrimaryChange(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	rfExec(t, `UPDATE book_metadata SET title_locked = true, title = 'My Own Title' WHERE book_id = $1`, id)

	rfWriteEPUB(t, e.root, "Dune.epub", rfNew, rfBase+60)
	e.scan(t)

	got := rfLoad(t, id)
	if got.Title != "My Own Title" {
		t.Errorf("locked title = %q, want My Own Title", got.Title)
	}
	if !slices.Equal(got.Authors, []string{"New A", "New B"}) {
		t.Errorf("authors = %v, want refreshed", got.Authors)
	}
	size, mtime := rfStat(t, e.root, "Dune.epub")
	if f := got.Files["Dune.epub"]; f.Size != size || f.ModUnix != mtime {
		t.Errorf("stored size/mtime = %d/%d, want %d/%d", f.Size, f.ModUnix, size, mtime)
	}
	e.wantNoPush(t, 1, 1)
	e.wantOneUpdate(t, id)
}
