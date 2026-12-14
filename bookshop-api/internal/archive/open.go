package archive

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bookshop-app/bookshop/internal/pathx"
)

// Sentinels returned by Materialize and Stream (contracts/archive-package.md).
var (
	ErrEntryNotFound = errors.New("archive: entry not found")
	ErrEntryChanged  = errors.New("archive: entry size or CRC differs from the stored row")
	ErrSizeMismatch  = errors.New("archive: inflated size differs from the declared size")
	ErrRatio         = errors.New("archive: compression ratio exceeded while inflating")
	ErrSpill         = errors.New("archive: spill write failed")
)

// Want is the (size, CRC32) of the entry as stored in the database row; a
// mismatch with the central directory means ErrEntryChanged.
type Want struct {
	Size int64
	CRC  uint32
}

// Stream is a seekable view of one entry for downloads.
type Stream interface {
	io.ReadSeekCloser
	Size() int64
	Stored() bool
	ZipModTime() time.Time
	Err() error
}

// Opener opens zips only through Paths (RootLibrary). It is safe for
// concurrent use.
type Opener struct {
	Paths   *pathx.Resolver
	TempDir string
	Limits  Limits

	opened atomic.Int64
	// spillWrap, when non-nil, wraps the spill file writer (test hook for the
	// disk-full stub).
	spillWrap func(io.Writer) io.Writer
}

// Materialize returns random access to one entry's bytes after verifying it
// is still the entry described by w. Stored entries are served as a section of
// the zip (zero copy, the release func keeps the zip open); deflated entries
// are inflated into memory (<= MemSpill) or into an unlinked spill file. Every
// inflate is bounded by the ratio rule and by declared+1 bytes, and the CRC32
// is verified before a reader is returned.
func (o *Opener) Materialize(ctx context.Context, zipSub, entry string, w Want) (io.ReaderAt, func() error, error) {
	z, err := o.acquire(ctx, zipSub)
	if err != nil {
		return nil, nil, err
	}
	e, err := z.lookup(entry, w)
	if err != nil {
		z.release()
		return nil, nil, err
	}
	if e.Method == zip.Store {
		sr, err := storedSection(z, e)
		if err == nil {
			err = verifyStored(ctx, sr, e)
		}
		if err != nil {
			z.release()
			return nil, nil, err
		}
		var once sync.Once
		return sr, func() error { once.Do(z.release); return nil }, nil
	}
	r, rel, err := o.inflate(ctx, e)
	z.release() // inflated bytes no longer depend on the zip
	if err != nil {
		return nil, nil, err
	}
	return r, rel, nil
}

// Stream opens one entry for download. It never uses a session: the returned
// Stream owns the zip until Close.
func (o *Opener) Stream(ctx context.Context, zipSub, entry string, w Want) (Stream, error) {
	z, err := o.openZip(ctx, zipSub)
	if err != nil {
		return nil, err
	}
	e, err := z.lookup(entry, w)
	if err != nil {
		z.release()
		return nil, err
	}
	s := &entryStream{size: int64(e.UncompressedSize), mod: z.modTime, zr: z}
	if e.Method == zip.Store {
		sr, err := storedSection(z, e)
		if err != nil {
			z.release()
			return nil, err
		}
		s.rs, s.stored = sr, true
		return s, nil
	}
	f := e.file
	rs := newReinflateSeeker(func() (io.ReadCloser, error) { return f.Open() }, s.size)
	s.rs, s.rc, s.errFn = rs, rs, rs.Err
	return s, nil
}

// entryStream is the Stream implementation shared by stored and deflated
// entries.
type entryStream struct {
	rs     io.ReadSeeker
	rc     io.Closer // the reinflate seeker, nil for stored
	errFn  func() error
	size   int64
	stored bool
	mod    time.Time
	zr     *openZip
	once   sync.Once
}

func (s *entryStream) Read(p []byte) (int, error)                { return s.rs.Read(p) }
func (s *entryStream) Seek(off int64, whence int) (int64, error) { return s.rs.Seek(off, whence) }
func (s *entryStream) Size() int64                               { return s.size }
func (s *entryStream) Stored() bool                              { return s.stored }
func (s *entryStream) ZipModTime() time.Time                     { return s.mod }
func (s *entryStream) Err() error {
	if s.errFn != nil {
		return s.errFn()
	}
	return nil
}

func (s *entryStream) Close() error {
	var err error
	s.once.Do(func() {
		if s.rc != nil {
			err = s.rc.Close()
		}
		s.zr.release()
	})
	return err
}

// storedSection returns the raw bytes of a Store entry as a section of the zip.
func storedSection(z *openZip, e Entry) (*io.SectionReader, error) {
	if e.CompressedSize != e.UncompressedSize || e.UncompressedSize > math.MaxInt64 {
		return nil, fmt.Errorf("%w: stored entry %s", ErrSizeMismatch, e.Name)
	}
	off, err := e.file.DataOffset()
	if err != nil {
		return nil, fmt.Errorf("archive: locate %s: %w", e.Name, err)
	}
	return io.NewSectionReader(z.file, off, int64(e.UncompressedSize)), nil
}

// verifyStored streams a stored entry through the CRC32 once.
func verifyStored(ctx context.Context, sr *io.SectionReader, e Entry) error {
	h := crc32.NewIEEE()
	buf := make([]byte, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := sr.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("archive: read %s: %w", e.Name, err)
		}
	}
	if h.Sum32() != e.CRC32 {
		return fmt.Errorf("archive: %s: %w", e.Name, zip.ErrChecksum)
	}
	return nil
}

