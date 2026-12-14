package format

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func mobiFixture(t *testing.T, rel string) *bytes.Reader {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", rel))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(b)
}

// buildCoverMOBI assembles a minimal PalmDB MOBI/KF8 file whose cover record
// is a real PNG, referenced via MOBI first-image + EXTH 201. The committed
// fixtures carry no cover, so the cover path is exercised with this builder.
func buildCoverMOBI(t *testing.T, version uint32, enc uint16, title string) []byte {
	t.Helper()
	be := binary.BigEndian

	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			img.Set(x, y, color.RGBA{30, 90, 200, 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	text := []byte("<html><body>cover fixture</body></html>")

	exth := func(recs map[uint32][]byte, order []uint32) []byte {
		var body bytes.Buffer
		for _, k := range order {
			binary.Write(&body, be, k)
			binary.Write(&body, be, uint32(8+len(recs[k])))
			body.Write(recs[k])
		}
		total := 12 + body.Len()
		pad := (4 - total%4) % 4
		var out bytes.Buffer
		out.WriteString("EXTH")
		binary.Write(&out, be, uint32(total+pad))
		binary.Write(&out, be, uint32(len(order)))
		out.Write(body.Bytes())
		out.Write(make([]byte, pad))
		return out.Bytes()
	}
	off0 := make([]byte, 4) // cover offset 0 relative to first image (record 2)
	ex := exth(map[uint32][]byte{
		100: []byte("Cover Author"), 524: []byte("en-GB"), 201: off0,
	}, []uint32{100, 524, 201})

	const mobiLen = 232
	nameOff := 16 + mobiLen + len(ex)
	var r0 bytes.Buffer
	binary.Write(&r0, be, uint16(1))
	binary.Write(&r0, be, uint16(0))
	binary.Write(&r0, be, uint32(len(text)))
	binary.Write(&r0, be, uint16(1))
	binary.Write(&r0, be, uint16(4096))
	binary.Write(&r0, be, enc)
	binary.Write(&r0, be, uint16(0))
	h := make([]byte, mobiLen)
	copy(h, "MOBI")
	be.PutUint32(h[0x04:], mobiLen)
	be.PutUint32(h[0x08:], 2)
	be.PutUint32(h[0x0C:], 65001)
	be.PutUint32(h[0x14:], version)
	for o := 0x18; o < 0x40; o += 4 {
		be.PutUint32(h[o:], 0xFFFFFFFF)
	}
	be.PutUint32(h[0x44:], uint32(nameOff))
	be.PutUint32(h[0x48:], uint32(len(title)))
	be.PutUint32(h[0x58:], version)
	be.PutUint32(h[0x5C:], 2) // first image record
	be.PutUint32(h[0x70:], 0x40)
	r0.Write(h)
	r0.Write(ex)
	r0.WriteString(title)
	r0.Write(make([]byte, 4))

	records := [][]byte{r0.Bytes(), text, pngBuf.Bytes()}
	var f bytes.Buffer
	n := make([]byte, 32)
	copy(n, title)
	f.Write(n)
	f.Write(make([]byte, 4))
	binary.Write(&f, be, uint32(1577836800))
	binary.Write(&f, be, uint32(1577836800))
	f.Write(make([]byte, 16)) // backup date, modification number, app/sort info
	f.WriteString("BOOKMOBI")
	binary.Write(&f, be, uint32(2*len(records)-1))
	binary.Write(&f, be, uint32(0))
	binary.Write(&f, be, uint16(len(records)))
	off := 78 + 8*len(records) + 2
	for i, r := range records {
		binary.Write(&f, be, uint32(off))
		binary.Write(&f, be, uint32(2*i))
		off += len(r)
	}
	f.Write([]byte{0, 0})
	for _, r := range records {
		f.Write(r)
	}
	return f.Bytes()
}

type mobiExtractor interface {
	Extractor
}

func TestMOBIExtract(t *testing.T) {
	tests := []struct {
		name    string
		ex      mobiExtractor
		ft      domain.FileType
		file    string
		title   string
		authors []string
		lang    string
		pub     string
	}{
		{"mobi one", MOBI{}, domain.FileTypeMOBI, "mobi/test-book-one.mobi", "Test Book One", []string{"Fixture Author"}, "en", "Fixture Press"},
		{"mobi two authors", MOBI{}, domain.FileTypeMOBI, "mobi/test-book-two.mobi", "Test Book Two", []string{"Fixture Author", "Second Writer"}, "de", "Fixture Press"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ex.FileType() != tc.ft {
				t.Fatalf("FileType = %q, want %q", tc.ex.FileType(), tc.ft)
			}
			r := mobiFixture(t, tc.file)
			m, err := tc.ex.Extract(context.Background(), r, r.Size())
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if m.Title != tc.title {
				t.Errorf("title = %q, want %q", m.Title, tc.title)
			}
			if strings.Join(m.Authors, ";") != strings.Join(tc.authors, ";") {
				t.Errorf("authors = %q, want %q", m.Authors, tc.authors)
			}
			if m.Language != tc.lang {
				t.Errorf("language = %q, want %q", m.Language, tc.lang)
			}
			if m.Publisher != tc.pub {
				t.Errorf("publisher = %q, want %q", m.Publisher, tc.pub)
			}
			if m.PublishedAt == nil || m.PublishedAt.Year() != 2020 {
				t.Errorf("publishedAt = %v, want 2020", m.PublishedAt)
			}
			if m.DRMProtected {
				t.Error("DRMProtected = true, want false")
			}
		})
	}
}

func TestAZW3Extract(t *testing.T) {
	tests := []struct {
		name, file, title, lang string
	}{
		{"pure kf8", "azw3/test-book-one.azw3", "Test Book One KF8", "en"},
		{"hybrid", "azw3/test-book-two-hybrid.azw3", "Test Book Two", "fr"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ex := AZW3{}
			if ex.FileType() != domain.FileTypeAZW3 {
				t.Fatalf("FileType = %q", ex.FileType())
			}
			r := mobiFixture(t, tc.file)
			m, err := ex.Extract(context.Background(), r, r.Size())
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if m.Title != tc.title {
				t.Errorf("title = %q, want %q", m.Title, tc.title)
			}
			if len(m.Authors) != 1 || m.Authors[0] != "Fixture Author" {
				t.Errorf("authors = %q", m.Authors)
			}
			if m.Language != tc.lang {
				t.Errorf("language = %q, want %q", m.Language, tc.lang)
			}
			if m.DRMProtected {
				t.Error("DRMProtected = true, want false")
			}
			// No cover record in these fixtures.
			if _, err := ex.Cover(context.Background(), r, r.Size()); !errors.Is(err, ErrNoMetadata) {
				t.Errorf("Cover err = %v, want ErrNoMetadata", err)
			}
		})
	}
}

