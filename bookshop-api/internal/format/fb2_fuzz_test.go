package format

// Fuzz target for the FB2 extractor (T082).
//
// 30 s smoke (from bookshop-api/):
//
//	go test ./internal/format/ -run=^$ -fuzz=FuzzFB2 -fuzztime=30s
//
// Corpus: testdata/fuzz/FuzzFB2/ (committed; replayed by plain `go test`).
// FB2 has no recover() in production, so any panic in scanFB2 fails the
// fuzzer. The public entrypoints (Extract/Cover) must also return normally.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func FuzzFB2(f *testing.F) {
	for _, rel := range []string{
		"fb2/test-book-one.fb2", "fb2/test-book-two-cp1251.fb2",
		"hostile/garbage.fb2", "hostile/truncated.fb2",
	} {
		b, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add(fb2Latin1Doc("windows-1252"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r := bytes.NewReader(data)
		// Direct inner parser: a panic here is a crasher.
		_, _ = scanFB2(ctx, r, int64(len(data)), true)
		// Public entrypoints: must return (value, error), never panic.
		_, _ = FB2{}.Extract(ctx, r, int64(len(data)))
		_, _ = FB2{}.Cover(ctx, r, int64(len(data)))
	})
}
