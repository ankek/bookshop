package mobi

// Fuzz target for the EXTH block parser and record-0 parsing (T082).
// (FuzzParse for whole files lives in mobi_test.go, T075.)
//
// 30 s smoke (from bookshop-api/):
//
//	go test ./internal/format/mobi/ -run=^$ -fuzz=FuzzEXTH -fuzztime=30s
//
// Corpus: testdata/fuzz/FuzzEXTH/ (committed; replayed by plain `go test`).
// parseEXTH and parseRecord0 are called directly (no recover), so any panic
// fails the fuzzer; errors must be typed (ErrCorrupt/ErrTruncated/ErrNotMOBI).

import (
	"bytes"
	"testing"
)

func FuzzEXTH(f *testing.F) {
	for _, rel := range []string{
		"mobi/test-book-one.mobi", "mobi/test-book-two.mobi", "azw3/test-book-two-hybrid.azw3",
		"drm/mobi-encrypted-type2.mobi", "hostile/truncated-record0.mobi",
	} {
		b := load(f, rel)
		if i := bytes.Index(b, []byte("EXTH")); i >= 0 {
			f.Add(b[i:])
		}
	}
	f.Add([]byte("EXTH\x00\x00\x00\x0c\x00\x00\x00\x00"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		if ex, err := parseEXTH(data); err == nil {
			// Exercise accessors over whatever parsed.
			for _, r := range ex.records {
				ex.all(r.Type)
				ex.first(r.Type)
			}
		} else if !typed(err) {
			t.Fatalf("untyped EXTH error: %v", err)
		}
		// Treat the same bytes as a whole record 0.
		_, err := parseRecord0(bytes.NewReader(data), int64(len(data)), recInfo{off: 0, end: uint64(len(data))})
		if err != nil && !typed(err) {
			t.Fatalf("untyped record0 error: %v", err)
		}
	})
}
