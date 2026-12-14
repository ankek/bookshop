package scanner

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
)

// T081: end-to-end robustness. Every scenario runs a REAL Scanner.Scan against
// the test DB with the production registry (EPUB, PDF, CBZ, FB2, MOBI, AZW3 as
// registered by cmd/bookshop/main.go), on a library mixing damaged files and
// one valid file of the same format.
//
// Logging contract (robustness.go logExtractFailure): an extractor error is a
// WARN naming the path; format.ErrNoMetadata is DEBUG only. Formats whose
// extractor legitimately answers ErrNoMetadata for damaged input therefore
// produce NO warning; that is asserted per case via warnExpected below and
// documented in the table.

// robustCase is one damaged file in a format.
type robustCase struct {
	kind string // truncated | garbage | empty
	ext  string
	data []byte
	// warn is whether a WARN naming the path is required. When false, the
	// case must still produce the fallback title (a WARN is then tolerated).
	warn bool
}

func prodRegistry() *format.Registry {
	return format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}, format.FB2{}, format.MOBI{}, format.AZW3{})
}

func robustFixture(t *testing.T, rel ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", "format", "testdata"}, rel...)...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func garbageBytes(seed int64, n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func buildEPUBBytes(t *testing.T, title string) []byte {
	t.Helper()
	dir := t.TempDir()
	writeEPUB(t, dir, "x.epub", title)
	return mustRead(t, filepath.Join(dir, "x.epub"))
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func buildCBZBytes(t *testing.T) []byte {
	t.Helper()
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string][]byte{
		"001.png":       pngBuf.Bytes(),
		"ComicInfo.xml": []byte(`<?xml version="1.0"?><ComicInfo><Title>Valid Embedded Cbz</Title><Writer>Someone</Writer></ComicInfo>`),
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// buildPDFBytes returns a real PDF from ps2pdf when available, else a minimal
// hand-written one (still a structurally valid single-page PDF).
func buildPDFBytes(t *testing.T) []byte {
	t.Helper()
	if _, err := exec.LookPath("ps2pdf"); err == nil {
		dir := t.TempDir()
		ps, out := filepath.Join(dir, "in.ps"), filepath.Join(dir, "out.pdf")
		_ = os.WriteFile(ps, []byte("%!PS\n/Helvetica findfont 24 scalefont setfont\n72 700 moveto (Dune) show\nshowpage\n"), 0o644)
		if exec.Command("ps2pdf", ps, out).Run() == nil {
			return mustRead(t, out)
		}
	}
	var b bytes.Buffer
	offs := []int{}
	obj := func(s string) { offs = append(offs, b.Len()); b.WriteString(s) }
	b.WriteString("%PDF-1.4\n")
	obj("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	obj("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	obj("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n")
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 4\n0000000000 65535 f \n")
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", x)
	return b.Bytes()
}

// fileTitles maps book_files.file_name to the book's stored title. Own pool:
// postgres.TestPool truncates and would wipe the scan under test.
func fileTitles(t *testing.T) map[string]string {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	rows, err := pool.Query(context.Background(),
		`SELECT f.file_name, m.title FROM book_files f JOIN book_metadata m ON m.book_id = f.book_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, ti string
		if err := rows.Scan(&n, &ti); err != nil {
			t.Fatal(err)
		}
		out[n] = ti
	}
	return out
}

func robustLib(s *Scanner, lib *domain.Library) {
	s.Extractors = prodRegistry()
	lib.AllowedFormats = []domain.FileType{domain.FileTypePDF, domain.FileTypeEPUB, domain.FileTypeCBX,
		domain.FileTypeFB2, domain.FileTypeMOBI, domain.FileTypeAZW3}
}

// TestRobustnessDamagedFilesPerFormat: for each format, a truncated copy of a
// real file, random garbage and a zero-byte file, next to one valid file.
func TestRobustnessDamagedFilesPerFormat(t *testing.T) {
	type fmtCase struct {
		name       string
		ext        string
		valid      []byte
		validTitle string // "" = only assert the valid file became a book
		damaged    []robustCase
	}
	trunc := func(b []byte, frac float64) []byte { return b[:int(float64(len(b))*frac)] }

	epub := buildEPUBBytes(t, "Valid Embedded Epub")
	pdf := buildPDFBytes(t)
	cbz := buildCBZBytes(t)
	cb7 := robustFixture(t, "cb7", "test-comic-one.cb7")
	fb2 := robustFixture(t, "fb2", "test-book-one.fb2")
	mobi := robustFixture(t, "mobi", "test-book-one.mobi")
	azw3 := robustFixture(t, "azw3", "test-book-one.azw3")

	mk := func(ext string, valid []byte, warnTrunc, warnGarbage, warnEmpty bool) []robustCase {
		return []robustCase{
			{"truncated", ext, trunc(valid, 0.4), warnTrunc},
			{"garbage", ext, garbageBytes(7, 4096), warnGarbage},
			{"empty", ext, []byte{}, warnEmpty},
		}
	}
	// warn flags below were established empirically and are the documented
	// behaviour: every format WARNs on a damaged file. PDF only answers
	// ErrNoMetadata (quiet) for password-protected files (FR-013, DEC-044).
	cases := []fmtCase{
		{"epub", ".epub", epub, "Valid Embedded Epub", mk(".epub", epub, true, true, true)},
		{"pdf", ".pdf", pdf, "", mk(".pdf", pdf, true, true, true)},
		{"cbz", ".cbz", cbz, "Valid Embedded Cbz", mk(".cbz", cbz, true, true, true)},
		{"cb7", ".cb7", cb7, "Test Comic One", mk(".cb7", cb7, true, true, true)},
		{"cbr", ".cbr", nil, "", []robustCase{
			// no real RAR fixture: CBZ extractor handles .cbr as CBX
			{"garbage", ".cbr", garbageBytes(11, 4096), true},
			{"empty", ".cbr", []byte{}, true},
		}},
		{"fb2", ".fb2", fb2, "Test Book One", mk(".fb2", fb2, true, true, true)},
		{"mobi", ".mobi", mobi, "Test Book One", mk(".mobi", mobi, true, true, true)},
		{"azw3", ".azw3", azw3, "Test Book One KF8", mk(".azw3", azw3, true, true, true)},
	}

	for _, fc := range cases {
		t.Run(fc.name, func(t *testing.T) {
			s, lib, root, _ := newFixture(t)
			robustLib(s, lib)
			logs := captureWarn(t)

			validName := ""
			if fc.valid != nil {
				validName = "Valid " + strings.ToUpper(fc.name) + " Sample" + fc.ext
				putBytes(t, root, "good/"+validName, fc.valid)
			}
			want := map[string]string{}
			for _, d := range fc.damaged {
				base := fmt.Sprintf("Damaged %s %s", d.kind, strings.ToUpper(fc.name))
				name := base + d.ext
				putBytes(t, root, "bad/"+name, d.data)
				want[name] = base
			}

			res, err := s.Scan(context.Background(), lib, nil)
			if err != nil {
				t.Fatalf("scan did not complete: %v", err)
			}
			if int(res.BooksCreated) != len(want)+btoi(fc.valid != nil) {
				t.Errorf("booksCreated = %d, want %d", res.BooksCreated, len(want)+btoi(fc.valid != nil))
			}

			got := fileTitles(t)
			out := logs.String()
			for _, d := range fc.damaged {
				base := fmt.Sprintf("Damaged %s %s", d.kind, strings.ToUpper(fc.name))
				name := base + d.ext
				title, ok := got[name]
				warned := strings.Contains(out, "level=WARN") && strings.Contains(out, name)
				t.Logf("TABLE %-5s %-9s book=%v fallbackTitle=%v warn=%v", fc.name, d.kind, ok, title == base, warned)
				if !ok {
					t.Errorf("%s: no book created", name)
					continue
				}
				if title != base {
					t.Errorf("%s: title = %q, want filename-derived %q", name, title, base)
				}
				if d.warn && !warned {
					t.Errorf("%s: expected a WARN naming the path; logs:\n%s", name, out)
				}
			}
			if validName != "" {
				title, ok := got[validName]
				if !ok {
					t.Fatalf("valid file %s did not become a book", validName)
				}
				if fc.validTitle != "" && title != fc.validTitle {
					t.Errorf("valid file title = %q, want embedded %q", title, fc.validTitle)
				}
				if strings.Contains(out, validName) {
					t.Errorf("valid file logged a warning:\n%s", out)
				}
			}
		})
	}
}

// All formats in one library, one scan: a damaged file in any format must not
// disturb the others.
func TestRobustnessMixedLibraryOneScan(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	robustLib(s, lib)
	captureWarn(t)

	putBytes(t, root, "Good Epub.epub", buildEPUBBytes(t, "Mixed Epub Real"))
	putBytes(t, root, "Good Fb2.fb2", robustFixture(t, "fb2", "test-book-one.fb2"))
	putBytes(t, root, "Good Mobi.mobi", robustFixture(t, "mobi", "test-book-one.mobi"))
	for i, ext := range []string{".epub", ".pdf", ".cbz", ".cbr", ".cb7", ".fb2", ".mobi", ".azw3"} {
		putBytes(t, root, fmt.Sprintf("Junk %d%s", i, ext), garbageBytes(int64(i), 1024))
		putBytes(t, root, fmt.Sprintf("Zero %d%s", i, ext), nil)
	}
	res, err := s.Scan(context.Background(), lib, nil)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if res.BooksCreated != 19 {
		t.Fatalf("booksCreated = %d, want 19", res.BooksCreated)
	}
	got := fileTitles(t)
	for name, want := range map[string]string{"Good Epub.epub": "Mixed Epub Real", "Good Fb2.fb2": "Test Book One", "Good Mobi.mobi": "Test Book One"} {
		if got[name] != want {
			t.Errorf("%s title = %q, want %q", name, got[name], want)
		}
	}
	for i, ext := range []string{".epub", ".pdf", ".cbz", ".cbr", ".cb7", ".fb2", ".mobi", ".azw3"} {
		for _, p := range []string{"Junk", "Zero"} {
			n := fmt.Sprintf("%s %d%s", p, i, ext)
			if got[n] != fmt.Sprintf("%s %d", p, i) {
				t.Errorf("%s title = %q", n, got[n])
			}
		}
	}
}

// A panicking extractor (stub for EPUB) is contained: scan completes, that
// file gets the fallback, the WARN reason mentions the panic.
func TestRobustnessPanickingExtractorContained(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	s.Extractors = format.NewRegistry(
		stubExtractor{extract: func(context.Context) (format.Metadata, error) { panic("boom: nil map write") }},
		format.PDF{}, format.CBZ{}, format.FB2{}, format.MOBI{}, format.AZW3{})
	lib.AllowedFormats = []domain.FileType{domain.FileTypePDF, domain.FileTypeEPUB, domain.FileTypeCBX, domain.FileTypeFB2, domain.FileTypeMOBI}
	logs := captureWarn(t)

	putBytes(t, root, "Explosive Epub.epub", buildEPUBBytes(t, "Never Used"))
	putBytes(t, root, "Fine Fb2.fb2", robustFixture(t, "fb2", "test-book-one.fb2"))
	putBytes(t, root, "Fine Mobi.mobi", robustFixture(t, "mobi", "test-book-one.mobi"))

	res, err := s.Scan(context.Background(), lib, nil)
	if err != nil {
		t.Fatalf("scan aborted by panic: %v", err)
	}
	if res.BooksCreated != 3 {
		t.Fatalf("booksCreated = %d, want 3", res.BooksCreated)
	}
	got := fileTitles(t)
	if got["Explosive Epub.epub"] != "Explosive Epub" {
		t.Errorf("panicking file title = %q, want fallback", got["Explosive Epub.epub"])
	}
	if got["Fine Fb2.fb2"] != "Test Book One" || got["Fine Mobi.mobi"] != "Test Book One" {
		t.Errorf("other files affected: %v", got)
	}
	out := logs.String()
	if !strings.Contains(out, "Explosive Epub.epub") || !strings.Contains(out, "panic") || !strings.Contains(out, "level=WARN") {
		t.Errorf("WARN with path and panic reason missing:\n%s", out)
	}
	if strings.Contains(out, "Fine Fb2.fb2") {
		t.Errorf("healthy file logged:\n%s", out)
	}
}

// A slow extractor that ignores its context is abandoned at ExtractTimeout.
func TestRobustnessSlowExtractorTimesOut(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	s, lib, root, _ := newFixture(t)
	s.Extractors = format.NewRegistry(stubExtractor{extract: func(context.Context) (format.Metadata, error) {
		<-hold
		return format.Metadata{Title: "Too Late"}, nil
	}})
	s.ExtractTimeout = 100 * time.Millisecond
	logs := captureWarn(t)

	putBytes(t, root, "Slow Book.epub", buildEPUBBytes(t, "Too Late"))
	start := time.Now()
	if _, err := s.Scan(context.Background(), lib, nil); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("scan took %v with a 100ms timeout", d)
	}
	if got := fileTitles(t)["Slow Book.epub"]; got != "Slow Book" {
		t.Errorf("title = %q, want Slow Book", got)
	}
	if out := logs.String(); !strings.Contains(out, "Slow Book.epub") || !strings.Contains(out, "timed out") {
		t.Errorf("timeout WARN missing:\n%s", out)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
