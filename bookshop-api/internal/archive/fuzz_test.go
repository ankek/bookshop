package archive

import (
	"bytes"
	"context"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// R-5: seeds are in-memory archivetest.Build outputs plus a few tiny
// synthetic files under internal/format/testdata/hostile/zip/. Crashers land
// in internal/archive/testdata/fuzz/.

const fuzzAllocBudget = 64 << 20

func fuzzSeeds(f *testing.F) {
	body := pseudoBody(3000, 30)
	for _, z := range [][]byte{
		archivetest.Build(),
		archivetest.Build(spec{Name: "a.epub", Body: body}),
		archivetest.Build(spec{Name: "a.epub", Method: archivetest.Deflate, Body: body}, spec{Name: "c.jpg", Body: body}),
		archivetest.Build(spec{Name: "a.epub", Method: archivetest.Deflate, Body: body, DeclCRC: new(uint32(1))}),
		archivetest.Build(spec{Name: "a.epub", Method: archivetest.Deflate, Body: body, DeclUncompressed: new(uint64(10))}),
		archivetest.Build(spec{Name: "a.epub", Method: archivetest.Deflate, Body: make([]byte, 3<<20), DeclCompressed: new(uint64(100_000))}),
		archivetest.Build(spec{RawName: []byte{0xff, 0xfe, '.', 'e', 'p', 'u', 'b'}, Body: body}),
		archivetest.Build(spec{Name: "../x.epub", Body: body}, spec{Name: "l.epub", Mode: archivetest.ModeSymlink, Body: body}),
		archivetest.Build(spec{Name: "e.epub", Encrypted: true, Body: body}, spec{Name: "z.epub", Method: archivetest.BZip2, Body: body}),
		archivetest.Truncate(archivetest.Build(spec{Name: "a.epub", Method: archivetest.Deflate, Body: body}), 200),
		archivetest.BuildMany(50),
	} {
		f.Add(z, uint8(0), uint32(0))
		f.Add(z, uint8(1), uint32(1500))
	}
	matches, _ := filepath.Glob(filepath.Join("..", "format", "testdata", "hostile", "zip", "*"))
	if len(matches) == 0 {
		f.Fatal("no seeds under internal/format/testdata/hostile/zip/")
	}
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b, uint8(0), uint32(0))
	}
}

func allocGrowth(before uint64) uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc - before
}

func totalAlloc() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}

func FuzzArchiveIndex(f *testing.F) {
	fuzzSeeds(f)
	l := DefaultLimits()
	f.Fuzz(func(t *testing.T, data []byte, _ uint8, _ uint32) {
		before := totalAlloc()
		ix, err := ReadIndex(context.Background(), bytes.NewReader(data), int64(len(data)), l)
		if err != nil {
			if _, ok := err.(*UnreadableError); !ok {
				t.Fatalf("error is %T, want *UnreadableError", err)
			}
		}
		if len(ix.Entries) > l.MaxEntries {
			t.Fatalf("%d entries exceed MaxEntries", len(ix.Entries))
		}
		seen := map[string]bool{}
		for _, e := range ix.Entries {
			if len(e.Name) > l.MaxNameBytes || strings.Count(e.Name, "/")+1 > l.MaxSegments ||
				strings.HasPrefix(e.Name, "/") || strings.Contains(e.Name, "..") && hasDotDotSegment(e.Name) ||
				strings.ContainsAny(e.Name, "\\\x00") {
				t.Fatalf("unsafe kept name %q", e.Name)
			}
			if seen[e.Name] {
				t.Fatalf("duplicate kept name %q", e.Name)
			}
			seen[e.Name] = true
			if e.Method != 0 && e.Method != 8 {
				t.Fatalf("kept method %d", e.Method)
			}
		}
		if g := allocGrowth(before); g > fuzzAllocBudget {
			t.Fatalf("TotalAlloc grew %d bytes (> 64 MiB)", g)
		}
	})
}

func hasDotDotSegment(name string) bool {
	for s := range strings.SplitSeq(name, "/") {
		if s == ".." {
			return true
		}
	}
	return false
}

func FuzzEntryOpen(f *testing.F) {
	fuzzSeeds(f)
	base := f.TempDir()
	lib, imp, tmp := filepath.Join(base, "lib"), filepath.Join(base, "imp"), filepath.Join(base, "tmp")
	for _, d := range []string{lib, imp, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			f.Fatal(err)
		}
	}
	res, err := pathx.New(lib, imp, true)
	if err != nil {
		f.Fatal(err)
	}
	l := DefaultLimits()
	l.MemSpill = 2048 // exercise the spill path on tiny inputs
	o := &Opener{Paths: res, TempDir: tmp, Limits: l}
	f.Fuzz(func(t *testing.T, data []byte, idx uint8, off uint32) {
		before := totalAlloc()
		ix, err := ReadIndex(context.Background(), bytes.NewReader(data), int64(len(data)), l)
		if err != nil || len(ix.Entries) == 0 {
			return
		}
		if err := os.WriteFile(filepath.Join(lib, "z.zip"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		e := ix.Entries[int(idx)%len(ix.Entries)]
		w := Want{Size: int64(e.UncompressedSize), CRC: e.CRC32}

		r, rel, err := o.Materialize(context.Background(), "z.zip", e.Name, w)
		if err == nil {
			if r == nil || rel == nil {
				t.Fatal("Materialize returned nil reader/release without an error")
			}
			b, rerr := io.ReadAll(io.NewSectionReader(r, 0, w.Size))
			if rerr != nil || int64(len(b)) != w.Size || crc32.ChecksumIEEE(b) != w.CRC {
				t.Fatalf("materialized entry does not match Want: len=%d err=%v", len(b), rerr)
			}
			rel()
		}
		if got := dirEntries(t, tmp); len(got) != 0 {
			t.Fatalf("spill left files: %v", got)
		}

		s, err := o.Stream(context.Background(), "z.zip", e.Name, w)
		if err == nil {
			if s == nil {
				t.Fatal("Stream returned nil without an error")
			}
			if s.Size() != w.Size {
				t.Fatalf("Size() = %d, want %d", s.Size(), w.Size)
			}
			pos := int64(off) % (w.Size + 1)
			if p, serr := s.Seek(pos, io.SeekStart); serr == nil && p == pos {
				n, _ := io.Copy(io.Discard, io.LimitReader(s, 1<<20))
				if n > w.Size-pos {
					t.Fatalf("read %d bytes past the end", n-(w.Size-pos))
				}
			}
			s.Close()
		}
		if g := allocGrowth(before); g > fuzzAllocBudget {
			t.Fatalf("TotalAlloc grew %d bytes (> 64 MiB)", g)
		}
	})
}
