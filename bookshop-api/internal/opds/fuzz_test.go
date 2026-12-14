package opds

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
	"unicode/utf8"
)

// refClean is an independent reference of the XML 1.0 Char production, used so
// the fuzz oracle does not depend on the function under test.
func refClean(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		switch {
		case r == 0x9, r == 0xA, r == 0xD,
			r >= 0x20 && r <= 0xD7FF,
			r >= 0xE000 && r <= 0xFFFD,
			r >= 0x10000 && r <= 0x10FFFF:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func FuzzRenderAtom(f *testing.F) {
	seeds := [][5]string{
		{"Plain title", "Jane Doe", "A summary.", "/api/v1/opds/books/1/cover", "en"},
		{"A & B <c> \"d\" 'e'", "<author>", "]]> & <![CDATA[x]]>", "/x?a=1&b=2", "en-US"},
		{"\x00\x01bad\xff\xfe", "Au\x0bthor", "Su\x1fmm", "/h\x00ref", "e\x00n"},
		{"￾￿�", "\xc3\x28", "\xed\xa0\x80", "/\xff", "\xfe"},
		{"line\r\nbreak\tand\rcr", "multi\nline", "\r\n", "/a\nb", "de"},
		{"emoji \U0001F600 and \U0010FFFF", "日本語", "café", "/é", "ja"},
		{"", "", "", "", ""},
		{"<?xml version=\"1.0\"?>", "&amp;", "&#0;", "&#x1;", "&lt;"},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1], s[2], s[3], s[4])
	}
	f.Fuzz(func(t *testing.T, title, author, summary, href, lang string) {
		feed := Feed{
			ID:      "urn:bookshop:feed:" + title,
			Title:   title,
			Updated: fixedTime,
			Kind:    Acquisition,
			Links:   []Link{{Rel: "self", Href: href, Type: acqType, Title: title}},
			Paging:  NewPaging(0, 1),
			Entries: []Entry{{
				ID: "urn:bookshop:book:1", Title: title, Updated: fixedTime,
				Authors: []string{author}, Language: lang, Publisher: author,
				Categories: []string{title}, Summary: summary, Content: summary,
				Links: []Link{{Rel: "http://opds-spec.org/acquisition", Href: href, Type: "application/epub+zip", Title: title, Length: 1}},
			}},
		}
		out, err := RenderAtom(feed)
		if err != nil {
			t.Fatalf("RenderAtom returned an error: %v", err)
		}
		if !utf8.Valid(out) {
			t.Fatal("output is not valid UTF-8")
		}

		dec := xml.NewDecoder(bytes.NewReader(out))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("output is not well-formed XML: %v", err)
			}
		}

		var got atomFeed
		if err := xml.Unmarshal(out, &got); err != nil {
			t.Fatalf("output does not unmarshal: %v", err)
		}
		if want := refClean(title); got.Title != want {
			t.Fatalf("feed title = %q, want %q", got.Title, want)
		}
		if len(got.Entries) != 1 {
			t.Fatalf("entries = %d, want 1", len(got.Entries))
		}
		e := got.Entries[0]
		if want := refClean(title); e.Title != want {
			t.Fatalf("entry title = %q, want %q", e.Title, want)
		}
		if len(e.Authors) != 1 || e.Authors[0] != refClean(author) {
			t.Fatalf("entry author = %q, want %q", e.Authors, refClean(author))
		}
		if want := refClean(summary); want == "" {
			if len(e.Summary) != 0 {
				t.Fatalf("entry summary = %+v, want none for an empty summary", e.Summary)
			}
		} else if len(e.Summary) != 1 || e.Summary[0].Value != want {
			t.Fatalf("entry summary = %+v, want %q", e.Summary, want)
		}
		if len(e.Links) != 1 || e.Links[0].Href != refClean(href) {
			t.Fatalf("entry link = %+v, want href %q", e.Links, refClean(href))
		}
	})
}

func FuzzClean(f *testing.F) {
	for _, s := range []string{"", "ok", "\x00", "\xff", "￾", "a\u0001b", "\U0001F600"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := clean(s)
		if got != refClean(s) {
			t.Fatalf("clean(%q) = %q, want %q", s, got, refClean(s))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("clean(%q) is not valid UTF-8", s)
		}
	})
}

func FuzzStripMarkup(f *testing.F) {
	for _, s := range []string{"", "<p>x</p>", "<", "a < b", "&amp;", "<a href=\"", "&#xZZ;", "\xff<\xfe>"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := stripMarkup(s)
		if utf8.ValidString(s) && !utf8.ValidString(got) {
			t.Fatalf("stripMarkup(%q) produced invalid UTF-8", s)
		}
		if len(got) > len(s)*4+8 {
			t.Fatalf("stripMarkup(%q) grew unreasonably to %d bytes", s, len(got))
		}
	})
}
