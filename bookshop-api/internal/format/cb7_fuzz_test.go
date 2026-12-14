package format

// Fuzz targets for CB7/CBZ comic metadata (T082).
//
// 30 s smoke (from bookshop-api/):
//
//	go test ./internal/format/ -run=^$ -fuzz=FuzzCB7ComicInfo -fuzztime=30s
//	go test ./internal/format/ -run=^$ -fuzz=FuzzCB7Archive -fuzztime=30s   (lighter extra)
//
// FuzzCB7ComicInfo feeds arbitrary bytes as ComicInfo.xml through the real
// readComicInfo path (via an in-memory archive) so a panic in the parser fails
// the fuzzer. FuzzCB7Archive feeds arbitrary bytes as a whole archive to the
// public CBZ extractor (the 7z reader is wrapped in recover() in production, so
// the public call must return an error rather than panic).
// Corpora: testdata/fuzz/FuzzCB7ComicInfo/ and testdata/fuzz/FuzzCB7Archive/.

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type memArchive struct{ files map[string][]byte }

func (m memArchive) Entries() []archiveEntry {
	var out []archiveEntry
	i := 0
	for n, b := range m.files {
		out = append(out, archiveEntry{Name: n, Size: uint64(len(b)), idx: i})
		i++
	}
	return out
}

func (m memArchive) Open(e archiveEntry) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(m.files[e.Name])), nil
}

func FuzzCB7ComicInfo(f *testing.F) {
	f.Add([]byte(`<?xml version="1.0"?><ComicInfo><Title>T</Title><Series>S</Series><Number>1</Number><Year>2020</Year><Writer>A</Writer><Manga>YesAndRightToLeft</Manga><PageCount>3</PageCount><LanguageISO>en</LanguageISO></ComicInfo>`))
	f.Add([]byte(`<ComicInfo><Title>`))
	f.Add([]byte(`<?xml version="1.0" encoding="bogus"?><ComicInfo/>`))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		a := memArchive{files: map[string][]byte{"ComicInfo.xml": data, "001.png": {0x89, 'P', 'N', 'G'}}}
		_ = readComicInfo(a)
	})
}

func FuzzCB7Archive(f *testing.F) {
	for _, rel := range []string{
		"cb7/test-comic-one.cb7", "cb7/test-comic-two.cb7",
		"hostile/garbage.cb7", "hostile/truncated.cb7",
	} {
		b, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r := bytes.NewReader(data)
		_, _ = CBZ{}.Extract(ctx, r, int64(len(data)))
		_, _ = CBZ{}.Cover(ctx, r, int64(len(data)))
	})
}
