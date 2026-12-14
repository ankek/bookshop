package scanner

// T015: the extraction seam for archive entries. runExtractor opens an entry
// through Opener.Materialize; the scanner drives safeExtract, safeCover,
// probeDRM, refreshChanged and refreshCover on entry FoundFiles. No database:
// the book store is a stub, the zips are built in memory with archivetest, and
// every fixture is synthetic.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type seamEnv struct {
	s    *Scanner
	root string
	tmp  string
}

func seamSetup(t *testing.T, reg *format.Registry, limits archive.Limits) *seamEnv {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "library")
	tmp := filepath.Join(base, "data", "tmp")
	for _, d := range []string{root, filepath.Join(base, "import"), tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := pathx.New(root, filepath.Join(base, "import"), false)
	if err != nil {
		t.Fatal(err)
	}
	if reg == nil {
		reg = prodRegistry()
	}
	return &seamEnv{
		root: root, tmp: tmp,
		s: &Scanner{
			Paths: resolver, Extractors: reg, TempDir: tmp,
			Opener: &archive.Opener{Paths: resolver, TempDir: tmp, Limits: limits},
		},
	}
}

// zipWith writes one zip holding a single entry and returns its FoundFile.
func (e *seamEnv) zipWith(t *testing.T, zipName, entry string, ft domain.FileType, body []byte, method uint16) FoundFile {
	t.Helper()
	data := archivetest.Build(archivetest.Spec{Name: entry, Body: body, Method: method})
	if err := os.WriteFile(filepath.Join(e.root, zipName), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return FoundFile{
		SubPath: zipName, FileName: entry, FileType: ft, Size: int64(len(body)),
		Entry: entry, Hash: crcHash(body), ModUnix: 1_700_000_000,
	}
}

func (e *seamEnv) tmpEmpty(t *testing.T) {
	t.Helper()
	ents, err := os.ReadDir(e.tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("DATA_DIR/tmp not empty: %d entries", len(ents))
	}
}

func TestRobustnessArchiveEntryMetadataCoverAndDRM(t *testing.T) {
	drmMOBI := robustFixture(t, "drm", "mobi-encrypted-type1.mobi")
	for name, method := range map[string]uint16{"stored": archivetest.Store, "deflated": archivetest.Deflate} {
		t.Run(name, func(t *testing.T) {
			env := seamSetup(t, nil, archive.DefaultLimits())
			ctx := context.Background()

			f := env.zipWith(t, "a.zip", "dune.epub", domain.FileTypeEPUB, epubWith(t, "Dune Zipped", true, 0), method)
			m, ok, err := env.s.safeExtract(ctx, f)
			if !ok || err != nil || m.Title != "Dune Zipped" {
				t.Fatalf("safeExtract = %q ok=%v err=%v", m.Title, ok, err)
			}
			c, ok, err := env.s.safeCover(ctx, f)
			if !ok || err != nil || len(c.Data) == 0 {
				t.Fatalf("safeCover = %d bytes ok=%v err=%v", len(c.Data), ok, err)
			}
			if env.s.probeDRM(ctx, f) {
				t.Fatal("plain epub reported DRM")
			}

			d := env.zipWith(t, "d.zip", "locked.mobi", domain.FileTypeMOBI, drmMOBI, method)
			if !env.s.probeDRM(ctx, d) {
				t.Fatal("DRM mobi entry not detected")
			}
			env.tmpEmpty(t)
		})
	}
}

func TestRobustnessArchiveOverCapEntryGetsFilenameTitle(t *testing.T) {
	env := seamSetup(t, nil, archive.DefaultLimits())
	env.s.MaxExtractSize = 4 << 10
	f := env.zipWith(t, "a.zip", "big-book.epub", domain.FileTypeEPUB, epubWith(t, "Hidden Title", false, 16<<10), archivetest.Deflate)

	_, ok, err := env.s.safeExtract(context.Background(), f)
	if !ok || !errors.Is(err, ErrExtractTooLarge) {
		t.Fatalf("want ErrExtractTooLarge, got ok=%v err=%v", ok, err)
	}
	lib := &domain.Library{FormatPriority: []domain.FileType{domain.FileTypeEPUB}}
	meta, _, _, drm := env.s.extract(context.Background(), lib, Group{Files: []FoundFile{f}})
	if drm || meta.Title != TitleFromFileName("big-book.epub") || meta.Title == "Hidden Title" {
		t.Fatalf("fallback title = %q drm=%v", meta.Title, drm)
	}
}

// fakeExt is an extractor whose behaviour a test scripts.
type fakeExt struct {
	ft  domain.FileType
	run func(ctx context.Context) (format.Metadata, error)
}

func (f fakeExt) FileType() domain.FileType { return f.ft }
func (f fakeExt) Extract(ctx context.Context, _ io.ReaderAt, _ int64) (format.Metadata, error) {
	return f.run(ctx)
}
func (f fakeExt) Cover(context.Context, io.ReaderAt, int64) (format.Cover, error) {
	return format.Cover{}, format.ErrNoMetadata
}

func TestRobustnessArchiveFailuresAreExtractionFailures(t *testing.T) {
	body := epubWith(t, "Whatever", false, 0)
	lib := &domain.Library{FormatPriority: []domain.FileType{domain.FileTypeEPUB}}

	cases := []struct {
		name  string
		setup func(env *seamEnv)
		ext   func(ctx context.Context) (format.Metadata, error)
		want  error
	}{
		{
			name:  "timeout",
			setup: func(env *seamEnv) { env.s.ExtractTimeout = 50 * time.Millisecond },
			ext: func(ctx context.Context) (format.Metadata, error) {
				<-ctx.Done()
				return format.Metadata{}, ctx.Err()
			},
			want: ErrExtractTimeout,
		},
		{
			name: "recovered panic",
			ext:  func(context.Context) (format.Metadata, error) { panic("boom") },
			want: ErrExtractPanic,
		},
		{
			// A deflated entry above MemSpill spills to DATA_DIR/tmp; a temp
			// dir that cannot be written fails the spill.
			name: "failed spill",
			setup: func(env *seamEnv) {
				env.s.Opener.Limits.MemSpill = 64
				env.s.Opener.TempDir = filepath.Join(env.tmp, "missing")
			},
			ext:  func(context.Context) (format.Metadata, error) { return format.Metadata{Title: "x"}, nil },
			want: archive.ErrSpill,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := seamSetup(t, format.NewRegistry(fakeExt{ft: domain.FileTypeEPUB, run: tc.ext}), archive.DefaultLimits())
			if tc.setup != nil {
				tc.setup(env)
			}
			f := env.zipWith(t, "a.zip", "x-book.epub", domain.FileTypeEPUB, body, archivetest.Deflate)

			_, ok, err := env.s.safeExtract(context.Background(), f)
			if !ok || !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got ok=%v err=%v", tc.want, ok, err)
			}
			// A failure degrades to the filename title; it never escapes as an
			// error and never panics the caller.
			meta, _, _, _ := env.s.extract(context.Background(), lib, Group{Files: []FoundFile{f}})
			if meta.Title != TitleFromFileName("x-book.epub") {
				t.Fatalf("fallback title = %q", meta.Title)
			}
			if env.s.probeDRM(context.Background(), f) {
				t.Fatal("failed extraction must count as no DRM")
			}
		})
	}
}

