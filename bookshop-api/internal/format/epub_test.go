package format

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
)

// buildEPUB assembles a real EPUB container in memory: a zip with
// META-INF/container.xml pointing at an OPF package document.
func buildEPUB(t *testing.T, opfPath, opf string, extra map[string][]byte) ([]byte, int64) {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	write := func(name string, body []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}

	write("mimetype", []byte("application/epub+zip"))
	if opfPath != "" {
		write("META-INF/container.xml", []byte(`<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="`+opfPath+`" media-type="application/oebps-package+xml"/></rootfiles>
</container>`))
	}
	if opf != "" {
		path := opfPath
		if path == "" {
			path = "content.opf"
		}
		write(path, []byte(opf))
	}
	for name, body := range extra {
		write(name, body)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), int64(buf.Len())
}

const fullOPF = `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Dune</dc:title>
    <dc:title>A Novel</dc:title>
    <dc:creator opf:role="aut">Frank Herbert</dc:creator>
    <dc:description>A desert planet.</dc:description>
    <dc:publisher>Chilton Books</dc:publisher>
    <dc:date>1965-08-01</dc:date>
    <dc:language>en-GB</dc:language>
    <dc:identifier opf:scheme="ISBN">978-0-441-01359-3</dc:identifier>
    <dc:subject>Science Fiction</dc:subject>
    <dc:subject>Classics</dc:subject>
    <meta name="calibre:series" content="Dune Chronicles"/>
    <meta name="calibre:series_index" content="1.0"/>
    <meta name="cover" content="cover-img"/>
  </metadata>
  <manifest>
    <item id="cover-img" href="images/cover.png" media-type="image/png"/>
  </manifest>
</package>`

func TestEPUBExtract(t *testing.T) {
	data, size := buildEPUB(t, "OEBPS/content.opf", fullOPF, nil)

	m, err := EPUB{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}

	if m.Title != "Dune" {
		t.Errorf("title = %q, want Dune", m.Title)
	}
	if m.Subtitle != "A Novel" {
		t.Errorf("subtitle = %q, want A Novel", m.Subtitle)
	}
	if len(m.Authors) != 1 || m.Authors[0] != "Frank Herbert" {
		t.Errorf("authors = %v", m.Authors)
	}
	if m.Publisher != "Chilton Books" {
		t.Errorf("publisher = %q", m.Publisher)
	}
	if m.SeriesName != "Dune Chronicles" {
		t.Errorf("series = %q", m.SeriesName)
	}
	if m.SeriesNumber == nil || *m.SeriesNumber != 1.0 {
		t.Errorf("seriesNumber = %v", m.SeriesNumber)
	}
	// A BCP-47 tag reduces to its primary subtag so en-GB and en filter together.
	if m.Language != "en" {
		t.Errorf("language = %q, want en (normalized from en-GB)", m.Language)
	}
	// The hyphenated ISBN must be recognized by digit count, not by the
	// unreliable scheme attribute.
	if m.ISBN13 != "9780441013593" {
		t.Errorf("isbn13 = %q", m.ISBN13)
	}
	if len(m.Categories) != 2 {
		t.Errorf("categories = %v", m.Categories)
	}
	if m.PublishedAt == nil || m.PublishedAt.Year() != 1965 {
		t.Errorf("publishedAt = %v", m.PublishedAt)
	}
}

