package scanner

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
)

// Scanner-level acceptance for the FR-033 extraction gaps (T070, remediation
// from the T050 checkpoint). The parser tests in internal/format prove each
// extractor returns the new fields; these assert they reach the stored book
// rows with EMBEDDED provenance and that a re-extract honours MANUAL / locked
// groups while refreshing an untouched EMBEDDED one (T007 path).

const (
	egValid13 = "9780306406157" // checksum-valid ISBN-13
	egBad13   = "9780306406158" // wrong check digit
)

// egPDF builds a structurally valid PDF with an /Info title and an XMP packet
// carrying a prism:isbn (copy of the minimal builder in format/pdf_test.go).
func egPDF(title, isbn string) []byte {
	xmp := `<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?><x:xmpmeta xmlns:x="adobe:ns:meta/">` +
		`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:prism="http://prismstandard.org/namespaces/basic/2.0/">` +
		`<rdf:Description rdf:about=""><prism:isbn>` + isbn + `</prism:isbn></rdf:Description></rdf:RDF></x:xmpmeta><?xpacket end="w"?>`
	var b bytes.Buffer
	var offs []int
	obj := func(s string) { offs = append(offs, b.Len()); b.WriteString(s) }
	b.WriteString("%PDF-1.4\n")
	obj("1 0 obj\n<< /Type /Catalog /Pages 2 0 R /Metadata 5 0 R >>\nendobj\n")
	obj("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	obj("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n")
	obj("4 0 obj\n<< /Title (" + title + ") >>\nendobj\n")
	obj(fmt.Sprintf("5 0 obj\n<< /Type /Metadata /Subtype /XML /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(xmp), xmp))
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 6\n0000000000 65535 f \n")
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 6 /Root 1 0 R /Info 4 0 R >>\nstartxref\n%d\n%%%%EOF\n", x)
	return b.Bytes()
}

// egEPUB3 builds an EPUB 3 with belongs-to-collection / group-position and no
// calibre:series.
func egEPUB3(t *testing.T, publisher, description, series, position string) []byte {
	t.Helper()
	opf := `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Messiah</dc:title>
    <dc:creator>Frank Herbert</dc:creator>
    <dc:publisher>` + publisher + `</dc:publisher>
    <dc:description>` + description + `</dc:description>
    <meta property="belongs-to-collection">` + series + `</meta>
    <meta property="group-position">` + position + `</meta>
  </metadata>
  <manifest/>
</package>`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct{ name, body string }{
		{"mimetype", "application/epub+zip"},
		{"META-INF/container.xml", `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`},
		{"content.opf", opf},
	} {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type egRow struct {
	Publisher, Description, ISBN10, ISBN13, Language, SeriesName string
	SeriesNumber                                                 *float64
	Categories                                                   []string
	Sources                                                      map[string]string
}

func egLoad(t *testing.T, id int64) egRow {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var r egRow
	var raw []byte
	var pub, desc, i10, i13, lang, ser *string
	if err := pool.QueryRow(ctx,
		`SELECT publisher, description, isbn10, isbn13, language, series_name, series_number::float8, field_sources
		   FROM book_metadata WHERE book_id = $1`, id).
		Scan(&pub, &desc, &i10, &i13, &lang, &ser, &r.SeriesNumber, &raw); err != nil {
		t.Fatal(err)
	}
	for dst, src := range map[*string]*string{&r.Publisher: pub, &r.Description: desc, &r.ISBN10: i10,
		&r.ISBN13: i13, &r.Language: lang, &r.SeriesName: ser} {
		if src != nil {
			*dst = *src
		}
	}
	r.Sources = map[string]string{}
	if err := json.Unmarshal(raw, &r.Sources); err != nil {
		t.Fatal(err)
	}
	r.Categories = rfLoad(t, id).Categories
	return r
}

// wantEmbedded asserts a group's provenance is EMBEDDED. The scanner records
// EMBEDDED as an absent key (00011_metadata.sql: a missing key means EMBEDDED),
// so an absent key or an explicit "EMBEDDED" both qualify; anything else fails.
func (r egRow) wantEmbedded(t *testing.T, label, group string) {
	t.Helper()
	if s, ok := r.Sources[group]; ok && s != "EMBEDDED" {
		t.Errorf("%s: field_sources[%s] = %q, want EMBEDDED", label, group, s)
	}
}

func TestExtractionGapsReachStoredRowsAndSurviveReextract(t *testing.T) {
	e := rfSetup(t, true)
	e.s.Extractors = format.NewRegistry(format.EPUB{}, format.PDF{}, format.MOBI{}, format.AZW3{})
	e.lib.AllowedFormats = append(e.lib.AllowedFormats, domain.FileTypeAZW3)

	mobi, err := os.ReadFile(filepath.Join("..", "format", "testdata", "mobi", "meta-rich.mobi"))
	if err != nil {
		t.Fatal(err)
	}
	rfPut(t, e.root, "Alpha.mobi", mobi, rfBase)
	rfPut(t, e.root, "Beta.azw3", mobi, rfBase)
	rfPut(t, e.root, "Valid.pdf", egPDF("Valid ISBN", egValid13), rfBase)
	rfPut(t, e.root, "Invalid.pdf", egPDF("Invalid ISBN", egBad13), rfBase)
	rfPut(t, e.root, "Messiah.epub", egEPUB3(t, "Pub One", "Desc One", "Dune Chronicles", "2"), rfBase)
	e.scan(t)

	// --- MOBI and AZW3 ---
	for _, sub := range []string{"Alpha.mobi", "Beta.azw3"} {
		r := egLoad(t, e.bookID(t, sub))
		if r.Publisher != "Pub House" || r.Description != "A description" {
			t.Errorf("%s: publisher/description = %q/%q", sub, r.Publisher, r.Description)
		}
		if r.ISBN13 != "9783161484100" || r.ISBN10 != "0306406152" {
			t.Errorf("%s: isbn13/isbn10 = %q/%q", sub, r.ISBN13, r.ISBN10)
		}
		if strings.Join(r.Categories, ";") != "Adventure;Fantasy" { // rfLoad orders by name
			t.Errorf("%s: categories = %v, want Adventure and Fantasy", sub, r.Categories)
		}
		if r.Language != "de" {
			t.Errorf("%s: language = %q, want de", sub, r.Language)
		}
		for _, g := range []string{"publisher", "description", "isbn", "categories", "language"} {
			r.wantEmbedded(t, sub, g)
		}
	}

	// --- PDF ---
	v := egLoad(t, e.bookID(t, "Valid.pdf"))
	if v.ISBN13 != egValid13 {
		t.Errorf("Valid.pdf: isbn13 = %q, want %s", v.ISBN13, egValid13)
	}
	v.wantEmbedded(t, "Valid.pdf", "isbn")
	if bad := egLoad(t, e.bookID(t, "Invalid.pdf")); bad.ISBN13 != "" || bad.ISBN10 != "" {
		t.Errorf("Invalid.pdf: isbn stored %q/%q, want none for a bad checksum", bad.ISBN13, bad.ISBN10)
	}

	// --- EPUB 3 collection ---
	epubID := e.bookID(t, "Messiah.epub")
	ep := egLoad(t, epubID)
	if ep.SeriesName != "Dune Chronicles" || ep.SeriesNumber == nil || *ep.SeriesNumber != 2 {
		t.Errorf("Messiah.epub: series = %q #%v, want Dune Chronicles #2", ep.SeriesName, ep.SeriesNumber)
	}
	ep.wantEmbedded(t, "Messiah.epub", "series")

	// --- re-extract: EPUB (MANUAL publisher, locked series, refreshed description) ---
	rfExec(t, `UPDATE book_metadata SET publisher = 'Manual Pub', series_locked = true,
	             field_sources = field_sources || '{"publisher":"MANUAL"}'::jsonb WHERE book_id = $1`, epubID)
	rfPut(t, e.root, "Messiah.epub", egEPUB3(t, "Pub Two", "Desc Two", "Other Series", "9"), rfBase+100)
	e.scan(t)
	ep = egLoad(t, epubID)
	if ep.Publisher != "Manual Pub" || ep.Sources["publisher"] != "MANUAL" {
		t.Errorf("epub re-extract: publisher = %q (%q), want the MANUAL value kept", ep.Publisher, ep.Sources["publisher"])
	}
	if ep.SeriesName != "Dune Chronicles" || ep.SeriesNumber == nil || *ep.SeriesNumber != 2 {
		t.Errorf("epub re-extract: series = %q #%v, want the locked Dune Chronicles #2 kept", ep.SeriesName, ep.SeriesNumber)
	}
	if ep.Description != "Desc Two" {
		t.Errorf("epub re-extract: description = %q, want the EMBEDDED value refreshed to Desc Two", ep.Description)
	}

	// --- re-extract: MOBI (same bytes, new mtime; stale EMBEDDED description restored) ---
	mobiID := e.bookID(t, "Alpha.mobi")
	rfExec(t, `UPDATE book_metadata SET publisher = 'Manual Pub', language = 'fr', language_locked = true,
	             description = 'stale', field_sources = field_sources || '{"publisher":"MANUAL"}'::jsonb WHERE book_id = $1`, mobiID)
	rfSetMtime(t, e.root, "Alpha.mobi", rfBase+200)
	e.scan(t)
	m := egLoad(t, mobiID)
	if m.Publisher != "Manual Pub" || m.Sources["publisher"] != "MANUAL" {
		t.Errorf("mobi re-extract: publisher = %q (%q), want the MANUAL value kept", m.Publisher, m.Sources["publisher"])
	}
	if m.Language != "fr" {
		t.Errorf("mobi re-extract: language = %q, want the locked fr kept", m.Language)
	}
	if m.Description != "A description" {
		t.Errorf("mobi re-extract: description = %q, want the EMBEDDED value refreshed to %q", m.Description, "A description")
	}
	if !slices.Equal(m.Categories, []string{"Adventure", "Fantasy"}) {
		t.Errorf("mobi re-extract: categories = %v", m.Categories)
	}
}
