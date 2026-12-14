package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// Red in T006 (stubs return zero values); green in T008.

type fixture struct {
	o   *Opener
	lib string // canonical library root
	tmp string // Opener.TempDir
}

// newFixture writes zips (name -> bytes) under a fresh library root and
// returns an Opener confined to it. mutate may adjust the Limits.
func newFixture(t *testing.T, mutate func(*Limits), zips map[string][]byte) *fixture {
	t.Helper()
	base := t.TempDir()
	lib, imp, tmp := filepath.Join(base, "lib"), filepath.Join(base, "imp"), filepath.Join(base, "tmp")
	for _, d := range []string{lib, imp, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range zips {
		p := filepath.Join(lib, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := pathx.New(lib, imp, true)
	if err != nil {
		t.Fatal(err)
	}
	l := DefaultLimits()
	if mutate != nil {
		mutate(&l)
	}
	return &fixture{o: &Opener{Paths: res, TempDir: tmp, Limits: l}, lib: res.RootPath(pathx.RootLibrary), tmp: tmp}
}

// pseudoBody returns n compressible but non-trivial bytes.
func pseudoBody(n int, seed int64) []byte {
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	for i := range b {
		b[i] = "abcdefghijklmnop"[r.Intn(16)]
	}
	return b
}

func wantOf(body []byte) Want {
	return Want{Size: int64(len(body)), CRC: crc32.ChecksumIEEE(body)}
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func readAllAt(t *testing.T, r io.ReaderAt, size int64) []byte {
	t.Helper()
	b, err := io.ReadAll(io.NewSectionReader(r, 0, size))
	if err != nil {
		t.Fatalf("read materialized: %v", err)
	}
	return b
}

func TestMaterializeStoredIsSectionReader(t *testing.T) {
	body := pseudoBody(5000, 1)
	f := newFixture(t, nil, map[string][]byte{"a.zip": archivetest.Build(spec{Name: "b.epub", Body: body})})
	r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", wantOf(body))
	if err != nil || r == nil || rel == nil {
		t.Fatalf("Materialize = %v, %v, %v", r, rel != nil, err)
	}
	defer rel()
	if _, ok := r.(*io.SectionReader); !ok {
		t.Fatalf("stored entry reader is %T, want *io.SectionReader", r)
	}
	if !bytes.Equal(readAllAt(t, r, int64(len(body))), body) {
		t.Fatal("content mismatch")
	}
}

func TestMaterializeDeflatedSmallIsBytesReader(t *testing.T) {
	body := pseudoBody(5000, 2)
	f := newFixture(t, nil, map[string][]byte{"a.zip": archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body})})
	r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", wantOf(body))
	if err != nil || r == nil || rel == nil {
		t.Fatalf("Materialize = %v, %v, %v", r, rel != nil, err)
	}
	defer rel()
	if _, ok := r.(*bytes.Reader); !ok {
		t.Fatalf("small deflated reader is %T, want *bytes.Reader", r)
	}
	if !bytes.Equal(readAllAt(t, r, int64(len(body))), body) {
		t.Fatal("content mismatch")
	}
	if got := dirEntries(t, f.tmp); len(got) != 0 {
		t.Fatalf("TempDir not empty: %v", got)
	}
}

func TestMaterializeDeflatedAboveMemSpillSpillsUnlinked(t *testing.T) {
	body := pseudoBody(20000, 3)
	f := newFixture(t, func(l *Limits) { l.MemSpill = 1024 }, map[string][]byte{"a.zip": archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body})})
	r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", wantOf(body))
	if err != nil || r == nil || rel == nil {
		t.Fatalf("Materialize = %v, %v, %v", r, rel != nil, err)
	}
	if _, ok := r.(*os.File); !ok {
		t.Fatalf("spilled reader is %T, want *os.File", r)
	}
	if got := dirEntries(t, f.tmp); len(got) != 0 {
		t.Fatalf("TempDir must be empty while the spill is open (unlinked inode): %v", got)
	}
	if !bytes.Equal(readAllAt(t, r, int64(len(body))), body) {
		t.Fatal("content mismatch")
	}
	if err := rel(); err != nil {
		t.Fatalf("release: %v", err)
	}
}

