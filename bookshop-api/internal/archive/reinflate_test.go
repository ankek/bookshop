package archive

import (
	"archive/zip"
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"math/rand"
	"sync/atomic"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// Red in T006 (stub seeker returns nothing); green in T008.

type countingReaderAt struct {
	r     io.ReaderAt
	bytes atomic.Int64
	calls atomic.Int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.bytes.Add(int64(n))
	c.calls.Add(1)
	return n, err
}

// seekerOver builds a reinflateSeeker over a deflated entry of body, counting
// inflater opens and the bytes read from the underlying zip.
func seekerOver(t *testing.T, body []byte) (*reinflateSeeker, *int, *countingReaderAt) {
	t.Helper()
	data := archivetest.Build(spec{Name: "b.epub", Method: archivetest.Deflate, Body: body})
	cr := &countingReaderAt{r: bytes.NewReader(data)}
	zr, err := zip.NewReader(cr, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	opens := 0
	f := zr.File[0]
	s := newReinflateSeeker(func() (io.ReadCloser, error) { opens++; return f.Open() }, int64(len(body)))
	return s, &opens, cr
}

func TestReinflateSeekerProperty(t *testing.T) {
	body := pseudoBody(2<<20+12345, 20)
	s, _, _ := seekerOver(t, body)
	defer s.Close()
	ref := bytes.NewReader(body)
	rng := rand.New(rand.NewSource(42))
	for i := range 300 {
		switch rng.Intn(3) {
		case 0: // seek
			whence := []int{io.SeekStart, io.SeekCurrent, io.SeekEnd}[rng.Intn(3)]
			var off int64
			switch whence {
			case io.SeekStart:
				off = rng.Int63n(int64(len(body)) + 100)
			case io.SeekCurrent:
				off = rng.Int63n(1<<21) - 1<<20
			case io.SeekEnd:
				off = -rng.Int63n(int64(len(body)) + 100)
			}
			gp, ge := s.Seek(off, whence)
			wp, we := ref.Seek(off, whence)
			if (ge == nil) != (we == nil) || (ge == nil && gp != wp) {
				t.Fatalf("op %d Seek(%d,%d) = %d,%v; bytes.Reader = %d,%v", i, off, whence, gp, ge, wp, we)
			}
		default: // read
			n := 1 + rng.Intn(70000)
			got, want := make([]byte, n), make([]byte, n)
			gn, ge := io.ReadFull(s, got)
			wn, we := io.ReadFull(ref, want)
			if gn != wn || !errors.Is(ge, we) && !(ge == nil && we == nil) || !bytes.Equal(got[:gn], want[:wn]) {
				t.Fatalf("op %d ReadFull(%d) = %d,%v; bytes.Reader = %d,%v (or content differs)", i, n, gn, ge, wn, we)
			}
		}
	}
}

func TestReinflateSeekEndReadsNothing(t *testing.T) {
	body := pseudoBody(300000, 21)
	s, opens, cr := seekerOver(t, body)
	defer s.Close()
	cr.bytes.Store(0)
	pos, err := s.Seek(0, io.SeekEnd)
	if err != nil || pos != int64(len(body)) {
		t.Fatalf("Seek(0, SeekEnd) = %d, %v; want %d", pos, err, len(body))
	}
	if cr.bytes.Load() != 0 || *opens != 0 {
		t.Fatalf("Seek(0, SeekEnd) read %d bytes and opened %d inflaters; want 0 and 0", cr.bytes.Load(), *opens)
	}
	if pos, err = s.Seek(0, io.SeekStart); err != nil || pos != 0 {
		t.Fatalf("Seek back to start = %d, %v", pos, err)
	}
}

func TestReinflateForwardSeekReusesInflater(t *testing.T) {
	body := pseudoBody(4<<20, 22)
	s, opens, _ := seekerOver(t, body)
	defer s.Close()
	check := func(off int64) {
		t.Helper()
		b := make([]byte, 100)
		if _, err := io.ReadFull(s, b); err != nil || !bytes.Equal(b, body[off:off+100]) {
			t.Fatalf("content at %d wrong (err %v)", off, err)
		}
	}
	check(0)
	if *opens != 1 {
		t.Fatalf("opens after first read = %d, want 1", *opens)
	}
	pos := int64(100)
	// Forward within 1 MiB: reuse the live inflater.
	target := pos + (1 << 20) - 1
	if p, err := s.Seek(target, io.SeekStart); err != nil || p != target {
		t.Fatalf("forward seek = %d, %v", p, err)
	}
	check(target)
	if *opens != 1 {
		t.Fatalf("forward seek within 1 MiB reopened (opens=%d)", *opens)
	}
	pos = target + 100
	// Backward: reopen.
	if _, err := s.Seek(10, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	check(10)
	if *opens != 2 {
		t.Fatalf("backward seek opens=%d, want 2", *opens)
	}
	// Forward beyond 1 MiB: reopen.
	target = 110 + (1 << 20) + 1
	if _, err := s.Seek(target, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	check(target)
	if *opens != 3 {
		t.Fatalf("forward seek beyond 1 MiB opens=%d, want 3", *opens)
	}
	_ = pos
}

// openStream writes a single-entry zip and opens a Stream on it.
func openStream(t *testing.T, e spec, w Want) Stream {
	t.Helper()
	f := newFixture(t, nil, map[string][]byte{"a.zip": archivetest.Build(e)})
	s, err := f.o.Stream(t.Context(), "a.zip", e.Name, w)
	if err != nil || s == nil {
		t.Fatalf("Stream = %v, %v", s, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestStreamBasics(t *testing.T) {
	body := pseudoBody(9000, 23)
	for _, m := range []uint16{archivetest.Store, archivetest.Deflate} {
		s := openStream(t, spec{Name: "b.epub", Method: m, Body: body}, wantOf(body))
		if s.Size() != int64(len(body)) || s.Stored() != (m == archivetest.Store) || s.ZipModTime().IsZero() {
			t.Fatalf("method %d: Size=%d Stored=%v ModTime=%v", m, s.Size(), s.Stored(), s.ZipModTime())
		}
		if end, err := s.Seek(0, io.SeekEnd); err != nil || end != int64(len(body)) {
			t.Fatalf("method %d: SeekEnd = %d, %v", m, end, err)
		}
		if _, err := s.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(s)
		if err != nil || !bytes.Equal(got, body) || s.Err() != nil {
			t.Fatalf("method %d: ReadAll err=%v equal=%v Err()=%v", m, err, bytes.Equal(got, body), s.Err())
		}
	}
}

func TestStreamCRCWithholdsLastByte(t *testing.T) {
	body := pseudoBody(20000, 24)
	lie := crc32.ChecksumIEEE(body) ^ 0x1badb002
	e := spec{Name: "b.epub", Method: archivetest.Deflate, Body: body, DeclCRC: new(lie)}
	w := Want{Size: int64(len(body)), CRC: lie}

	t.Run("full read from 0 withholds the final byte", func(t *testing.T) {
		s := openStream(t, e, w)
		var got []byte
		var last error
		buf := make([]byte, 777)
		for range 1000 {
			n, err := s.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				last = err
				break
			}
		}
		if last == nil || last == io.EOF {
			t.Fatalf("final read error = %v, want a CRC error (not EOF)", last)
		}
		if !errors.Is(last, zip.ErrChecksum) {
			t.Fatalf("error = %v, want zip.ErrChecksum", last)
		}
		if len(got) != len(body)-1 || !bytes.Equal(got, body[:len(body)-1]) {
			t.Fatalf("delivered %d bytes, want exactly %d (all but the last)", len(got), len(body)-1)
		}
		if s.Err() == nil {
			t.Fatal("Err() not set after the CRC failure")
		}
	})

	t.Run("range read never claims CRC", func(t *testing.T) {
		s := openStream(t, e, w)
		if _, err := s.Seek(5000, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(s)
		if err != nil || !bytes.Equal(got, body[5000:]) || s.Err() != nil {
			t.Fatalf("range read: err=%v len=%d Err()=%v; want the full tail and no error", err, len(got), s.Err())
		}
	})

	t.Run("good CRC delivers every byte", func(t *testing.T) {
		s := openStream(t, spec{Name: "b.epub", Method: archivetest.Deflate, Body: body}, wantOf(body))
		got, err := io.ReadAll(s)
		if err != nil || !bytes.Equal(got, body) || s.Err() != nil {
			t.Fatalf("err=%v len=%d Err()=%v", err, len(got), s.Err())
		}
	})
}