func TestMOBIDRMFlag(t *testing.T) {
	for _, file := range []string{"drm/mobi-encrypted-type1.mobi", "drm/mobi-encrypted-type2.mobi"} {
		t.Run(file, func(t *testing.T) {
			r := mobiFixture(t, file)
			m, err := MOBI{}.Extract(context.Background(), r, r.Size())
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if !m.DRMProtected {
				t.Error("DRMProtected = false, want true")
			}
			if m.Title == "" {
				t.Error("metadata must still be extracted from DRM files")
			}
		})
	}
}

func TestMOBIAndAZW3Cover(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ex      Extractor
		version uint32
	}{
		{"mobi", MOBI{}, 6},
		{"azw3", AZW3{}, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := buildCoverMOBI(t, tc.version, 0, "Cover Book")
			r := bytes.NewReader(data)
			m, err := tc.ex.Extract(context.Background(), r, r.Size())
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if m.Title != "Cover Book" || len(m.Authors) != 1 || m.Authors[0] != "Cover Author" || m.Language != "en" {
				t.Errorf("metadata = %+v", m)
			}
			c, err := tc.ex.Cover(context.Background(), r, r.Size())
			if err != nil {
				t.Fatalf("Cover: %v", err)
			}
			if c.ContentType != "image/png" {
				t.Errorf("content type = %q", c.ContentType)
			}
			img, _, err := image.Decode(bytes.NewReader(c.Data))
			if err != nil {
				t.Fatalf("cover not decodable: %v", err)
			}
			if b := img.Bounds(); b.Dx() != 8 || b.Dy() != 8 {
				t.Errorf("cover bounds = %v", b)
			}
		})
	}
}

