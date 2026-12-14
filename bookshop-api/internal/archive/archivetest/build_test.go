package archivetest_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

func open(t *testing.T, data []byte) *zip.Reader {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		t.Fatalf("zip.NewReader: %v", err)
	}
	return zr
}

func readAll(t *testing.T, f *zip.File) ([]byte, error) {
	t.Helper()
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func TestBuildStoreAndDeflateRoundTrip(t *testing.T) {
	body := bytes.Repeat([]byte("hello "), 1000)
	zr := open(t, archivetest.Build(
		archivetest.Spec{Name: "a.epub", Body: []byte("stored")},
		archivetest.Spec{Name: "d/b.epub", Body: body, Method: archivetest.Deflate},
		archivetest.Spec{Name: "dir/"},
	))
	if len(zr.File) != 3 {
		t.Fatalf("entries = %d, want 3", len(zr.File))
	}
	if zr.File[0].Method != zip.Store || zr.File[1].Method != zip.Deflate {
		t.Fatalf("methods = %d, %d", zr.File[0].Method, zr.File[1].Method)
	}
	for i, want := range [][]byte{[]byte("stored"), body} {
		got, err := readAll(t, zr.File[i])
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("entry %d: err=%v equal=%v", i, err, bytes.Equal(got, want))
		}
	}
	if zr.File[1].CompressedSize64 >= zr.File[1].UncompressedSize64 {
		t.Fatalf("deflate did not compress: %d >= %d", zr.File[1].CompressedSize64, zr.File[1].UncompressedSize64)
	}
	if !strings.HasSuffix(zr.File[2].Name, "/") {
		t.Fatalf("directory name = %q", zr.File[2].Name)
	}
}

func TestBuildRawNameAndFlags(t *testing.T) {
	cp437 := []byte{'c', 'a', 'f', 0x82, '.', 'e', 'p', 'u', 'b'}
	zr := open(t, archivetest.Build(
		archivetest.Spec{RawName: cp437, Body: []byte("x")},
		archivetest.Spec{Name: "книга.fb2", Body: []byte("x")},
		archivetest.Spec{Name: "книга2.fb2", Body: []byte("x"), Flags: archivetest.FlagUTF8},
	))
	if zr.File[0].Name != string(cp437) {
		t.Fatalf("raw name = %q, want %q", zr.File[0].Name, cp437)
	}
	if !zr.File[0].NonUTF8 {
		t.Error("invalid UTF-8 name without flag 0x800 must be NonUTF8")
	}
	if !zr.File[1].NonUTF8 {
		t.Error("valid UTF-8 name without flag 0x800: stdlib reports NonUTF8")
	}
	if zr.File[2].NonUTF8 {
		t.Error("flag 0x800 set: NonUTF8 must be false")
	}
	if zr.File[1].Name != "книга.fb2" {
		t.Errorf("name = %q", zr.File[1].Name)
	}
}

func TestBuildEncryptedAndDataDescriptor(t *testing.T) {
	zr := open(t, archivetest.Build(
		archivetest.Spec{Name: "enc.epub", Body: []byte("cipher"), Encrypted: true},
		archivetest.Spec{Name: "dd.epub", Body: []byte("descriptor body"), DataDescriptor: true},
		archivetest.Spec{Name: "ddd.epub", Body: bytes.Repeat([]byte("z"), 5000), DataDescriptor: true, Method: archivetest.Deflate},
	))
	if zr.File[0].Flags&archivetest.FlagEncrypted == 0 {
		t.Error("encrypted flag missing")
	}
	for i, want := range []string{"descriptor body", strings.Repeat("z", 5000)} {
		f := zr.File[i+1]
		if f.Flags&archivetest.FlagDataDescriptor == 0 {
			t.Errorf("%s: data descriptor flag missing", f.Name)
		}
		got, err := readAll(t, f)
		if err != nil || string(got) != want {
			t.Errorf("%s: err=%v len=%d", f.Name, err, len(got))
		}
	}
}

func TestBuildMethodsAndMode(t *testing.T) {
	zr := open(t, archivetest.Build(
		archivetest.Spec{Name: "bz.epub", Body: []byte("x"), Method: archivetest.BZip2},
		archivetest.Spec{Name: "lz.epub", Body: []byte("x"), Method: archivetest.LZMA},
		archivetest.Spec{Name: "link.epub", Body: []byte("target"), Mode: archivetest.ModeSymlink},
		archivetest.Spec{Name: "plain.epub", Body: []byte("x"), Mode: archivetest.ModeRegular},
	))
	if zr.File[0].Method != 12 || zr.File[1].Method != 14 {
		t.Errorf("methods = %d, %d", zr.File[0].Method, zr.File[1].Method)
	}
	if zr.File[2].Mode()&fs.ModeSymlink == 0 {
		t.Errorf("symlink mode = %v", zr.File[2].Mode())
	}
	if zr.File[3].Mode().Type() != 0 {
		t.Errorf("regular mode = %v", zr.File[3].Mode())
	}
}