func TestMaterializeCRCMismatchLeavesNoFile(t *testing.T) {
	body := pseudoBody(20000, 4)
	lie := crc32.ChecksumIEEE(body) ^ 0xdeadbeef
	z := archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body, DeclCRC: new(lie)})
	for _, tc := range []struct {
		name     string
		memSpill int64
	}{{"memory", 1 << 20}, {"spill", 1024}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(l *Limits) { l.MemSpill = tc.memSpill }, map[string][]byte{"a.zip": z})
			r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", Want{Size: int64(len(body)), CRC: lie})
			if err == nil {
				if rel != nil {
					rel()
				}
				t.Fatalf("expected a CRC error, got reader %T", r)
			}
			if !errors.Is(err, zip.ErrChecksum) {
				t.Fatalf("err = %v, want it to wrap zip.ErrChecksum", err)
			}
			if r != nil {
				t.Fatal("reader must be nil on error")
			}
			if got := dirEntries(t, f.tmp); len(got) != 0 {
				t.Fatalf("file left behind: %v", got)
			}
		})
	}
}

type failingWriter struct {
	w    io.Writer
	left int
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if len(p) > f.left {
		n, _ := f.w.Write(p[:f.left])
		f.left = 0
		return n, errors.New("no space left on device")
	}
	f.left -= len(p)
	return f.w.Write(p)
}

func TestMaterializeSpillDiskFullLeavesNoFile(t *testing.T) {
	body := pseudoBody(20000, 5)
	f := newFixture(t, func(l *Limits) { l.MemSpill = 1024 }, map[string][]byte{"a.zip": archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body})})
	f.o.spillWrap = func(w io.Writer) io.Writer { return &failingWriter{w: w, left: 4096} }
	r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", wantOf(body))
	if err == nil {
		if rel != nil {
			rel()
		}
		t.Fatalf("expected ErrSpill, got reader %T", r)
	}
	if !errors.Is(err, ErrSpill) {
		t.Fatalf("err = %v, want ErrSpill", err)
	}
	if got := dirEntries(t, f.tmp); len(got) != 0 {
		t.Fatalf("file left behind: %v", got)
	}
}

func TestMaterializeSizeMismatch(t *testing.T) {
	body := pseudoBody(4096, 6)
	for _, tc := range []struct {
		name string
		decl uint64
	}{{"inflates more than declared", uint64(len(body)) - 1}, {"inflates fewer than declared", uint64(len(body)) + 7}} {
		t.Run(tc.name, func(t *testing.T) {
			z := archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body, DeclUncompressed: new(tc.decl)})
			f := newFixture(t, nil, map[string][]byte{"a.zip": z})
			r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", Want{Size: int64(tc.decl), CRC: crc32.ChecksumIEEE(body)})
			if err == nil && rel != nil {
				rel()
			}
			if !errors.Is(err, ErrSizeMismatch) || r != nil {
				t.Fatalf("got (%T, %v), want ErrSizeMismatch and nil reader", r, err)
			}
		})
	}
}

func TestMaterializeRatioWhileInflating(t *testing.T) {
	// 4 MiB of zeros deflates to ~4 KiB. The header lies about the compressed
	// size so the index-time ratio check passes; the inflate-time check must
	// still stop it (output > 1 MiB and ratio > 100).
	body := make([]byte, 4<<20)
	z := archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body, DeclCompressed: new(uint64(100_000))})
	f := newFixture(t, nil, map[string][]byte{"a.zip": z})
	r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", wantOf(body))
	if err == nil && rel != nil {
		rel()
	}
	if !errors.Is(err, ErrRatio) || r != nil {
		t.Fatalf("got (%T, %v), want ErrRatio and nil reader", r, err)
	}
}

