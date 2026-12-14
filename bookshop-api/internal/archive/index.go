package archive

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"path"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/format"
)

// Entry is one kept central-directory record (book, image or ComicInfo.xml).
type Entry struct {
	Name             string // normalized, decoded, '/'-separated
	Method           uint16 // Store (0) or Deflate (8) only
	CompressedSize   uint64
	UncompressedSize uint64
	CRC32            uint32
	Modified         time.Time // zero if absent
	file             *zip.File
}

// Index is the filtered view of a zip's central directory.
type Index struct {
	Entries   []Entry        // book + image + ComicInfo entries that passed the filter
	Skipped   map[Reason]int // reasons in errors.go
	Encrypted int            // encrypted entries, never decrypted
	// Other counts entries that passed every safety check but are neither
	// books, images nor ComicInfo.xml (a stray .txt). They are ignored and not
	// reported (A10) but they disqualify an image-only zip from being a comic
	// (A11, R-13), so Classify needs the count.
	Other int
}

// ReadIndex reads and filters the central directory (filter order in
// contracts/archive-package.md). The error, if any, is *UnreadableError. The
// read runs in a goroutine so that a blocking ReadAt cannot outlive the
// IndexTimeout or the caller's context.
func ReadIndex(ctx context.Context, r io.ReaderAt, size int64, l Limits) (Index, error) {
	if l.IndexTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.IndexTimeout)
		defer cancel()
	}
	type result struct {
		ix  Index
		err error
	}
	ch := make(chan result, 1)
	go func() {
		ix, err := buildIndex(r, size, l)
		ch <- result{ix, err}
	}()
	select {
	case res := <-ch:
		return res.ix, res.err
	case <-ctx.Done():
		code := CodeIOError
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = CodeTimeout
		}
		return Index{}, &UnreadableError{Code: code, Err: ctx.Err()}
	}
}

func buildIndex(r io.ReaderAt, size int64, l Limits) (Index, error) {
	if err := checkEndRecord(r, size); err != nil {
		return Index{}, &UnreadableError{Code: CodeCorrupt, Err: err}
	}
	zr, err := zip.NewReader(r, size)
	// Go 1.20+ returns the reader plus ErrInsecurePath for `..`/absolute
	// names; the filter below handles those, so it is not corruption.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return Index{}, &UnreadableError{Code: mapReadError(err), Err: err}
	}
	if l.MaxEntries > 0 && len(zr.File) > l.MaxEntries {
		return Index{}, &UnreadableError{Code: CodeTooManyEntries}
	}

	ix := Index{Skipped: map[Reason]int{}}
	seen := make(map[string]struct{}, len(zr.File))
	for _, f := range zr.File {
		name := decodeName([]byte(f.Name))
		if ignorable(name) {
			continue
		}
		norm, ok := normalizeName(name, l)
		if !ok {
			ix.Skipped[ReasonUnsafeName]++
			continue
		}
		if f.Mode()&fs.ModeSymlink != 0 {
			ix.Skipped[ReasonSymlink]++
			continue
		}
		if f.Flags&0x1 != 0 {
			ix.Encrypted++
			continue
		}
		if f.Method != zip.Store && f.Method != zip.Deflate {
			ix.Skipped[ReasonUnsupportedMeth]++
			continue
		}
		if strings.EqualFold(path.Ext(norm), ".zip") {
			ix.Skipped[ReasonNestedArchive]++
			continue
		}
		if overRatio(f.UncompressedSize64, f.CompressedSize64, l) {
			ix.Skipped[ReasonCompressionRatio]++
			continue
		}
		if _, dup := seen[norm]; dup {
			ix.Skipped[ReasonDuplicateName]++
			continue
		}
		seen[norm] = struct{}{}
		if !keepName(norm) {
			ix.Other++
			continue
		}
		ix.Entries = append(ix.Entries, Entry{
			Name:             norm,
			Method:           f.Method,
			CompressedSize:   f.CompressedSize64,
			UncompressedSize: f.UncompressedSize64,
			CRC32:            f.CRC32,
			Modified:         f.Modified,
			file:             f,
		})
	}
	return ix, nil
}

func mapReadError(err error) ErrorCode {
	if errors.Is(err, zip.ErrFormat) || errors.Is(err, zip.ErrAlgorithm) ||
		errors.Is(err, zip.ErrChecksum) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return CodeCorrupt
	}
	return CodeIOError
}

// overRatio is the declared-size bomb test: output above RatioMinOutput and
// more than MaxRatio times the compressed size.
func overRatio(uncompressed, compressed uint64, l Limits) bool {
	if l.MaxRatio <= 0 || uncompressed <= uint64(l.RatioMinOutput) {
		return false
	}
	ratio := uint64(l.MaxRatio)
	if compressed > math.MaxUint64/ratio {
		return false
	}
	return uncompressed > ratio*compressed
}

// keepName reports whether a safe entry is a book, an image or ComicInfo.xml.
func keepName(name string) bool {
	if _, ok := format.TypeForPath(name); ok {
		return true
	}
	return format.IsImage(name) || isComicInfo(name)
}

func isComicInfo(name string) bool {
	return strings.EqualFold(path.Base(name), "ComicInfo.xml")
}

// errTrailingBytes is returned for a zip whose last end-of-central-directory
// record is not the last thing in the file.
var errTrailingBytes = errors.New("zip: end of central directory is not at the end of the file")

// checkEndRecord rejects a truncated zip that archive/zip would still accept.
// The stdlib finds the end record by scanning backwards for its signature, so
// a zip cut inside its central directory can match the end record of a STORED
// inner zip (an EPUB) and parse that instead. A genuine end record, plus its
// comment, is exactly the end of the file.
func checkEndRecord(r io.ReaderAt, size int64) error {
	const eocdLen = 22
	n := min(size, eocdLen+1<<16-1)
	if n < eocdLen {
		return nil // zip.NewReader reports the format error itself
	}
	b := make([]byte, n)
	if _, err := r.ReadAt(b, size-n); err != nil && !errors.Is(err, io.EOF) {
		return nil // an I/O error surfaces from zip.NewReader with its own code
	}
	for i := len(b) - eocdLen; i >= 0; i-- {
		if b[i] != 'P' || b[i+1] != 'K' || b[i+2] != 0x05 || b[i+3] != 0x06 {
			continue
		}
		commentLen := int(b[i+20]) | int(b[i+21])<<8
		if i+eocdLen+commentLen > len(b) {
			continue // not a real record: the stdlib skips it too
		}
		if i+eocdLen+commentLen != len(b) {
			return errTrailingBytes
		}
		return nil
	}
	return nil
}