// countingByteReader feeds flate without read-ahead (it is an io.ByteReader)
// and counts the compressed bytes actually consumed, for the ratio rule.
type countingByteReader struct {
	br *bufio.Reader
	n  int64
}

func (c *countingByteReader) Read(p []byte) (int, error) {
	n, err := c.br.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *countingByteReader) ReadByte() (byte, error) {
	b, err := c.br.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

// inflate decompresses a deflated entry into memory or an unlinked spill.
func (o *Opener) inflate(ctx context.Context, e Entry) (io.ReaderAt, func() error, error) {
	if e.UncompressedSize > math.MaxInt64 {
		return nil, nil, fmt.Errorf("%w: %s", ErrSizeMismatch, e.Name)
	}
	declared := int64(e.UncompressedSize)
	raw, err := e.file.OpenRaw()
	if err != nil {
		return nil, nil, fmt.Errorf("archive: open %s: %w", e.Name, err)
	}
	cr := &countingByteReader{br: bufio.NewReader(raw)}
	fr := flate.NewReader(cr)
	defer fr.Close()

	var (
		buf  *bytes.Buffer
		file *os.File
		dst  io.Writer
	)
	if declared <= o.Limits.MemSpill {
		buf = bytes.NewBuffer(make([]byte, 0, min(declared, 64<<10)))
		dst = buf
	} else {
		file, err = os.CreateTemp(o.TempDir, "zx-*")
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrSpill, err)
		}
		// Unlink at once: the inode lives only as long as the descriptor.
		if err := os.Remove(file.Name()); err != nil {
			file.Close()
			return nil, nil, fmt.Errorf("%w: %v", ErrSpill, err)
		}
		dst = file
		if o.spillWrap != nil {
			dst = o.spillWrap(dst)
		}
	}
	fail := func(err error) (io.ReaderAt, func() error, error) {
		if file != nil {
			file.Close()
		}
		return nil, nil, err
	}

	h := crc32.NewIEEE()
	chunk := make([]byte, 32<<10)
	var out int64
	for {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		n, rerr := fr.Read(chunk)
		if n > 0 {
			out += int64(n)
			if o.Limits.MaxRatio > 0 && out > o.Limits.RatioMinOutput && out > o.Limits.MaxRatio*cr.n {
				return fail(fmt.Errorf("%w: %s", ErrRatio, e.Name))
			}
			if out > declared {
				return fail(fmt.Errorf("%w: %s inflates past %d bytes", ErrSizeMismatch, e.Name, declared))
			}
			h.Write(chunk[:n])
			if _, werr := dst.Write(chunk[:n]); werr != nil {
				return fail(fmt.Errorf("%w: %v", ErrSpill, werr))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail(fmt.Errorf("archive: inflate %s: %w", e.Name, rerr))
		}
	}
	if out != declared {
		return fail(fmt.Errorf("%w: %s inflated %d of %d bytes", ErrSizeMismatch, e.Name, out, declared))
	}
	if h.Sum32() != e.CRC32 {
		return fail(fmt.Errorf("archive: %s: %w", e.Name, zip.ErrChecksum))
	}
	if buf != nil {
		return bytes.NewReader(buf.Bytes()), func() error { return nil }, nil
	}
	var once sync.Once
	return file, func() error {
		var err error
		once.Do(func() { err = file.Close() })
		return err
	}, nil
}

// openZip is one open, indexed zip. It is reference counted so that a session
// eviction never closes a zip a reader is still using.
type openZip struct {
	file    *os.File
	entries map[string]Entry
	modTime time.Time

	mu   sync.Mutex
	refs int
}

func (z *openZip) retain() {
	z.mu.Lock()
	z.refs++
	z.mu.Unlock()
}

func (z *openZip) release() {
	z.mu.Lock()
	z.refs--
	closeNow := z.refs == 0
	z.mu.Unlock()
	if closeNow {
		z.file.Close()
	}
}

// lookup finds an entry and checks it is still what the row says it is.
func (z *openZip) lookup(name string, w Want) (Entry, error) {
	e, ok := z.entries[name]
	if !ok {
		return Entry{}, fmt.Errorf("%w: %s", ErrEntryNotFound, name)
	}
	if int64(e.UncompressedSize) != w.Size || e.UncompressedSize > math.MaxInt64 || e.CRC32 != w.CRC {
		return Entry{}, fmt.Errorf("%w: %s", ErrEntryChanged, name)
	}
	return e, nil
}

// openZip opens and indexes a zip read-only through the resolver. The caller
// owns one reference.
func (o *Opener) openZip(ctx context.Context, zipSub string) (*openZip, error) {
	f, err := o.Paths.Open(pathx.RootLibrary, zipSub)
	if err != nil {
		return nil, fmt.Errorf("archive: open %s: %w", zipSub, err)
	}
	o.opened.Add(1)
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("archive: stat %s: %w", zipSub, err)
	}
	ix, err := ReadIndex(ctx, f, st.Size(), o.Limits)
	if err != nil {
		f.Close()
		return nil, err
	}
	z := &openZip{file: f, entries: make(map[string]Entry, len(ix.Entries)), modTime: st.ModTime(), refs: 1}
	for _, e := range ix.Entries {
		z.entries[e.Name] = e
	}
	return z, nil
}

// Opened returns how many zips this Opener has opened (session hits excluded).
func (o *Opener) Opened() int64 { return o.opened.Load() }
