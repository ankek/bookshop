// Package mobi is a defensive, allocation-bounded parser for MOBI / AZW3 (KF8)
// containers. It reads only metadata (PalmDB header, record 0 MOBI header,
// EXTH records, full name) and, on request, the cover image record.
//
// The parser never panics on hostile input: every offset and length is
// validated against the file size and the enclosing record before use, all
// arithmetic is done in uint64 with overflow-safe comparisons, and no
// allocation is sized from an unvalidated length. Failures are reported as
// ErrNotMOBI, ErrTruncated or ErrCorrupt (possibly wrapped; use errors.Is).
//
// This package deliberately does not import internal/format; the extractor
// adapter lives there and imports this package.
package mobi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Typed errors. Returned errors wrap exactly one of these.
var (
	// ErrNotMOBI means the data is not a PalmDB MOBI/AZW container.
	ErrNotMOBI = errors.New("mobi: not a MOBI/AZW file")
	// ErrTruncated means the data ends before a structure it declares.
	ErrTruncated = errors.New("mobi: truncated file")
	// ErrCorrupt means a structure is inconsistent or exceeds a safety cap.
	ErrCorrupt = errors.New("mobi: corrupt file")
	// ErrNoCover means the book has no usable cover image record.
	ErrNoCover = errors.New("mobi: no cover image")
	// ErrCoverTooLarge means the cover record exceeds MaxCoverSize.
	ErrCoverTooLarge = errors.New("mobi: cover image too large")
)

// Safety caps.
const (
	// MaxRecords is the highest record count accepted (the format allows 65535).
	MaxRecords = 10000
	// MaxRecord0 is the most bytes of record 0 that are read and parsed.
	MaxRecord0 = 1 << 20
	// MaxEXTHRecords caps the number of EXTH records parsed.
	MaxEXTHRecords = 1024
	// MaxEXTHValue caps the data length of a single EXTH record.
	MaxEXTHValue = 64 << 10
	// MaxEXTHLen caps the whole EXTH block.
	MaxEXTHLen = 512 << 10
	// MaxFullName caps the full-name length in bytes.
	MaxFullName = 1024
	// MaxCoverSize caps the cover record size (aligned with the format package's 10 MiB image limit).
	MaxCoverSize = 10 << 20
)

const (
	palmHeaderLen = 78
	recEntryLen   = 8
)

var be = binary.BigEndian

type recInfo struct{ off, end uint64 }

func (r recInfo) size() uint64 { return r.end - r.off }

type palmDB struct {
	name, typ, creator string
	recs               []recInfo
}

// readAt reads exactly n bytes at off, after validating against size. Callers
// must have capped n already; n is re-checked against size so allocation is
// bounded by the real file length.
func readAt(ra io.ReaderAt, size int64, off, n uint64) ([]byte, error) {
	if size < 0 || off > uint64(size) || n > uint64(size)-off {
		return nil, fmt.Errorf("%w: range %d+%d beyond size %d", ErrTruncated, off, n, size)
	}
	if n == 0 {
		return []byte{}, nil
	}
	buf := make([]byte, n)
	got, err := ra.ReadAt(buf, int64(off))
	if uint64(got) == n {
		return buf, nil
	}
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("%w: short read at %d", ErrTruncated, off)
	}
	return nil, fmt.Errorf("mobi: read: %w", err)
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			b = b[:i]
			break
		}
	}
	return string(b)
}

func parsePalmDB(ra io.ReaderAt, size int64) (*palmDB, error) {
	if size < palmHeaderLen {
		return nil, fmt.Errorf("%w: %d bytes, PalmDB header needs %d", ErrTruncated, size, palmHeaderLen)
	}
	h, err := readAt(ra, size, 0, palmHeaderLen)
	if err != nil {
		return nil, err
	}
	typ, creator := string(h[60:64]), string(h[64:68])
	if (typ != "BOOK" && typ != "TEXt") || (creator != "MOBI" && creator != "REAd") {
		return nil, fmt.Errorf("%w: type %q creator %q", ErrNotMOBI, typ, creator)
	}
	n := uint64(be.Uint16(h[76:78]))
	if n == 0 || n > MaxRecords {
		return nil, fmt.Errorf("%w: record count %d (cap %d)", ErrCorrupt, n, MaxRecords)
	}
	tableEnd := palmHeaderLen + n*recEntryLen
	tbl, err := readAt(ra, size, palmHeaderLen, n*recEntryLen)
	if err != nil {
		return nil, err
	}
	p := &palmDB{name: cstr(h[0:32]), typ: typ, creator: creator, recs: make([]recInfo, n)}
	for i := range n {
		off := uint64(be.Uint32(tbl[i*recEntryLen:]))
		if off > uint64(size) {
			return nil, fmt.Errorf("%w: record %d offset %d beyond size %d", ErrTruncated, i, off, size)
		}
		if i == 0 && off < tableEnd {
			return nil, fmt.Errorf("%w: record 0 offset %d inside record table", ErrCorrupt, off)
		}
		if i > 0 && off < p.recs[i-1].off {
			return nil, fmt.Errorf("%w: record %d offset %d precedes record %d", ErrCorrupt, i, off, i-1)
		}
		p.recs[i].off = off
	}
	for i := range p.recs {
		if i+1 < len(p.recs) {
			p.recs[i].end = p.recs[i+1].off
		} else {
			p.recs[i].end = uint64(size)
		}
	}
	return p, nil
}