func TestMaterializeEntryChangedAndNotFound(t *testing.T) {
	body := pseudoBody(3000, 7)
	f := newFixture(t, nil, map[string][]byte{"a.zip": archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body})})
	w := wantOf(body)
	cases := []struct {
		name  string
		entry string
		want  Want
		err   error
	}{
		{"size differs", "b.epub", Want{Size: w.Size + 1, CRC: w.CRC}, ErrEntryChanged},
		{"crc differs", "b.epub", Want{Size: w.Size, CRC: w.CRC ^ 1}, ErrEntryChanged},
		{"missing entry", "nope.epub", w, ErrEntryNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, rel, err := f.o.Materialize(context.Background(), "a.zip", tc.entry, tc.want)
			if err == nil && rel != nil {
				rel()
			}
			if !errors.Is(err, tc.err) || r != nil {
				t.Fatalf("got (%T, %v), want %v and nil reader", r, err, tc.err)
			}
		})
	}
}

// fdsUnder lists the open fds of this process that point under root.
func fdsUnder(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd: %v", err)
	}
	for _, e := range ents {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err == nil && strings.HasPrefix(target, root+string(filepath.Separator)) {
			out[e.Name()] = target
		}
	}
	return out
}

func TestOpenerOpensReadOnly(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc/self/fdinfo")
	}
	body := pseudoBody(8000, 8)
	f := newFixture(t, nil, map[string][]byte{"s.zip": archivetest.Build(spec{Name: "b.epub", Body: body}),
		"d.zip": archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body})})
	var streams []Stream
	for _, z := range []string{"s.zip", "d.zip"} {
		s, err := f.o.Stream(context.Background(), z, "b.epub", wantOf(body))
		if err != nil || s == nil {
			t.Fatalf("Stream(%s) = %v, %v", z, s, err)
		}
		streams = append(streams, s)
	}
	defer func() {
		for _, s := range streams {
			s.Close()
		}
	}()
	fds := fdsUnder(t, f.lib)
	if len(fds) == 0 {
		t.Fatal("no fd under the library root while streams are open")
	}
	for fd, target := range fds {
		info, err := os.ReadFile("/proc/self/fdinfo/" + fd)
		if err != nil {
			t.Fatal(err)
		}
		var flags int64 = -1
		for line := range strings.SplitSeq(string(info), "\n") {
			if v, ok := strings.CutPrefix(line, "flags:"); ok {
				flags, _ = strconv.ParseInt(strings.TrimSpace(v), 8, 64)
			}
		}
		if flags < 0 || flags&3 != 0 { // O_ACCMODE bits must be O_RDONLY (0)
			t.Fatalf("fd %s (%s) flags=%o, want O_RDONLY", fd, target, flags)
		}
	}
}

func TestOpenerCounter(t *testing.T) {
	b1, b2 := pseudoBody(2000, 9), pseudoBody(2000, 10)
	f := newFixture(t, nil, map[string][]byte{
		"a.zip": archivetest.Build(spec{Name: "x.epub", Body: b1}, spec{Name: "y.epub", Body: b2}),
		"b.zip": archivetest.Build(spec{Name: "x.epub", Body: b1}),
	})
	mat := func(ctx context.Context, z, e string, body []byte) {
		t.Helper()
		r, rel, err := f.o.Materialize(ctx, z, e, wantOf(body))
		if err != nil || r == nil {
			t.Fatalf("Materialize(%s,%s) = %v, %v", z, e, r, err)
		}
		rel()
	}
	if f.o.Opened() != 0 {
		t.Fatalf("fresh Opened() = %d", f.o.Opened())
	}
	mat(context.Background(), "a.zip", "x.epub", b1)
	mat(context.Background(), "a.zip", "y.epub", b2)
	if got := f.o.Opened(); got != 2 {
		t.Fatalf("no session: Opened() = %d, want 2 (one per open)", got)
	}
	ctx, release := f.o.WithSession(context.Background())
	defer release()
	mat(ctx, "a.zip", "x.epub", b1)
	if got := f.o.Opened(); got != 3 {
		t.Fatalf("session miss: Opened() = %d, want 3", got)
	}
	mat(ctx, "a.zip", "y.epub", b2) // session hit
	mat(ctx, "a.zip", "x.epub", b1) // session hit
	if got := f.o.Opened(); got != 3 {
		t.Fatalf("session hits must not count: Opened() = %d, want 3", got)
	}
	mat(ctx, "b.zip", "x.epub", b1)
	if got := f.o.Opened(); got != 4 {
		t.Fatalf("second zip in session: Opened() = %d, want 4", got)
	}
}