func TestMOBICoverDRMFlag(t *testing.T) {
	data := buildCoverMOBI(t, 6, 2, "Locked")
	r := bytes.NewReader(data)
	m, err := MOBI{}.Extract(context.Background(), r, r.Size())
	if err != nil {
		t.Fatal(err)
	}
	if !m.DRMProtected {
		t.Error("DRMProtected = false for encryption type 2")
	}
}

func TestMOBIMalformed(t *testing.T) {
	good := buildCoverMOBI(t, 6, 0, "Cover Book")
	cases := map[string][]byte{
		"empty":     {},
		"garbage":   bytes.Repeat([]byte{0xAB}, 512),
		"truncated": good[:100],
		"half":      good[:len(good)/2],
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			r := bytes.NewReader(data)
			if _, err := (MOBI{}).Extract(context.Background(), r, r.Size()); err == nil && name != "half" {
				t.Error("Extract: want error")
			}
			if _, err := (AZW3{}).Cover(context.Background(), r, r.Size()); err == nil {
				t.Error("Cover: want error")
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := bytes.NewReader(good)
		if _, err := (MOBI{}).Extract(ctx, r, r.Size()); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

func TestMOBIRegistry(t *testing.T) {
	reg := NewRegistry(MOBI{}, AZW3{})
	for _, ft := range []domain.FileType{domain.FileTypeMOBI, domain.FileTypeAZW3} {
		if !reg.Supported(ft) {
			t.Errorf("%s not registered", ft)
		}
	}
}

func TestMOBIExtractGapFields(t *testing.T) {
	for _, ex := range []Extractor{MOBI{}, AZW3{}} {
		r := mobiFixture(t, "mobi/meta-rich.mobi")
		m, err := ex.Extract(context.Background(), r, r.Size())
		if err != nil {
			t.Fatal(err)
		}
		if m.Publisher != "Pub House" || m.Description != "A description" {
			t.Errorf("publisher/description = %q/%q", m.Publisher, m.Description)
		}
		if m.ISBN13 != "9783161484100" || m.ISBN10 != "0306406152" {
			t.Errorf("isbn = %q/%q", m.ISBN13, m.ISBN10)
		}
		if strings.Join(m.Categories, ";") != "Fantasy;Adventure" {
			t.Errorf("categories = %q", m.Categories)
		}
		if m.Language != "de" { // header locale fallback
			t.Errorf("language = %q, want de", m.Language)
		}
	}
}

func TestMOBIExtractHostileGaps(t *testing.T) {
	r := mobiFixture(t, "mobi/meta-hostile.mobi")
	m, err := MOBI{}.Extract(context.Background(), r, r.Size())
	if err != nil {
		t.Fatal(err)
	}
	if m.ISBN10 != "" || m.ISBN13 != "" {
		t.Errorf("invalid ISBNs accepted: %q/%q", m.ISBN10, m.ISBN13)
	}
	if len(m.Categories) != 1 {
		t.Errorf("categories = %q", m.Categories)
	}
}

func TestMOBIExtractTruncatedFixture(t *testing.T) {
	r := mobiFixture(t, "mobi/meta-rich-trunc.mobi")
	if _, err := (MOBI{}).Extract(context.Background(), r, r.Size()); err == nil {
		t.Error("expected error for truncated fixture")
	}
}