// EPUB 3 records the series as belongs-to-collection instead of the Calibre
// meta; both appear in real libraries.
func TestEPUBExtractEPUB3Collection(t *testing.T) {
	const opf = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Messiah</dc:title>
    <meta property="belongs-to-collection">Dune Chronicles</meta>
    <meta property="group-position">2</meta>
  </metadata>
  <manifest/>
</package>`

	data, size := buildEPUB(t, "content.opf", opf, nil)
	m, err := EPUB{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if m.SeriesName != "Dune Chronicles" {
		t.Errorf("series = %q", m.SeriesName)
	}
	if m.SeriesNumber == nil || *m.SeriesNumber != 2 {
		t.Errorf("seriesNumber = %v", m.SeriesNumber)
	}
}

// Manifest hrefs are relative to the OPF's directory, not the archive root.
// Missing this yields no cover, silently, for every EPUB with a nested OPF —
// which is most of them.
func TestEPUBCoverResolvesRelativeToOPFDirectory(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n-fake-image-bytes")
	data, size := buildEPUB(t, "OEBPS/content.opf", fullOPF,
		map[string][]byte{"OEBPS/images/cover.png": png})

	cover, err := EPUB{}.Cover(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cover.Data, png) {
		t.Errorf("cover data = %q", cover.Data)
	}
	if cover.ContentType != "image/png" {
		t.Errorf("contentType = %q", cover.ContentType)
	}
}

func TestEPUBCoverMissing(t *testing.T) {
	data, size := buildEPUB(t, "OEBPS/content.opf", fullOPF, nil)

	if _, err := (EPUB{}).Cover(context.Background(), bytes.NewReader(data), size); err == nil {
		t.Fatal("expected an error when the cover item is not in the archive")
	}
}

// A hand-assembled EPUB may lack META-INF/container.xml. Falling back to any
// .opf recovers metadata that would otherwise be lost.
func TestEPUBFallsBackToAnyOPF(t *testing.T) {
	data, size := buildEPUB(t, "", fullOPF, nil)

	m, err := EPUB{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "Dune" {
		t.Errorf("title = %q", m.Title)
	}
}

// A file that is not a zip must produce an error, not a panic: the scanner
// walks whatever the user's disk contains.
func TestEPUBRejectsNonArchive(t *testing.T) {
	data := []byte("this is not a zip file at all")
	if _, err := (EPUB{}).Extract(context.Background(), bytes.NewReader(data), int64(len(data))); err == nil {
		t.Fatal("expected an error for a non-archive")
	}
}

// An EPUB with a container but no usable metadata yields an empty Metadata,
// not an error: the scanner falls back to the filename.
func TestEPUBEmptyMetadataIsNotAnError(t *testing.T) {
	const opf = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf"><metadata/><manifest/></package>`

	data, size := buildEPUB(t, "content.opf", opf, nil)
	m, err := EPUB{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatalf("empty metadata must not be an error: %v", err)
	}
	if !m.Empty() {
		t.Errorf("expected empty metadata, got %+v", m)
	}
}

const drmTestOPF = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Locked Book</dc:title>
    <dc:creator>Some Author</dc:creator>
    <meta name="cover" content="cover-img"/>
  </metadata>
  <manifest>
    <item id="cover-img" href="images/cover.png" media-type="image/png"/>
    <item id="f1" href="fonts/a.bin" media-type="application/vnd.ms-opentype"/>
  </manifest>
</package>`

func encXML(alg, uri string) []byte {
	return []byte(`<?xml version="1.0"?>
<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#">
<enc:EncryptedData><enc:EncryptionMethod Algorithm="` + alg + `"/><enc:CipherData><enc:CipherReference URI="` + uri + `"/></enc:CipherData></enc:EncryptedData>
</encryption>`)
}

func TestEPUBDRMFixtures(t *testing.T) {
	tests := []struct {
		file  string
		title string
		drm   bool
	}{
		{"testdata/drm/epub-content-encrypted.epub", "DRM Content Epub", true},
		{"testdata/drm/epub-font-obfuscation-only.epub", "Font Obfuscation Epub", false},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			data, err := os.ReadFile(tt.file)
			if err != nil {
				t.Fatal(err)
			}
			m, err := (EPUB{}).Extract(context.Background(), bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if m.DRMProtected != tt.drm {
				t.Errorf("DRMProtected = %v, want %v", m.DRMProtected, tt.drm)
			}
			if m.Title != tt.title {
				t.Errorf("Title = %q, want %q", m.Title, tt.title)
			}
		})
	}
}

func TestEPUBDRMDetection(t *testing.T) {
	const aes = "http://www.w3.org/2001/04/xmlenc#aes128-cbc"
	tests := []struct {
		name  string
		extra map[string][]byte
		drm   bool
	}{
		{"rights.xml (ADEPT)", map[string][]byte{"META-INF/rights.xml": []byte("<rights/>")}, true},
		{"content doc with AES", map[string][]byte{"META-INF/encryption.xml": encXML(aes, "OEBPS/ch1.xhtml")}, true},
		{"content doc with obfuscation alg", map[string][]byte{"META-INF/encryption.xml": encXML(algIDPFFontObfuscation, "OEBPS/ch1.xhtml")}, false},
		{"adobe obfuscation", map[string][]byte{"META-INF/encryption.xml": encXML(algAdobeFontObfuscation, "OEBPS/fonts/a.ttf")}, false},
		{"font by extension, AES", map[string][]byte{"META-INF/encryption.xml": encXML(aes, "OEBPS/fonts/a.woff2")}, false},
		{"font by manifest media-type, AES", map[string][]byte{"META-INF/encryption.xml": encXML(aes, "OEBPS/fonts/a.bin")}, false},
		{"image with AES (manifest says image)", map[string][]byte{"META-INF/encryption.xml": encXML(aes, "OEBPS/images/cover.png")}, true},
		{"malformed encryption.xml", map[string][]byte{"META-INF/encryption.xml": []byte("<encryption><oops")}, false},
		{"no encryption", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, size := buildEPUB(t, "OEBPS/content.opf", drmTestOPF, tt.extra)
			m, err := (EPUB{}).Extract(context.Background(), bytes.NewReader(data), size)
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if m.DRMProtected != tt.drm {
				t.Errorf("DRMProtected = %v, want %v", m.DRMProtected, tt.drm)
			}
			if m.Title != "Locked Book" || len(m.Authors) != 1 {
				t.Errorf("metadata not extracted: %+v", m)
			}
		})
	}
}

func TestEPUBEncryptedCoverIsSkipped(t *testing.T) {
	png := []byte("\x89PNG not really")
	enc := encXML("http://www.w3.org/2001/04/xmlenc#aes128-cbc", "OEBPS/images/cover.png")

	data, size := buildEPUB(t, "OEBPS/content.opf", drmTestOPF, map[string][]byte{
		"OEBPS/images/cover.png":  png,
		"META-INF/encryption.xml": enc,
	})
	if _, err := (EPUB{}).Cover(context.Background(), bytes.NewReader(data), size); !errors.Is(err, ErrNoMetadata) {
		t.Fatalf("encrypted cover: err = %v, want ErrNoMetadata", err)
	}

	// Control: the same cover without encryption.xml is returned.
	data, size = buildEPUB(t, "OEBPS/content.opf", drmTestOPF, map[string][]byte{"OEBPS/images/cover.png": png})
	c, err := (EPUB{}).Cover(context.Background(), bytes.NewReader(data), size)
	if err != nil || !bytes.Equal(c.Data, png) {
		t.Fatalf("plain cover: %v %v", c, err)
	}
}

func extractEPUBMetas(t *testing.T, metas string) Metadata {
	t.Helper()
	opf := `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Book</dc:title>` + metas + `
  </metadata>
  <manifest/>
