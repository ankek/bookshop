package mobi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const td = "../testdata"

func load(t testing.TB, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(td, rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parse(b []byte) (*Book, error) { return Parse(bytes.NewReader(b), int64(len(b))) }

func TestParseFixtures(t *testing.T) {
	tests := []struct {
		file                 string
		name                 string
		authors              []string
		lang, pub            string
		pubDate              string
		enc                  uint16
		version              uint32
		drm                  bool
		hasKF8               bool
		kf8Boundary          uint32
		kf8Version           uint32
		kf8Name              string
		records              int
		wantDesc, wantUpdate string
	}{
		{file: "mobi/test-book-one.mobi", name: "Test Book One", authors: []string{"Fixture Author"}, lang: "en", pub: "Fixture Press", pubDate: "2020-01-01", version: 6, records: 2, wantDesc: "Tiny MOBI fixture.", wantUpdate: "Test Book One"},
		{file: "mobi/test-book-two.mobi", name: "Test Book Two", authors: []string{"Fixture Author", "Second Writer"}, lang: "de", pub: "Fixture Press", pubDate: "2020-01-01", version: 6, records: 2},
		{file: "azw3/test-book-one.azw3", name: "Test Book One KF8", authors: []string{"Fixture Author"}, lang: "en", pub: "Fixture Press", pubDate: "2020-01-01", version: 8, records: 2},
		{file: "azw3/test-book-two-hybrid.azw3", name: "Test Book Two", authors: []string{"Fixture Author"}, lang: "fr", version: 6, hasKF8: true, kf8Boundary: 3, kf8Version: 8, kf8Name: "Test Book Two KF8", records: 5},
		{file: "drm/mobi-encrypted-type2.mobi", name: "DRM Mobi Two", authors: []string{"Fixture Author"}, lang: "en", pub: "Fixture Press", pubDate: "2020-01-01", enc: 2, drm: true, version: 6, records: 2},
		{file: "drm/mobi-encrypted-type1.mobi", name: "DRM Mobi One", authors: []string{"Fixture Author"}, lang: "en", pub: "Fixture Press", pubDate: "2020-01-01", enc: 1, drm: true, version: 6, records: 2},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			b, err := parse(load(t, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if b.FullName != tc.name {
				t.Errorf("FullName = %q, want %q", b.FullName, tc.name)
			}
			if !reflect.DeepEqual(b.Authors, tc.authors) {
				t.Errorf("Authors = %q, want %q", b.Authors, tc.authors)
			}
			if b.Language != tc.lang || b.Publisher != tc.pub || b.PubDate != tc.pubDate {
				t.Errorf("lang/pub/date = %q/%q/%q, want %q/%q/%q", b.Language, b.Publisher, b.PubDate, tc.lang, tc.pub, tc.pubDate)
			}
			if tc.wantDesc != "" && b.Description != tc.wantDesc {
				t.Errorf("Description = %q", b.Description)
			}
			if tc.wantUpdate != "" && b.UpdateTitle != tc.wantUpdate {
				t.Errorf("UpdateTitle = %q", b.UpdateTitle)
			}
			if b.Encryption != tc.enc || b.IsDRM() != tc.drm {
				t.Errorf("Encryption = %d IsDRM=%v, want %d %v", b.Encryption, b.IsDRM(), tc.enc, tc.drm)
			}
			if b.Version != tc.version {
				t.Errorf("Version = %d, want %d", b.Version, tc.version)
			}
			if b.RecordCount != tc.records || b.DBType != "BOOK" || b.DBCreator != "MOBI" {
				t.Errorf("palmdb = %d %q %q", b.RecordCount, b.DBType, b.DBCreator)
			}
			if b.HasKF8 != tc.hasKF8 || b.KF8Boundary != tc.kf8Boundary {
				t.Errorf("KF8 boundary = %v/%d, want %v/%d", b.HasKF8, b.KF8Boundary, tc.hasKF8, tc.kf8Boundary)
			}
			if tc.hasKF8 {
				if b.KF8 == nil || b.KF8.Version != tc.kf8Version || b.KF8.FullName != tc.kf8Name {
					t.Errorf("KF8 part = %+v", b.KF8)
				}
			} else if b.KF8 != nil {
				t.Errorf("unexpected KF8 part %+v", b.KF8)
			}
			if _, err := b.ReadCover(); !errors.Is(err, ErrNoCover) {
				t.Errorf("ReadCover err = %v, want ErrNoCover", err)
			}
		})
	}
}

func TestHostileFixtures(t *testing.T) {
	tests := []struct {
		file string
		want error
	}{
		{"hostile/empty.mobi", ErrTruncated},
		{"hostile/truncated-header.mobi", ErrTruncated},
		{"hostile/truncated-record0.mobi", ErrTruncated},
		{"hostile/truncated.azw3", ErrTruncated},
		{"hostile/garbage.mobi", ErrNotMOBI},
		{"hostile/garbage.azw3", ErrNotMOBI},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			_, err := parse(load(t, tc.file))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func typed(err error) bool {
	return errors.Is(err, ErrNotMOBI) || errors.Is(err, ErrTruncated) || errors.Is(err, ErrCorrupt)
}

func TestEveryPrefixNoPanic(t *testing.T) {
	for _, f := range []string{"mobi/test-book-two.mobi", "azw3/test-book-two-hybrid.azw3", "drm/mobi-encrypted-type2.mobi"} {
		data := load(t, f)
		for n := 0; n <= len(data); n++ {
			b, err := parse(data[:n])
			if err != nil && !typed(err) {
				t.Fatalf("%s prefix %d: untyped error %v", f, n, err)
			}
			if err == nil {
				b.ReadCover()
			}
		}
		if _, err := parse(data); err != nil {
			t.Fatalf("%s full: %v", f, err)
		}
	}
}

// Every single-byte corruption of a valid file must not panic.
func TestByteFlipsNoPanic(t *testing.T) {
	data := load(t, "azw3/test-book-two-hybrid.azw3")
	for i := range data {
		for _, v := range []byte{0x00, 0xFF, 0x80} {
			c := append([]byte(nil), data...)
			c[i] = v
			if b, err := parse(c); err == nil {
				b.ReadCover()
			} else if !typed(err) {
				t.Fatalf("byte %d=%#x: untyped error %v", i, v, err)
			}
		}
	}
}

func put32(b []byte, off int, v uint32) { binary.BigEndian.PutUint32(b[off:], v) }

func TestCraftedHeaders(t *testing.T) {
	base := load(t, "mobi/test-book-one.mobi")
	r0 := int(binary.BigEndian.Uint32(base[78:])) // record 0 file offset
	exth := r0 + 16 + 232
	tests := []struct {
		name   string
		mutate func(b []byte)
		want   error
	}{
		{"record count 65535", func(b []byte) { binary.BigEndian.PutUint16(b[76:], 0xFFFF) }, ErrCorrupt},
		{"record count over cap", func(b []byte) { binary.BigEndian.PutUint16(b[76:], MaxRecords+1) }, ErrCorrupt},
		{"record count zero", func(b []byte) { binary.BigEndian.PutUint16(b[76:], 0) }, ErrCorrupt},
		{"record count exceeds file", func(b []byte) { binary.BigEndian.PutUint16(b[76:], 5000) }, ErrTruncated},
		{"record offset beyond file", func(b []byte) { put32(b, 78+8, 0xFFFFFFFF) }, ErrTruncated},
		{"offsets decreasing", func(b []byte) { put32(b, 78+8, uint32(r0-1)) }, ErrCorrupt},
		{"record 0 inside table", func(b []byte) { put32(b, 78, 10) }, ErrCorrupt},
		{"bad type", func(b []byte) { copy(b[60:], "XXXX") }, ErrNotMOBI},
		{"no MOBI magic", func(b []byte) { copy(b[r0+16:], "ABCD") }, ErrNotMOBI},
		{"header length huge", func(b []byte) { put32(b, r0+20, 0xFFFFFFF0) }, ErrCorrupt},
		{"header length tiny", func(b []byte) { put32(b, r0+20, 4) }, ErrCorrupt},
		{"exth bad magic", func(b []byte) { copy(b[exth:], "XXXX") }, ErrCorrupt},
		{"exth length absurd", func(b []byte) { put32(b, exth+4, 0xFFFFFFFF) }, ErrCorrupt},
		{"exth count absurd", func(b []byte) { put32(b, exth+8, 0xFFFFFFFF) }, ErrCorrupt},
		{"exth count over cap", func(b []byte) { put32(b, exth+8, MaxEXTHRecords+1) }, ErrCorrupt},
		{"exth record length absurd", func(b []byte) { put32(b, exth+16, 0xFFFFFFFF) }, ErrCorrupt},
		{"exth record length under 8", func(b []byte) { put32(b, exth+16, 3) }, ErrCorrupt},
		{"fullname length absurd", func(b []byte) { put32(b, r0+16+0x48, 0xFFFFFFFF) }, ErrCorrupt},
		{"fullname offset absurd", func(b []byte) { put32(b, r0+16+0x44, 0xFFFFFFFF) }, ErrCorrupt},
		{"fullname offset+len overflow", func(b []byte) { put32(b, r0+16+0x44, 0xFFFFFFFE); put32(b, r0+16+0x48, 8) }, ErrCorrupt},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := append([]byte(nil), base...)
			tc.mutate(b)
			if _, err := parse(b); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// coverBook builds a 3-record file: record 0 (flagged first-image=1, EXTH 201=0), image, text.
func coverBook(t *testing.T, img []byte, coverOff uint32) []byte {
	t.Helper()
	var ex bytes.Buffer
	ex.WriteString("EXTH")
	binary.Write(&ex, binary.BigEndian, uint32(12+12))
	binary.Write(&ex, binary.BigEndian, uint32(1))
	binary.Write(&ex, binary.BigEndian, uint32(exthCoverOffset))
	binary.Write(&ex, binary.BigEndian, uint32(12))
	binary.Write(&ex, binary.BigEndian, coverOff)

	m := make([]byte, 16+232)
	copy(m[16:], "MOBI")
	put32(m, 16+4, 232)
	put32(m, 16+0x0C, 65001)
	put32(m, 16+0x14, 6)
	put32(m, 16+0x5C, 1)
	put32(m, 16+0x70, 0x40)
	rec0 := append(m, ex.Bytes()...)
	recs := [][]byte{rec0, img, []byte("text")}

	var f bytes.Buffer
	hdr := make([]byte, 78)
	copy(hdr, "Cover Test")
	copy(hdr[60:], "BOOKMOBI")
	binary.BigEndian.PutUint16(hdr[76:], uint16(len(recs)))
	f.Write(hdr)
	off := 78 + 8*len(recs) + 2
	for _, r := range recs {
		binary.Write(&f, binary.BigEndian, uint32(off))
		binary.Write(&f, binary.BigEndian, uint32(0))
		off += len(r)
	}
	f.Write([]byte{0, 0})
	for _, r := range recs {
		f.Write(r)
	}
	return f.Bytes()
}

func TestCover(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 64)...)

	b, err := parse(coverBook(t, png, 0))
	if err != nil {
		t.Fatal(err)
	}
	if idx, ok := b.CoverRecordIndex(); !ok || idx != 1 {
		t.Fatalf("cover index = %d,%v", idx, ok)
	}
	got, err := b.ReadCover()
	if err != nil || !bytes.Equal(got, png) {
		t.Fatalf("ReadCover = %d bytes, %v", len(got), err)
	}

	// Offset out of range -> no cover.
	b, err = parse(coverBook(t, png, 99))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReadCover(); !errors.Is(err, ErrNoCover) {
		t.Fatalf("err = %v, want ErrNoCover", err)
	}
	// Offset that would overflow 32-bit addition.
	b, _ = parse(coverBook(t, png, 0xFFFFFFFF))
	if _, err := b.ReadCover(); !errors.Is(err, ErrNoCover) {
		t.Fatalf("err = %v, want ErrNoCover", err)
	}
	// Non-image record.
	b, _ = parse(coverBook(t, []byte("not an image at all"), 0))
	if _, err := b.ReadCover(); !errors.Is(err, ErrNoCover) {
		t.Fatalf("err = %v, want ErrNoCover", err)
	}
	// Oversized cover.
	big := append([]byte{0xFF, 0xD8, 0xFF}, make([]byte, MaxCoverSize)...)
	b, err = parse(coverBook(t, big, 0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReadCover(); !errors.Is(err, ErrCoverTooLarge) {
		t.Fatalf("err = %v, want ErrCoverTooLarge", err)
	}
}

func FuzzParse(f *testing.F) {
	for _, rel := range []string{
		"mobi/test-book-one.mobi", "mobi/test-book-two.mobi", "azw3/test-book-one.azw3",
		"azw3/test-book-two-hybrid.azw3", "drm/mobi-encrypted-type1.mobi", "drm/mobi-encrypted-type2.mobi",
		"hostile/truncated-header.mobi", "hostile/truncated-record0.mobi", "hostile/truncated.azw3",
		"hostile/garbage.mobi", "hostile/empty.mobi",
	} {
		f.Add(load(f, rel))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := parse(data)
		if err != nil {
			if !typed(err) {
				t.Fatalf("untyped error: %v", err)
			}
			return
		}
		_, _ = b.ReadCover()
	})
}

// buildMeta assembles a one-record-plus-text MOBI whose EXTH carries the given
// (type, value) pairs in order; locale is written to the MOBI header locale field.
func buildMeta(locale uint32, recs [][2]any) []byte {
	var body bytes.Buffer
	for _, r := range recs {
		v := []byte(r[1].(string))
		binary.Write(&body, binary.BigEndian, r[0].(uint32))
		binary.Write(&body, binary.BigEndian, uint32(8+len(v)))
		body.Write(v)
	}
	total := 12 + body.Len()
	pad := (4 - total%4) % 4
	var ex bytes.Buffer
	ex.WriteString("EXTH")
	binary.Write(&ex, binary.BigEndian, uint32(total+pad))
	binary.Write(&ex, binary.BigEndian, uint32(len(recs)))
	ex.Write(body.Bytes())
	ex.Write(make([]byte, pad))

	title := "Meta Book"
	m := make([]byte, 16+232)
	copy(m[16:], "MOBI")
	put32(m, 16+4, 232)
	put32(m, 16+0x0C, 65001)
	put32(m, 16+0x14, 6)
	put32(m, 16+0x44, uint32(16+232+ex.Len()))
	put32(m, 16+0x48, uint32(len(title)))
	put32(m, 16+0x4C, locale)
	put32(m, 16+0x5C, 0xFFFFFFFF)
	put32(m, 16+0x70, 0x40)
	rec0 := append(append(m, ex.Bytes()...), title...)
	recs2 := [][]byte{rec0, []byte("text")}

	var f bytes.Buffer
	hdr := make([]byte, 78)
	copy(hdr, "Meta Book")
	copy(hdr[60:], "BOOKMOBI")
	binary.BigEndian.PutUint16(hdr[76:], uint16(len(recs2)))
	f.Write(hdr)
	off := 78 + 8*len(recs2) + 2
	for _, r := range recs2 {
		binary.Write(&f, binary.BigEndian, uint32(off))
		binary.Write(&f, binary.BigEndian, uint32(0))
		off += len(r)
	}
	f.Write([]byte{0, 0})
	for _, r := range recs2 {
		f.Write(r)
	}
	return f.Bytes()
}

func richMeta() []byte {
	return buildMeta(0x0407, [][2]any{ // de-DE locale, no EXTH 524
		{uint32(100), "A"}, {uint32(101), " Pub House "}, {uint32(103), "A description"},
		{uint32(104), "978-3-16-148410-0"}, {uint32(108), "0306406152"},
		{uint32(105), "Fantasy"}, {uint32(105), "fantasy"}, {uint32(105), " Adventure "}, {uint32(105), ""},
	})
}

func TestGapFields(t *testing.T) {
	b, err := parse(richMeta())
	if err != nil {
		t.Fatal(err)
	}
	if b.Publisher != "Pub House" || b.Description != "A description" {
		t.Errorf("publisher/description = %q/%q", b.Publisher, b.Description)
	}
	if !reflect.DeepEqual(b.ISBNs, []string{"978-3-16-148410-0", "0306406152"}) {
		t.Errorf("ISBNs = %q", b.ISBNs)
	}
	if !reflect.DeepEqual(b.Subjects, []string{"Fantasy", "Adventure"}) {
		t.Errorf("Subjects = %q", b.Subjects)
	}
	if b.Language != "" || b.LocaleLanguage != "de" {
		t.Errorf("Language/LocaleLanguage = %q/%q", b.Language, b.LocaleLanguage)
	}
}

func TestLocaleLanguage(t *testing.T) {
	for loc, want := range map[uint32]string{0: "", 0x0409: "en", 0x0809: "en", 0x040C: "fr", 0x03FF: ""} {
		if got := localeLanguage(loc); got != want {
			t.Errorf("locale %#x = %q, want %q", loc, got, want)
		}
	}
}

func TestSubjectCaps(t *testing.T) {
	recs := [][2]any{{uint32(105), strings.Repeat("x", MaxSubjectLen+1)}}
	for i := range MaxSubjects + 10 {
		recs = append(recs, [2]any{uint32(105), fmt.Sprintf("s%d", i)})
	}
	b, err := parse(buildMeta(0, recs))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Subjects) != MaxSubjects || b.Subjects[0] != "s0" {
		t.Errorf("subjects = %d first %q", len(b.Subjects), b.Subjects[0])
	}
}

func TestMetaRecordCaps(t *testing.T) {
	big := make([][2]any, MaxEXTHRecords+1)
	for i := range big {
		big[i] = [2]any{uint32(105), "s"}
	}
	if _, err := parse(buildMeta(0, big)); !errors.Is(err, ErrCorrupt) {
		t.Errorf("record count cap: err = %v", err)
	}
	long := [][2]any{{uint32(103), strings.Repeat("d", MaxEXTHValue+1)}}
	if _, err := parse(buildMeta(0, long)); !errors.Is(err, ErrCorrupt) {
		t.Errorf("value length cap: err = %v", err)
	}
}

func TestMetaTruncatedNoPanic(t *testing.T) {
	b := richMeta()
	for n := range b {
		_, _ = parse(b[:n])
	}
}

// TestWriteMetaFixtures regenerates testdata/mobi/meta-*.mobi (BOOKSHOP_GEN_FIXTURES=1).
func TestWriteMetaFixtures(t *testing.T) {
	if os.Getenv("BOOKSHOP_GEN_FIXTURES") == "" {
		t.Skip("generator only")
	}
	files := map[string][]byte{
		"meta-rich.mobi":       richMeta(),
		"meta-rich-trunc.mobi": richMeta()[:len(richMeta())-40],
		"meta-hostile.mobi": buildMeta(0xFFFFFFFF, [][2]any{
			{uint32(104), "999-9-99-999999-9"}, {uint32(108), "\x00\xff\xfe"},
			{uint32(105), "\xff\xfe\xfd"}, {uint32(105), strings.Repeat("y", 300)}, {uint32(524), "\x00"},
		}),
	}
	for n, d := range files {
		if err := os.WriteFile(filepath.Join(td, "mobi", n), d, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMetaFixtures(t *testing.T) {
	b, err := parse(load(t, "mobi/meta-rich.mobi"))
	if err != nil || len(b.Subjects) != 2 || b.LocaleLanguage != "de" {
		t.Fatalf("rich: %+v %v", b, err)
	}
	if _, err := parse(load(t, "mobi/meta-rich-trunc.mobi")); err == nil {
		t.Error("truncated fixture parsed without error")
	}
	h, err := parse(load(t, "mobi/meta-hostile.mobi"))
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Subjects) != 1 || h.LocaleLanguage != "" {
		t.Errorf("hostile: subjects %q locale %q", h.Subjects, h.LocaleLanguage)
	}
}