// stubBooks records the writes refreshChanged makes; every other BookRepo
// method would nil-panic, which proves the call set.
type stubBooks struct {
	BookRepo
	mu       sync.Mutex
	title    string
	coverHit int
	fileDRM  *bool
	fileHash string
	failMeta bool
}

func (b *stubBooks) RefreshBookMetadata(_ context.Context, _ int64, m domain.BookMetadata, _, _ []string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.title = m.Title
	return true, nil
}

func (b *stubBooks) RefreshCover(_ context.Context, _ int64, put func() (postgres.CoverImage, bool)) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := put()
	if ok {
		b.coverHit++
	}
	return ok, nil
}

func (b *stubBooks) RefreshFile(_ context.Context, _ int64, _ int64, _ time.Time, drm bool, hash string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fileDRM, b.fileHash = &drm, hash
	return false, nil
}

func TestRefreshArchiveEntryPrimaryAndNonPrimary(t *testing.T) {
	ctx := context.Background()
	lib := &domain.Library{}
	for name, method := range map[string]uint16{"stored": archivetest.Store, "deflated": archivetest.Deflate} {
		t.Run(name, func(t *testing.T) {
			env := seamSetup(t, nil, archive.DefaultLimits())
			sb := &stubBooks{}
			env.s.Books, env.s.Covers = sb, &rfCovers{}

			prim := env.zipWith(t, "a.zip", "dune.epub", domain.FileTypeEPUB, epubWith(t, "Refreshed", true, 0), method)
			changed, err := env.s.refreshChanged(ctx, lib, Group{}, prim, prim, postgres.ExistingFile{BookID: 1, FileID: 2})
			if err != nil || !changed {
				t.Fatalf("refreshChanged primary: changed=%v err=%v", changed, err)
			}
			if sb.title != "Refreshed" || sb.coverHit != 1 || sb.fileHash != prim.Hash {
				t.Fatalf("title=%q coverHit=%d hash=%q", sb.title, sb.coverHit, sb.fileHash)
			}

			// refreshCover on its own.
			sb.coverHit = 0
			if _, err := env.s.refreshCover(ctx, 1, prim); err != nil || sb.coverHit != 1 {
				t.Fatalf("refreshCover: hit=%d err=%v", sb.coverHit, err)
			}

			// A non-primary entry refreshes its DRM flag only.
			sb.title = ""
			other := env.zipWith(t, "b.zip", "locked.mobi", domain.FileTypeMOBI,
				robustFixture(t, "drm", "mobi-encrypted-type1.mobi"), method)
			if _, err := env.s.refreshChanged(ctx, lib, Group{}, other, prim, postgres.ExistingFile{BookID: 1, FileID: 3}); err != nil {
				t.Fatal(err)
			}
			if sb.title != "" || sb.fileDRM == nil || !*sb.fileDRM || sb.fileHash != other.Hash {
				t.Fatalf("non-primary: title=%q drm=%v hash=%q", sb.title, sb.fileDRM, sb.fileHash)
			}
			env.tmpEmpty(t)
		})
	}
}