func TestBuildLiesAreDeclared(t *testing.T) {
	zr := open(t, archivetest.Build(
		archivetest.Spec{Name: "size.epub", Body: []byte("abcdef"), DeclUncompressed: new(uint64(3))},
		archivetest.Spec{Name: "crc.epub", Body: []byte("abcdef"), DeclCRC: new(uint32(0xDEADBEEF))},
		archivetest.Spec{Name: "csize.epub", Body: []byte("abcdef"), DeclCompressed: new(uint64(1))},
	))
	if zr.File[0].UncompressedSize64 != 3 {
		t.Errorf("declared size = %d, want 3", zr.File[0].UncompressedSize64)
	}
	if zr.File[1].CRC32 != 0xDEADBEEF {
		t.Errorf("declared CRC = %x", zr.File[1].CRC32)
	}
	if _, err := readAll(t, zr.File[1]); !errors.Is(err, zip.ErrChecksum) {
		t.Errorf("lying CRC read err = %v, want ErrChecksum", err)
	}
	if zr.File[2].CompressedSize64 != 1 {
		t.Errorf("declared compressed = %d", zr.File[2].CompressedSize64)
	}
}

func TestBuildZip64Extra(t *testing.T) {
	zr := open(t, archivetest.Build(
		archivetest.Spec{Name: "big.epub", Body: []byte("sixty-four"), Zip64: true},
		archivetest.Spec{Name: "big2.epub", Body: []byte("sixty-four"), Zip64: true, DataDescriptor: true, Method: archivetest.Deflate},
	))
	for _, f := range zr.File {
		if f.UncompressedSize64 != 10 {
			t.Errorf("%s: size = %d, want 10", f.Name, f.UncompressedSize64)
		}
		got, err := readAll(t, f)
		if err != nil || string(got) != "sixty-four" {
			t.Errorf("%s: err=%v got=%q", f.Name, err, got)
		}
	}
}

func TestBuildMetadata(t *testing.T) {
	mt := time.Date(2021, 7, 9, 13, 24, 36, 0, time.UTC)
	zr := open(t, archivetest.Build(
		archivetest.Spec{Name: "t.epub", Modified: mt, Comment: "entry comment"},
		archivetest.Spec{Name: "u.epub"},
	))
	if got := zr.File[0].Modified; got.Year() != 2021 || got.Month() != 7 || got.Day() != 9 || got.Hour() != 13 || got.Minute() != 24 {
		t.Errorf("modified = %v", got)
	}
	if zr.File[0].Comment != "entry comment" {
		t.Errorf("comment = %q", zr.File[0].Comment)
	}
	if y := zr.File[1].Modified.Year(); y != 1980 {
		t.Errorf("default year = %d", y)
	}
}

func TestBuildEmptyAndTruncate(t *testing.T) {
	if zr := open(t, archivetest.Build()); len(zr.File) != 0 {
		t.Fatalf("empty zip has %d entries", len(zr.File))
	}
	full := archivetest.Build(archivetest.Spec{Name: "a.epub", Body: bytes.Repeat([]byte("q"), 500)})
	cut := archivetest.Truncate(full, len(full)-10)
	if len(cut) != len(full)-10 {
		t.Fatalf("len = %d", len(cut))
	}
	if _, err := zip.NewReader(bytes.NewReader(cut), int64(len(cut))); err == nil {
		t.Fatal("truncated zip opened without error")
	}
	if !bytes.Equal(archivetest.Truncate(full, -1), full) || !bytes.Equal(archivetest.Truncate(full, len(full)+5), full) {
		t.Error("out of range n must keep the whole file")
	}
	cut[0] ^= 0xFF
	if full[0] == cut[0] {
		t.Error("Truncate must copy")
	}
}

func TestBuildMany(t *testing.T) {
	for _, n := range []int{0, 1, 10000, 10001} {
		zr := open(t, archivetest.BuildMany(n))
		if len(zr.File) != n {
			t.Fatalf("BuildMany(%d) = %d entries", n, len(zr.File))
		}
		if n > 0 && zr.File[n-1].Name != archivetest.ManyName(n-1) {
			t.Fatalf("last name = %q", zr.File[n-1].Name)
		}
	}
	if archivetest.ManyName(0) == archivetest.ManyName(1) || archivetest.ManyName(10000) == archivetest.ManyName(9999) {
		t.Error("names must be distinct")
	}
}
