package format

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func readFB2Fixture(t *testing.T, rel string) *bytes.Reader {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", rel))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(b)
}

func TestFB2Extract(t *testing.T) {
	tests := []struct {
		name       string
		file       string
		title      string
		authors    []string
		series     string
		seriesNum  float64
		lang       string
		year       int
		desc       string
		categories []string
		cover      bool
	}{
		{
			name: "latin utf-8 with cover", file: "fb2/test-book-one.fb2",
			title: "Test Book One", authors: []string{"Fixture Q. Author", "Second Writer"},
			series: "Fixture Saga", seriesNum: 1, lang: "en", year: 2020,
			desc: "A tiny self-authored fixture.", categories: []string{"sf"}, cover: true,
		},
		{
			name: "cyrillic windows-1251 no cover", file: "fb2/test-book-two-cp1251.fb2",
			title: "Тестовая книга два", authors: []string{"Иван Тестов"}, lang: "ru",
			categories: []string{"prose"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := readFB2Fixture(t, tc.file)
			ex := FB2{}
			m, err := ex.Extract(context.Background(), r, r.Size())
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if m.Title != tc.title {
				t.Errorf("title = %q, want %q", m.Title, tc.title)
			}
			if strings.Join(m.Authors, ";") != strings.Join(tc.authors, ";") {
				t.Errorf("authors = %q, want %q", m.Authors, tc.authors)
			}
			if m.SeriesName != tc.series {
				t.Errorf("series = %q, want %q", m.SeriesName, tc.series)
			}
			if tc.series != "" && (m.SeriesNumber == nil || *m.SeriesNumber != tc.seriesNum) {
				t.Errorf("series number = %v, want %v", m.SeriesNumber, tc.seriesNum)
			}
			if tc.series == "" && m.SeriesNumber != nil {
				t.Errorf("series number = %v, want nil", *m.SeriesNumber)
			}
			if m.Language != tc.lang {
				t.Errorf("lang = %q, want %q", m.Language, tc.lang)
			}
			if tc.year == 0 && m.PublishedAt != nil {
				t.Errorf("publishedAt = %v, want nil", m.PublishedAt)
			}
			if tc.year != 0 && (m.PublishedAt == nil || m.PublishedAt.Year() != tc.year) {
				t.Errorf("publishedAt = %v, want year %d", m.PublishedAt, tc.year)
			}
			if m.Description != tc.desc {
				t.Errorf("description = %q, want %q", m.Description, tc.desc)
			}
			if strings.Join(m.Categories, ";") != strings.Join(tc.categories, ";") {
				t.Errorf("categories = %q, want %q", m.Categories, tc.categories)
			}
			if m.DRMProtected {
				t.Error("DRMProtected = true, want false")
			}
			if !utf8.ValidString(m.Title) {
				t.Error("title is not valid UTF-8")
			}

			c, err := ex.Cover(context.Background(), r, r.Size())
			if tc.cover {
				if err != nil {
					t.Fatalf("Cover: %v", err)
				}
				if len(c.Data) == 0 || c.ContentType != "image/png" {
					t.Errorf("cover = %d bytes, %q; want non-empty image/png", len(c.Data), c.ContentType)
				}
				if !bytes.HasPrefix(c.Data, []byte("\x89PNG")) {
					t.Error("cover bytes are not a PNG")
				}
			} else if err != ErrNoMetadata {
				t.Errorf("Cover err = %v, want ErrNoMetadata", err)
			}
		})
	}
}

func TestFB2ExtractInline(t *testing.T) {
	const doc = `<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:xl="http://www.w3.org/1999/xlink">
<description>
<title-info><book-title> Spaced   Title </book-title>
<author><nickname>nick</nickname></author>
<annotation><p>One <emphasis>two</emphasis></p><p>Three</p></annotation>
<coverpage><image xl:href="#c"/></coverpage></title-info>
<src-title-info><book-title>Original</book-title></src-title-info>
<publish-info><publisher>Pub House</publisher><year>1999</year><isbn>978-5-17-123456-7</isbn></publish-info>
</description>
<body><section><p>x</p></section></body>
<binary id="other" content-type="image/gif">R0lGODlhAQABAAAAACw=</binary>
<binary id="c" content-type="image/jpeg">/9j/
4AAQ</binary>
</FictionBook>`
	r := strings.NewReader(doc)
	m, err := FB2{}.Extract(context.Background(), r, r.Size())
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "Spaced Title" || strings.Join(m.Authors, ";") != "nick" {
		t.Errorf("title/authors = %q / %q", m.Title, m.Authors)
	}
	if m.Description != "One two\n\nThree" {
		t.Errorf("description = %q", m.Description)
	}
	if m.Publisher != "Pub House" || m.ISBN13 != "9785171234567" {
		t.Errorf("publisher/isbn = %q / %q", m.Publisher, m.ISBN13)
	}
	if m.PublishedAt == nil || m.PublishedAt.Year() != 1999 {
		t.Errorf("publishedAt = %v", m.PublishedAt)
	}
	c, err := FB2{}.Cover(context.Background(), r, r.Size())
	if err != nil {
		t.Fatal(err)
	}
	if c.ContentType != "image/jpeg" || !bytes.Equal(c.Data, []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10}) {
		t.Errorf("cover = %x, %q", c.Data, c.ContentType)
	}
}

