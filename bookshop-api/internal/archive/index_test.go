package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// Red in T002 (stubs return zero values); green in T005.

type spec = archivetest.Spec

func readIndex(t *testing.T, data []byte, l Limits) (Index, error) {
	t.Helper()
	return ReadIndex(context.Background(), bytes.NewReader(data), int64(len(data)), l)
}

func names(ix Index) []string {
	out := make([]string, 0, len(ix.Entries))
	for _, e := range ix.Entries {
		out = append(out, e.Name)
	}
	return out
}

func skipTotal(ix Index) int {
	n := 0
	for _, c := range ix.Skipped {
		n += c
	}
	return n
}

func zeros(n int) []byte { return make([]byte, n) }

func TestHostileMatrix(t *testing.T) {
	type want struct {
		kept      []string       // names of kept entries, in order
		skipped   map[Reason]int // exact counts; absent reasons must be 0
		encrypted int
		other     int // ignored non-book non-image entries (Index.Other)
	}
	deep := func(segments int, leaf string) string {
		return strings.Repeat("d/", segments-1) + leaf
	}
	huge := new(uint64(10 << 20))
	small := new(uint64(5))

	cases := []struct {
		name  string
		specs []spec
		want  want
	}{
		{"clean book kept", []spec{{Name: "a.epub", Body: []byte("x")}}, want{kept: []string{"a.epub"}}},
		{"nested dirs kept", []spec{{Name: "x/y/a.pdf", Body: []byte("x")}}, want{kept: []string{"x/y/a.pdf"}}},

		// FR-027 unsafe names
		{"dotdot prefix", []spec{{Name: "../evil.epub"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"dotdot nested", []spec{{Name: "a/../../evil.epub"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"dotdot inside", []spec{{Name: "a/../b.epub"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"absolute", []spec{{Name: "/etc/evil.epub"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"drive letter slash", []spec{{Name: "C:/evil.epub"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"drive letter bare", []spec{{Name: "c:evil.epub"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"NUL byte", []spec{{RawName: []byte("a\x00.epub")}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"backslash", []spec{{Name: `dir\evil.epub`}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"1025-byte name", []spec{{Name: strings.Repeat("a", 1025-5) + ".epub"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"1024-byte name kept", []spec{{Name: strings.Repeat("a", 1024-5) + ".epub"}}, want{kept: []string{strings.Repeat("a", 1024-5) + ".epub"}}},
		{"33 segments", []spec{{Name: deep(33, "a.epub")}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"32 segments kept", []spec{{Name: deep(32, "a.epub")}}, want{kept: []string{deep(32, "a.epub")}}},
		{"unsafe non-book is still unsafe", []spec{{Name: "../evil.txt"}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},

		// FR-028 symlinks, nested zips, encryption, methods
		{"symlink", []spec{{Name: "link.epub", Body: []byte("target.epub"), Mode: archivetest.ModeSymlink}}, want{skipped: map[Reason]int{ReasonSymlink: 1}}},
		{"nested zip", []spec{{Name: "inner.zip", Body: []byte("PK")}}, want{skipped: map[Reason]int{ReasonNestedArchive: 1}}},
		{"nested zip uppercase", []spec{{Name: "INNER.ZIP", Body: []byte("PK")}}, want{skipped: map[Reason]int{ReasonNestedArchive: 1}}},
		{"encrypted", []spec{{Name: "secret.epub", Body: []byte("cipher"), Encrypted: true}}, want{encrypted: 1}},
		{"encrypted beats method", []spec{{Name: "s.epub", Encrypted: true, Method: archivetest.BZip2}}, want{encrypted: 1}},
		{"encrypted beats nested zip", []spec{{Name: "s.zip", Encrypted: true}}, want{encrypted: 1}},
		{"symlink beats encrypted", []spec{{Name: "l.epub", Encrypted: true, Mode: archivetest.ModeSymlink}}, want{skipped: map[Reason]int{ReasonSymlink: 1}}},
		{"unsafe beats encrypted", []spec{{Name: "../s.epub", Encrypted: true}}, want{skipped: map[Reason]int{ReasonUnsafeName: 1}}},
		{"unsupported bzip2", []spec{{Name: "b.epub", Body: []byte("x"), Method: archivetest.BZip2}}, want{skipped: map[Reason]int{ReasonUnsupportedMeth: 1}}},
		{"unsupported lzma", []spec{{Name: "l.epub", Body: []byte("x"), Method: archivetest.LZMA}}, want{skipped: map[Reason]int{ReasonUnsupportedMeth: 1}}},
		{"deflate kept", []spec{{Name: "d.epub", Body: []byte("deflated"), Method: archivetest.Deflate}}, want{kept: []string{"d.epub"}}},

		// FR-029 ratio bomb (declared) and size lies
		{"ratio bomb real", []spec{{Name: "bomb.epub", Body: zeros(2 << 20), Method: archivetest.Deflate}}, want{skipped: map[Reason]int{ReasonCompressionRatio: 1}}},
		{"ratio bomb declared lie", []spec{{Name: "lie.epub", Body: []byte("tiny"), DeclUncompressed: huge}}, want{skipped: map[Reason]int{ReasonCompressionRatio: 1}}},
		{"high ratio under 1 MiB kept", []spec{{Name: "ok.epub", Body: zeros(512 << 10), Method: archivetest.Deflate}}, want{kept: []string{"ok.epub"}}},
		{"size lie downward is kept (caught at open)", []spec{{Name: "l.epub", Body: []byte("abcdefgh"), DeclUncompressed: small}}, want{kept: []string{"l.epub"}}},
		{"crc lie is kept (caught at open)", []spec{{Name: "c.epub", Body: []byte("abcdefgh"), DeclCRC: new(uint32(1))}}, want{kept: []string{"c.epub"}}},

		// FR-030 duplicates
		{"duplicate first wins", []spec{{Name: "a.epub", Body: []byte("first")}, {Name: "a.epub", Body: []byte("second!!")}}, want{kept: []string{"a.epub"}, skipped: map[Reason]int{ReasonDuplicateName: 1}}},
		{"duplicate after normalize", []spec{{Name: "a/b.epub"}, {Name: "a//b.epub"}}, want{kept: []string{"a/b.epub"}, skipped: map[Reason]int{ReasonDuplicateName: 1}}},
		{"case-only differences are distinct", []spec{{Name: "A.epub"}, {Name: "a.epub"}}, want{kept: []string{"A.epub", "a.epub"}}},

		// zip64 and data descriptor are supported
		{"zip64", []spec{{Name: "z.epub", Body: []byte("sixty-four"), Zip64: true}}, want{kept: []string{"z.epub"}}},
		{"data descriptor", []spec{{Name: "dd.epub", Body: []byte("descriptor"), DataDescriptor: true, Method: archivetest.Deflate}}, want{kept: []string{"dd.epub"}}},

		// A10: ignored uncounted
		{"directory ignored", []spec{{Name: "books/"}, {Name: "books/a.epub"}}, want{kept: []string{"books/a.epub"}}},
		{"macosx ignored", []spec{{Name: "__MACOSX/._a.epub"}, {Name: "__MACOSX/"}, {Name: "a.epub"}}, want{kept: []string{"a.epub"}}},
		{"dot-file and dot-dir ignored", []spec{{Name: ".hidden.epub"}, {Name: ".git/x.epub"}, {Name: "d/.DS_Store"}, {Name: "a.epub"}}, want{kept: []string{"a.epub"}}},
		{"dot-file beats nested zip", []spec{{Name: ".backup.zip"}}, want{}},
		{"non-book non-image ignored", []spec{{Name: "readme.txt"}, {Name: "x.nfo"}, {Name: "noext"}, {Name: "a.epub"}}, want{kept: []string{"a.epub"}, other: 3}},
		{"images and ComicInfo kept", []spec{{Name: "001.jpg"}, {Name: "002.PNG"}, {Name: "ComicInfo.xml"}}, want{kept: []string{"001.jpg", "002.PNG", "ComicInfo.xml"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix, err := readIndex(t, archivetest.Build(tc.specs...), DefaultLimits())
			if err != nil {
				t.Fatalf("ReadIndex: %v", err)
			}
			if got := names(ix); strings.Join(got, "|") != strings.Join(tc.want.kept, "|") {
				t.Errorf("kept = %q, want %q", got, tc.want.kept)
			}
			wantTotal := 0
			for r, n := range tc.want.skipped {
				wantTotal += n
				if ix.Skipped[r] != n {
					t.Errorf("Skipped[%s] = %d, want %d", r, ix.Skipped[r], n)
				}
			}
			if got := skipTotal(ix); got != wantTotal {
				t.Errorf("total skipped = %d, want %d (%v)", got, wantTotal, ix.Skipped)
			}
			if ix.Encrypted != tc.want.encrypted {
				t.Errorf("Encrypted = %d, want %d", ix.Encrypted, tc.want.encrypted)
			}
			if ix.Other != tc.want.other {
				t.Errorf("Other = %d, want %d", ix.Other, tc.want.other)
			}
		})
	}
}

func TestHostileDuplicateFirstWinsKeepsFirstBody(t *testing.T) {
	ix, err := readIndex(t, archivetest.Build(
		spec{Name: "a.epub", Body: []byte("first")},
		spec{Name: "a.epub", Body: []byte("second-and-longer")},
	), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.Entries) != 1 || ix.Entries[0].UncompressedSize != uint64(len("first")) {
		t.Fatalf("entries = %+v, want the first (5 bytes)", ix.Entries)
	}
}

func TestIndexEntryFields(t *testing.T) {
	mt := time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)
	body := bytes.Repeat([]byte("abc"), 100)
	ix, err := readIndex(t, archivetest.Build(
		spec{Name: "s.epub", Body: []byte("stored"), Modified: mt},
		spec{Name: "d.epub", Body: body, Method: archivetest.Deflate},
	), DefaultLimits())
	if err != nil || len(ix.Entries) != 2 {
		t.Fatalf("err=%v entries=%d", err, len(ix.Entries))
	}
	s, d := ix.Entries[0], ix.Entries[1]
	if s.Method != 0 || s.UncompressedSize != 6 || s.CompressedSize != 6 || s.CRC32 == 0 || s.Modified.Year() != 2020 {
		t.Errorf("stored entry = %+v", s)
	}
	if d.Method != 8 || d.UncompressedSize != uint64(len(body)) || d.CompressedSize >= d.UncompressedSize {
		t.Errorf("deflated entry = %+v", d)
	}
}

func TestEntryLimit(t *testing.T) {
	ix, err := readIndex(t, archivetest.BuildMany(10000), DefaultLimits())
	if err != nil {
		t.Fatalf("10000 entries: %v", err)
	}
	if len(ix.Entries) != 10000 {
		t.Fatalf("kept = %d, want 10000", len(ix.Entries))
	}
	assertCode(t, mustErr(readIndex(t, archivetest.BuildMany(10001), DefaultLimits())), CodeTooManyEntries)

	// counted before filtering: 10001 ignorable entries still fail
	specs := make([]spec, 10001)
	for i := range specs {
		specs[i] = spec{Name: fmt.Sprintf("n%05d.txt", i)}
	}
	assertCode(t, mustErr(readIndex(t, archivetest.Build(specs...), DefaultLimits())), CodeTooManyEntries)
}

func mustErr(_ Index, err error) error { return err }

func assertCode(t *testing.T, err error, want ErrorCode) {
	t.Helper()
	var ue *UnreadableError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v (%T), want *UnreadableError{%s}", err, err, want)
	}
	if ue.Code != want {
		t.Fatalf("code = %s, want %s", ue.Code, want)
	}
}

func TestIndexErrors(t *testing.T) {
	valid := archivetest.Build(spec{Name: "a.epub", Body: bytes.Repeat([]byte("q"), 400)})
	cases := []struct {
		name string
		data []byte
	}{
		{"garbage", bytes.Repeat([]byte("this is not a zip file. "), 50)},
		{"truncated", archivetest.Truncate(valid, len(valid)-10)},
		{"truncated mid-copy", archivetest.Truncate(valid, len(valid)/2)},
		{"empty", nil},
		{"tiny", []byte("PK")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readIndex(t, tc.data, DefaultLimits())
			assertCode(t, err, CodeCorrupt)
		})
	}
	t.Run("zero entries is readable", func(t *testing.T) {
		ix, err := readIndex(t, archivetest.Build(), DefaultLimits())
		if err != nil || len(ix.Entries) != 0 {
			t.Fatalf("err=%v entries=%d", err, len(ix.Entries))
		}
	})
}

type failingReaderAt struct{ err error }

func (f failingReaderAt) ReadAt([]byte, int64) (int, error) { return 0, f.err }

type slowReaderAt struct {
	inner io.ReaderAt
	delay time.Duration
}

func (s slowReaderAt) ReadAt(p []byte, off int64) (int, error) {
	time.Sleep(s.delay)
	return s.inner.ReadAt(p, off)
}

func TestIndexIOError(t *testing.T) {
	_, err := ReadIndex(context.Background(), failingReaderAt{errors.New("disk on fire")}, 4096, DefaultLimits())
	assertCode(t, err, CodeIOError)
}

func TestIndexTimeout(t *testing.T) {
	data := archivetest.Build(spec{Name: "a.epub", Body: []byte("x")})
	slow := slowReaderAt{bytes.NewReader(data), 1500 * time.Millisecond}

	l := DefaultLimits()
	l.IndexTimeout = 50 * time.Millisecond
	start := time.Now()
	_, err := ReadIndex(context.Background(), slow, int64(len(data)), l)
	assertCode(t, err, CodeTimeout)
	if d := time.Since(start); d > time.Second {
		t.Errorf("returned after %v; the deadline must not wait for the slow reader", d)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = ReadIndex(ctx, slow, int64(len(data)), DefaultLimits())
	assertCode(t, err, CodeTimeout)
}

func TestDefaultLimits(t *testing.T) {
	l := DefaultLimits()
	want := Limits{MaxEntries: 10_000, MaxNameBytes: 1024, MaxSegments: 32, RatioMinOutput: 1 << 20, MaxRatio: 100, MemSpill: 16 << 20, IndexTimeout: 30 * time.Second}
	if l != want {
		t.Fatalf("DefaultLimits = %+v, want %+v", l, want)
	}
}

func TestIndexSignature(t *testing.T) {
	a := IndexSignature([]domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF})
	if len(a) != 16 || strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("signature = %q, want 16 lowercase hex chars", a)
	}
	if b := IndexSignature([]domain.FileType{domain.FileTypePDF, domain.FileTypeEPUB}); a != b {
		t.Errorf("order must not matter: %q vs %q", a, b)
	}
	if b := IndexSignature([]domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF}); a != b {
		t.Errorf("not deterministic: %q vs %q", a, b)
	}
	withCBX := IndexSignature([]domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF, domain.FileTypeCBX})
	if withCBX == a {
		t.Error("toggling CBX must change the signature (Q12)")
	}
	if IndexSignature(nil) == a {
		t.Error("different sets must differ")
	}
	seen := map[string]bool{}
	for _, set := range [][]domain.FileType{nil, {domain.FileTypeEPUB}, {domain.FileTypePDF}, {domain.FileTypeEPUB, domain.FileTypePDF}, {domain.FileTypeCBX}, domain.AllFileTypes} {
		s := IndexSignature(set)
		if seen[s] {
			t.Errorf("collision for %v", set)
		}
		seen[s] = true
	}
	ss := make([]string, 0, len(seen))
	for s := range seen {
		ss = append(ss, s)
	}
	sort.Strings(ss)
}