</package>`
	data, size := buildEPUB(t, "content.opf", opf, nil)
	m, err := EPUB{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEPUBSeriesCollections(t *testing.T) {
	tests := []struct {
		name     string
		metas    string
		wantName string
		wantNum  *float64
	}{
		{"series with position", `
<meta property="belongs-to-collection" id="c1">Dune Chronicles</meta>
<meta refines="#c1" property="collection-type">series</meta>
<meta refines="#c1" property="group-position">3</meta>`, "Dune Chronicles", new(float64(3))},
		{"set is not a series", `
<meta property="belongs-to-collection" id="c1">Box Set</meta>
<meta refines="#c1" property="collection-type">set</meta>
<meta refines="#c1" property="group-position">1</meta>`, "", nil},
		{"missing position", `
<meta property="belongs-to-collection" id="c1">Dune Chronicles</meta>
<meta refines="#c1" property="collection-type">series</meta>`, "Dune Chronicles", nil},
		{"fractional position", `
<meta property="belongs-to-collection" id="c1">Saga</meta>
<meta refines="#c1" property="collection-type">series</meta>
<meta refines="#c1" property="group-position">1.5</meta>`, "Saga", new(1.5)},
		{"set skipped, series chosen", `
<meta property="belongs-to-collection" id="c1">Box Set</meta>
<meta refines="#c1" property="collection-type">set</meta>
<meta property="belongs-to-collection" id="c2">Real Series</meta>
<meta refines="#c2" property="collection-type">series</meta>
<meta refines="#c2" property="group-position">4</meta>`, "Real Series", new(float64(4))},
		{"position of other collection ignored", `
<meta property="belongs-to-collection" id="c1">Box Set</meta>
<meta refines="#c1" property="collection-type">set</meta>
<meta refines="#c1" property="group-position">9</meta>
<meta property="belongs-to-collection" id="c2">Real Series</meta>
<meta refines="#c2" property="collection-type">series</meta>`, "Real Series", nil},
		{"calibre wins over collection", `
<meta name="calibre:series" content="Calibre Series"/>
<meta name="calibre:series_index" content="2.0"/>
<meta property="belongs-to-collection" id="c1">Other</meta>
<meta refines="#c1" property="collection-type">series</meta>
<meta refines="#c1" property="group-position">7</meta>`, "Calibre Series", new(float64(2))},
		{"calibre wins when listed after collection", `
<meta property="belongs-to-collection" id="c1">Other</meta>
<meta refines="#c1" property="collection-type">series</meta>
<meta refines="#c1" property="group-position">7</meta>
<meta name="calibre:series" content="Calibre Series"/>`, "Calibre Series", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := extractEPUBMetas(t, tt.metas)
			if m.SeriesName != tt.wantName {
				t.Errorf("series = %q, want %q", m.SeriesName, tt.wantName)
			}
			switch {
			case tt.wantNum == nil && m.SeriesNumber != nil:
				t.Errorf("seriesNumber = %v, want nil", *m.SeriesNumber)
			case tt.wantNum != nil && (m.SeriesNumber == nil || *m.SeriesNumber != *tt.wantNum):
				t.Errorf("seriesNumber = %v, want %v", m.SeriesNumber, *tt.wantNum)
			}
		})
	}
}

//go:fix inline
func f64(v float64) *float64 { return new(v) }
