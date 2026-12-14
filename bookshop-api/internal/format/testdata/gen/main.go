// Command gen regenerates the self-authored format fixtures under
// internal/format/testdata. Run from bookshop-api:
//
//	go run ./internal/format/testdata/gen
//
// Requires a 7z/7za/7zr CLI on PATH for the CB7 fixtures. All content is
// original tiny test text; no third-party material is embedded.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

var root = "internal/format/testdata"

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func write(rel string, b []byte) {
	p := filepath.Join(root, rel)
	must(os.MkdirAll(filepath.Dir(p), 0o755))
	must(os.WriteFile(p, b, 0o644))
}

func pngBytes(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	must(png.Encode(&b, img))
	return b.Bytes()
}

func jpegBytes(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	must(jpeg.Encode(&b, img, &jpeg.Options{Quality: 50}))
	return b.Bytes()
}

// ---------------------------------------------------------------- FB2

func fb2() {
	cover := base64.StdEncoding.EncodeToString(pngBytes(color.RGBA{200, 30, 30, 255}))
	write("fb2/test-book-one.fb2", []byte(`<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">
<description>
<title-info>
<genre>sf</genre>
<author><first-name>Fixture</first-name><middle-name>Q.</middle-name><last-name>Author</last-name></author>
<author><first-name>Second</first-name><last-name>Writer</last-name></author>
<book-title>Test Book One</book-title>
<annotation><p>A tiny self-authored fixture.</p></annotation>
<date>2020</date>
<coverpage><image l:href="#cover.png"/></coverpage>
<lang>en</lang>
<sequence name="Fixture Saga" number="1"/>
</title-info>
<document-info><author><nickname>gen</nickname></author><date>2020-01-01</date><id>fixture-fb2-1</id><version>1.0</version></document-info>
</description>
<body><section><title><p>Chapter 1</p></title><p>Hello fixture.</p></section></body>
<binary id="cover.png" content-type="image/png">`+cover+`</binary>
</FictionBook>
`))
	// Second: windows-1251 encoded, Cyrillic metadata, no cover, no series.
	// Build cp1251 bytes manually: а..я = 0xE0..0xFF, Тест chars handled below.
	cp := func(s string) []byte {
		var out []byte
		for _, r := range s {
			switch {
			case r >= 'а' && r <= 'я':
				out = append(out, byte(0xE0+(r-'а')))
			case r >= 'А' && r <= 'Я':
				out = append(out, byte(0xC0+(r-'А')))
			case r < 128:
				out = append(out, byte(r))
			default:
				panic("unsupported rune")
			}
		}
		return out
	}
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="windows-1251"?>` + "\n")
	b.WriteString(`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><description><title-info><genre>prose</genre><author><first-name>`)
	b.Write(cp("Иван"))
	b.WriteString(`</first-name><last-name>`)
	b.Write(cp("Тестов"))
	b.WriteString(`</last-name></author><book-title>`)
	b.Write(cp("Тестовая книга два"))
	b.WriteString(`</book-title><lang>ru</lang></title-info></description><body><section><p>`)
	b.Write(cp("Привет"))
	b.WriteString(`</p></section></body></FictionBook>` + "\n")
	write("fb2/test-book-two-cp1251.fb2", b.Bytes())
}

// ---------------------------------------------------------------- MOBI / AZW3

type exth struct {
	typ  uint32
	data []byte
}

func buildEXTH(recs []exth) []byte {
	var body bytes.Buffer
	for _, r := range recs {
		binary.Write(&body, binary.BigEndian, r.typ)
		binary.Write(&body, binary.BigEndian, uint32(8+len(r.data)))
		body.Write(r.data)
	}
	total := 12 + body.Len()
	pad := (4 - total%4) % 4
	var out bytes.Buffer
	out.WriteString("EXTH")
	binary.Write(&out, binary.BigEndian, uint32(total+pad))
	binary.Write(&out, binary.BigEndian, uint32(len(recs)))
	out.Write(body.Bytes())
	out.Write(make([]byte, pad))
	return out.Bytes()
}

// record0 builds a PalmDOC + MOBI header + EXTH + full name record.
func record0(version uint32, encryption uint16, textLen uint32, textRecs uint16, title string, recs []exth) []byte {
	const mobiLen = 232
	ex := buildEXTH(recs)
	nameOff := 16 + mobiLen + len(ex)
	var b bytes.Buffer
	be := binary.BigEndian
	// PalmDOC header
	binary.Write(&b, be, uint16(1)) // no compression
	binary.Write(&b, be, uint16(0))
	binary.Write(&b, be, textLen)
	binary.Write(&b, be, textRecs)
	binary.Write(&b, be, uint16(4096))
	binary.Write(&b, be, encryption) // offset 0x0C
	binary.Write(&b, be, uint16(0))
	// MOBI header (starts at 16)
	m := make([]byte, mobiLen)
	copy(m[0:], "MOBI")
	be.PutUint32(m[0x04:], mobiLen)
	be.PutUint32(m[0x08:], 2) // mobi type: book
	be.PutUint32(m[0x0C:], 65001)
	be.PutUint32(m[0x10:], 0xCAFEF00D)
	be.PutUint32(m[0x14:], version)
	for off := 0x18; off < 0x40; off += 4 {
		be.PutUint32(m[off:], 0xFFFFFFFF)
	}
	be.PutUint32(m[0x44:], uint32(nameOff))
	be.PutUint32(m[0x48:], uint32(len(title)))
	be.PutUint32(m[0x4C:], 9) // locale en
	be.PutUint32(m[0x58:], version)
	be.PutUint32(m[0x5C:], 0xFFFFFFFF) // first image
	be.PutUint32(m[0x70:], 0x40)       // EXTH present
	b.Write(m)
	b.Write(ex)
	b.WriteString(title)
	b.Write(make([]byte, 4)) // trailing pad
	return b.Bytes()
}

func palmdb(name string, records [][]byte) []byte {
	var b bytes.Buffer
	be := binary.BigEndian
	n := make([]byte, 32)
	copy(n, name)
	b.Write(n)
	binary.Write(&b, be, uint16(0))
	binary.Write(&b, be, uint16(0))
	ts := uint32(1577836800) // 2020-01-01 UTC, deterministic
	binary.Write(&b, be, ts)
	binary.Write(&b, be, ts)
	binary.Write(&b, be, uint32(0))
	binary.Write(&b, be, uint32(0))
	binary.Write(&b, be, uint32(0))
	binary.Write(&b, be, uint32(0))
	b.WriteString("BOOK")
	b.WriteString("MOBI")
	binary.Write(&b, be, uint32(2*len(records)-1))
	binary.Write(&b, be, uint32(0))
	binary.Write(&b, be, uint16(len(records)))
	off := 78 + 8*len(records) + 2
	for i, r := range records {
		binary.Write(&b, be, uint32(off))
		binary.Write(&b, be, uint32(2*i)) // attr 0, uid
		off += len(r)
	}
	b.Write([]byte{0, 0})
	for _, r := range records {
		b.Write(r)
	}
	return b.Bytes()
}

func html(title string) []byte {
	return []byte("<html><head><title>" + title + "</title></head><body><h1>" + title + "</h1><p>Hello fixture.</p></body></html>")
}

func s(v string) []byte { return []byte(v) }

func mobiFile(version uint32, enc uint16, title string, authors []string, lang, pub, desc string) []byte {
	text := html(title)
	var recs []exth
	for _, a := range authors {
		recs = append(recs, exth{100, s(a)})
	}
	recs = append(recs, exth{101, s(pub)}, exth{103, s(desc)}, exth{106, s("2020-01-01")}, exth{503, s(title)}, exth{524, s(lang)})
	r0 := record0(version, enc, uint32(len(text)), 1, title, recs)
	return palmdb(title, [][]byte{r0, text})
}

func mobi() {
	write("mobi/test-book-one.mobi", mobiFile(6, 0, "Test Book One", []string{"Fixture Author"}, "en", "Fixture Press", "Tiny MOBI fixture."))
	write("mobi/test-book-two.mobi", mobiFile(6, 0, "Test Book Two", []string{"Fixture Author", "Second Writer"}, "de", "Fixture Press", "Second MOBI fixture with two authors."))
}

func azw3() {
	write("azw3/test-book-one.azw3", mobiFile(8, 0, "Test Book One KF8", []string{"Fixture Author"}, "en", "Fixture Press", "Pure KF8 (version 8) fixture."))
	// Hybrid: MOBI6 part + BOUNDARY + KF8 part; EXTH 121 = KF8 record0 index (3).
	t6 := html("Test Book Two")
	t8 := html("Test Book Two KF8")
	ra := func(title string, extra []exth) []exth {
		return append([]exth{{100, s("Fixture Author")}, {503, s(title)}, {524, s("fr")}}, extra...)
	}
	b121 := make([]byte, 4)
	binary.BigEndian.PutUint32(b121, 3)
	r0a := record0(6, 0, uint32(len(t6)), 1, "Test Book Two", ra("Test Book Two", []exth{{121, b121}}))
	r0b := record0(8, 0, uint32(len(t8)), 1, "Test Book Two KF8", ra("Test Book Two KF8", nil))
	write("azw3/test-book-two-hybrid.azw3", palmdb("Test Book Two", [][]byte{r0a, t6, s("BOUNDARY"), r0b, t8}))
}

// ---------------------------------------------------------------- CB7

func find7z() string {
	for _, n := range []string{"7z", "7za", "7zr"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	fmt.Fprintln(os.Stderr, "gen: no 7z/7za/7zr on PATH")
	os.Exit(1)
	return ""
}

func cb7One(out string, files map[string][]byte) {
	tmp, err := os.MkdirTemp("", "cb7")
	must(err)
	defer os.RemoveAll(tmp)
	ts := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for n, d := range files {
		p := filepath.Join(tmp, n)
		must(os.WriteFile(p, d, 0o644))
		must(os.Chtimes(p, ts, ts))
	}
	abs, err := filepath.Abs(filepath.Join(root, out))
	must(err)
	must(os.MkdirAll(filepath.Dir(abs), 0o755))
	os.Remove(abs)
	cmd := exec.Command(find7z(), "a", "-t7z", "-mx=1", "-bd", abs, ".")
	cmd.Dir = tmp
	o, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Fprintln(os.Stderr, string(o))
		must(err)
	}
}

func cb7() {
	cb7One("cb7/test-comic-one.cb7", map[string][]byte{
		"001.png": pngBytes(color.RGBA{255, 0, 0, 255}),
		"002.png": pngBytes(color.RGBA{0, 255, 0, 255}),
		"003.jpg": jpegBytes(color.RGBA{0, 0, 255, 255}),
		"ComicInfo.xml": s(`<?xml version="1.0" encoding="utf-8"?>
<ComicInfo xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">
  <Title>Test Comic One</Title>
  <Series>Fixture Comics</Series>
  <Number>1</Number>
  <Writer>Fixture Author</Writer>
  <Penciller>Fixture Artist</Penciller>
  <Year>2020</Year>
  <LanguageISO>en</LanguageISO>
  <PageCount>3</PageCount>
</ComicInfo>
`),
	})
	cb7One("cb7/test-comic-two.cb7", map[string][]byte{
		"page01.jpg": jpegBytes(color.RGBA{250, 250, 0, 255}),
		"page02.jpg": jpegBytes(color.RGBA{0, 250, 250, 255}),
		"ComicInfo.xml": s(`<?xml version="1.0" encoding="utf-8"?>
<ComicInfo>
  <Title>Test Comic Two</Title>
  <Series>Fixture Comics</Series>
  <Number>2</Number>
  <Writer>Fixture Author</Writer>
  <Writer>Second Writer</Writer>
  <Year>2021</Year>
  <LanguageISO>ja</LanguageISO>
  <Manga>YesAndRightToLeft</Manga>
  <PageCount>2</PageCount>
</ComicInfo>
`),
	})
}

// ---------------------------------------------------------------- EPUB (DRM)

func epub(path, uid, title string, encXML string, font []byte) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte, store bool) {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}
		if store {
			h.Method = zip.Store
		}
		w, err := zw.CreateHeader(h)
		must(err)
		_, err = w.Write(data)
		must(err)
	}
	add("mimetype", s("application/epub+zip"), true)
	add("META-INF/container.xml", s(`<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`), false)
	if encXML != "" {
		add("META-INF/encryption.xml", s(encXML), false)
	}
	manifestFont := ""
	if font != nil {
		manifestFont = `<item id="f1" href="fonts/font.otf" media-type="application/vnd.ms-opentype"/>`
	}
	add("OEBPS/content.opf", s(`<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>`+title+`</dc:title><dc:creator>Fixture Author</dc:creator><dc:language>en</dc:language><dc:identifier id="uid">`+uid+`</dc:identifier></metadata>
<manifest><item id="c1" href="chapter1.xhtml" media-type="application/xhtml+xml"/>`+manifestFont+`</manifest>
<spine><itemref idref="c1"/></spine></package>`), false)
	add("OEBPS/chapter1.xhtml", s(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>`+title+`</title></head><body><p>Hello fixture.</p></body></html>`), false)
	if font != nil {
		add("OEBPS/fonts/font.otf", font, false)
	}
	must(zw.Close())
	return buf.Bytes()
}