func TestFB2Hostile(t *testing.T) {
	tests := []struct{ name, file string }{
		{"truncated", "hostile/truncated.fb2"},
		{"garbage", "hostile/garbage.fb2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := readFB2Fixture(t, tc.file)
			if _, err := (FB2{}).Extract(context.Background(), r, r.Size()); err == nil {
				t.Error("Extract: want error")
			}
			if _, err := (FB2{}).Cover(context.Background(), r, r.Size()); err == nil {
				t.Error("Cover: want error")
			}
		})
	}

	t.Run("empty", func(t *testing.T) {
		if _, err := (FB2{}).Extract(context.Background(), strings.NewReader(""), 0); err == nil {
			t.Error("want error")
		}
	})
	t.Run("wrong root", func(t *testing.T) {
		r := strings.NewReader(`<html><body/></html>`)
		if _, err := (FB2{}).Extract(context.Background(), r, r.Size()); err == nil {
			t.Error("want error")
		}
	})
	t.Run("unsupported charset", func(t *testing.T) {
		r := strings.NewReader(`<?xml version="1.0" encoding="x-nope"?><FictionBook/>`)
		if _, err := (FB2{}).Extract(context.Background(), r, r.Size()); err == nil {
			t.Error("want error")
		}
	})
	t.Run("oversized cover", func(t *testing.T) {
		big := strings.Repeat("QUJD", maxFB2CoverBase64/4+8)
		doc := `<FictionBook><description><title-info><coverpage><image href="#c"/></coverpage></title-info></description><binary id="c" content-type="image/png">` + big + `</binary></FictionBook>`
		r := strings.NewReader(doc)
		if _, err := (FB2{}).Cover(context.Background(), r, r.Size()); err == nil {
			t.Error("want error")
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := readFB2Fixture(t, "fb2/test-book-one.fb2")
		if _, err := (FB2{}).Extract(ctx, r, r.Size()); err == nil {
			t.Error("want error")
		}
	})
}

// fb2Latin1Doc builds a synthetic FB2 declaring charset enc, with a title and
// author using high bytes: "Café Über €5 “q”" and "José Müller".
// Bytes are windows-1252: é=E9, Ü=DC, ü=FC, €=80, curly quotes=93/94.
func fb2Latin1Doc(enc string) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="` + enc + `"?><FictionBook><description><title-info>`)
	b.WriteString("<book-title>Caf\xe9 \xdcber \x805 \x93q\x94</book-title>")
	b.WriteString("<author><first-name>Jos\xe9</first-name><last-name>M\xfcller</last-name></author>")
	b.WriteString(`<lang>en</lang></title-info></description></FictionBook>`)
	return b.Bytes()
}

// TestFB2Latin1Charsets covers FR-051: every windows-1252 / ISO-8859-1 label
// decodes as windows-1252 (WHATWG), so byte 0x80 is the euro sign everywhere.
func TestFB2Latin1Charsets(t *testing.T) {
	for _, label := range []string{
		"windows-1252", "cp1252", "cp-1252", "ISO-8859-1", "iso8859-1",
		"iso_8859-1", "latin1", "latin-1", "l1", "Windows-1252", "  LATIN1 ", " Iso-8859-1",
	} {
		t.Run(label, func(t *testing.T) {
			doc := fb2Latin1Doc(label)
			m, err := (FB2{}).Extract(context.Background(), bytes.NewReader(doc), int64(len(doc)))
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if want := "Café Über €5 “q”"; m.Title != want {
				t.Errorf("title = %q, want %q", m.Title, want)
			}
			if want := "José Müller"; len(m.Authors) != 1 || m.Authors[0] != want {
				t.Errorf("authors = %q, want [%q]", m.Authors, want)
			}
		})
	}
}

func TestFB2CP1251Reader(t *testing.T) {
	in := []byte{0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2, 0x20, 0xB8, 0xA8, 0x97, 0x41}
	got, err := io.ReadAll(&cp1251Reader{r: bytes.NewReader(in)})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Привет ёЁ—A"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestFB2DecodeBase64Unpadded is the regression for the FuzzFB2 crasher
// (T082/T122): a short unpadded payload made the raw-base64 fallback write into
// a buffer sized for padded input and panic.
func TestFB2DecodeBase64Unpadded(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"00", "\xd3"},
		{"AAE", "\x00\x01"},
		{"aGk", "hi"},
		{"aGk=", "hi"},
		{"aG\nk", "hi"},
	}
	for _, tc := range tests {
		got, err := decodeFB2Base64([]byte(tc.in))
		if err != nil {
			t.Errorf("decodeFB2Base64(%q): %v", tc.in, err)
			continue
		}
		if string(got) != tc.want {
			t.Errorf("decodeFB2Base64(%q) = %x, want %x", tc.in, got, tc.want)
		}
	}
	if _, err := decodeFB2Base64([]byte("@@")); err == nil {
		t.Error("decodeFB2Base64(\"@@\") = nil error, want error")
	}
}