func TestRefreshArchiveEntryExtractionFailureIsNotAFailedRefresh(t *testing.T) {
	env := seamSetup(t, format.NewRegistry(fakeExt{ft: domain.FileTypeEPUB,
		run: func(context.Context) (format.Metadata, error) { panic("boom") }}), archive.DefaultLimits())
	sb := &stubBooks{}
	env.s.Books = sb
	f := env.zipWith(t, "a.zip", "x.epub", domain.FileTypeEPUB, epubWith(t, "T", false, 0), archivetest.Deflate)

	changed, err := env.s.refreshChanged(context.Background(), &domain.Library{}, Group{}, f, f, postgres.ExistingFile{BookID: 1, FileID: 2})
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if sb.title != "" || sb.fileHash != f.Hash {
		t.Fatalf("old metadata must stay and stats advance: title=%q hash=%q", sb.title, sb.fileHash)
	}
}

// A scan-scoped session parses each zip once however many entries are
// extracted; without one every call parses afresh (R-3).
func TestExtractArchiveSessionParsesOnce(t *testing.T) {
	env := seamSetup(t, nil, archive.DefaultLimits())
	env.s.Covers = &rfCovers{}
	f := env.zipWith(t, "a.zip", "dune.epub", domain.FileTypeEPUB, epubWith(t, "S", true, 0), archivetest.Deflate)

	sctx, release := env.s.withSession(context.Background())
	for range 3 {
		if _, _, err := env.s.safeExtract(sctx, f); err != nil {
			t.Fatal(err)
		}
		if _, _, err := env.s.safeCover(sctx, f); err != nil {
			t.Fatal(err)
		}
	}
	release()
	if got := env.s.Opener.Opened(); got != 1 {
		t.Fatalf("with a session the zip was opened %d times, want 1", got)
	}

	before := env.s.Opener.Opened()
	if _, _, err := env.s.safeExtract(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if env.s.Opener.Opened() != before+1 {
		t.Fatal("without a session each extraction must open the zip")
	}
}

func TestExtractArchiveEntryChangedOnDiskIsAnExtractionFailure(t *testing.T) {
	env := seamSetup(t, nil, archive.DefaultLimits())
	f := env.zipWith(t, "a.zip", "dune.epub", domain.FileTypeEPUB, epubWith(t, "Old", false, 0), archivetest.Store)
	f.Hash = "crc32:00000001" // the row says something else than the zip holds
	if _, ok, err := env.s.safeExtract(context.Background(), f); !ok || !errors.Is(err, archive.ErrEntryChanged) {
		t.Fatalf("want ErrEntryChanged, got ok=%v err=%v", ok, err)
	}
	f.Hash = "bogus"
	if _, _, err := env.s.safeExtract(context.Background(), f); err == nil {
		t.Fatal("a malformed entry hash must be an extraction failure")
	}
}

// fb2Big builds a synthetic FictionBook of about size bytes. The body is
// random words from a small vocabulary: it compresses well (several to one)
// yet stays under the 100:1 inflation-ratio rule, as real prose does.
func fb2Big(size int) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><description><title-info>
<genre>sf</genre><author><first-name>Synthetic</first-name><last-name>Writer</last-name></author>
<book-title>Seventeen Megabyte Tale</book-title><lang>en</lang></title-info></description><body><section>`)
	rng := rand.New(rand.NewSource(15))
	words := make([]string, 64)
	for i := range words {
		words[i] = fmt.Sprintf("word%08x", rng.Uint32())
	}
	for b.Len() < size {
		b.WriteString("<p>")
		for range 40 {
			b.WriteString(words[rng.Intn(len(words))])
			b.WriteByte(' ')
		}
		b.WriteString("</p>\n")
	}
	b.WriteString("</section></body></FictionBook>\n")
	return b.Bytes()
}

// The default limit spills a deflated entry above 16 MiB to an unlinked temp
// file; metadata comes out end to end and DATA_DIR/tmp is left empty.
func TestSpillArchiveEntryExtractsAndLeavesTmpEmpty(t *testing.T) {
	body := fb2Big(17 << 20)
	if len(body) <= int(archive.DefaultLimits().MemSpill) {
		t.Fatalf("fixture %d bytes does not exceed MemSpill", len(body))
	}
	env := seamSetup(t, nil, archive.DefaultLimits())
	f := env.zipWith(t, "big.zip", "tale.fb2", domain.FileTypeFB2, body, archivetest.Deflate)
	if st, _ := os.Stat(filepath.Join(env.root, "big.zip")); st.Size() > int64(len(body))/4 {
		t.Fatalf("fixture is not highly compressible: zip %d for %d", st.Size(), len(body))
	}

	// The spill path really is taken: Materialize returns the temp file.
	r, rel, err := env.s.Opener.Materialize(context.Background(), f.SubPath, f.Entry,
		archive.Want{Size: f.Size, CRC: mustCRC(t, f.Hash)})
	if err != nil {
		t.Fatal(err)
	}
	if _, isFile := r.(*os.File); !isFile {
		t.Fatalf("a 17 MiB inflate should spill to a file, got %T", r)
	}
	env.tmpEmpty(t) // unlinked at creation: nothing visible while it is open
	rel()

	m, ok, err := env.s.safeExtract(context.Background(), f)
	if !ok || err != nil || m.Title != "Seventeen Megabyte Tale" {
		t.Fatalf("safeExtract = %q ok=%v err=%v", m.Title, ok, err)
	}
	if len(m.Authors) != 1 || !strings.Contains(m.Authors[0], "Writer") {
		t.Fatalf("authors = %v", m.Authors)
	}
	env.tmpEmpty(t)
}

func mustCRC(t *testing.T, h string) uint32 {
	t.Helper()
	v, err := entryCRC(h)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