// idpfObfuscate XORs the first 1040 bytes with the SHA-1 of the identifier.
func idpfObfuscate(data []byte, uid string) []byte {
	key := sha1.Sum([]byte(uid))
	out := append([]byte(nil), data...)
	for i := 0; i < 1040 && i < len(out); i++ {
		out[i] ^= key[i%20]
	}
	return out
}

func drm() {
	const encHead = `<?xml version="1.0" encoding="UTF-8"?>
<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#">`
	// Content-encrypted EPUB (marks DRM): chapter XHTML referenced.
	write("drm/epub-content-encrypted.epub", epub("", "urn:uuid:fixture-drm-content", "DRM Content Epub", encHead+`
<enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/><enc:CipherData><enc:CipherReference URI="OEBPS/chapter1.xhtml"/></enc:CipherData></enc:EncryptedData>
</encryption>`, nil))
	// Font-only obfuscation EPUB (NOT DRM).
	font := make([]byte, 2048)
	rand.New(rand.NewSource(7)).Read(font)
	uid := "urn:uuid:fixture-font-only"
	write("drm/epub-font-obfuscation-only.epub", epub("", uid, "Font Obfuscation Epub", encHead+`
<enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.idpf.org/2008/embedding"/><enc:CipherData><enc:CipherReference URI="OEBPS/fonts/font.otf"/></enc:CipherData></enc:EncryptedData>
</encryption>`, idpfObfuscate(font, uid)))
	// MOBI with Mobipocket encryption (2) and old-style (1).
	write("drm/mobi-encrypted-type2.mobi", mobiFile(6, 2, "DRM Mobi Two", []string{"Fixture Author"}, "en", "Fixture Press", "Encryption type 2."))
	write("drm/mobi-encrypted-type1.mobi", mobiFile(6, 1, "DRM Mobi One", []string{"Fixture Author"}, "en", "Fixture Press", "Encryption type 1."))
}

// ---------------------------------------------------------------- hostile

func hostile() {
	trunc := func(src, dst string, n int) {
		b, err := os.ReadFile(filepath.Join(root, src))
		must(err)
		if n > len(b) {
			n = len(b) / 2
		}
		write(dst, b[:n])
	}
	trunc("mobi/test-book-one.mobi", "hostile/truncated-header.mobi", 60) // inside PalmDB header
	trunc("mobi/test-book-two.mobi", "hostile/truncated-record0.mobi", 140)
	trunc("azw3/test-book-one.azw3", "hostile/truncated.azw3", 200)
	trunc("fb2/test-book-one.fb2", "hostile/truncated.fb2", 400)
	trunc("cb7/test-comic-one.cb7", "hostile/truncated.cb7", 40)
	trunc("drm/epub-content-encrypted.epub", "hostile/truncated.epub", 300)
	r := rand.New(rand.NewSource(42))
	for _, ext := range []string{"mobi", "azw3", "fb2", "cb7", "epub"} {
		g := make([]byte, 2048)
		r.Read(g)
		write("hostile/garbage."+ext, g)
	}
	write("hostile/empty.mobi", nil)
}

func main() {
	fb2()
	mobi()
	azw3()
	cb7()
	drm()
	hostile()
}
