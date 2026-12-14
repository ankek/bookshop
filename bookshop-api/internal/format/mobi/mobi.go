package mobi

import (
	"bytes"
	"fmt"
	"io"
)

// Part describes the KF8 half of a hybrid MOBI6/KF8 file.
type Part struct {
	Version  uint32
	FullName string
}

// Book is the parsed metadata. Parse keeps the reader so ReadCover can fetch
// the cover record later; the reader must stay valid for that long.
type Book struct {
	// PalmDB
	DBName      string
	DBType      string // "BOOK" or "TEXt"
	DBCreator   string // "MOBI" or "REAd"
	RecordCount int

	// Record 0
	Compression  uint16
	Encryption   uint16 // 0 none, 1 old Mobipocket, 2 Mobipocket
	Version      uint32 // MOBI header version: 6 classic, 8 KF8
	TextEncoding uint32 // 65001 UTF-8, 1252 cp1252
	FullName     string

	// EXTH
	Authors     []string // EXTH 100, multi-valued
	Publisher   string   // 101
	Description string   // 103
	ISBN        string   // 104
	ISBNs       []string // 104 then 108, in file order, raw (capped by the EXTH record cap)
	Subjects    []string // 105, cleaned and capped (MaxSubjects)
	PubDate     string   // 106
	Language    string   // 524
	// LocaleLanguage is the ISO 639-1 code from the MOBI header locale field, the
	// fallback when EXTH 524 is absent; empty if unset or unknown.
	LocaleLanguage string
	UpdateTitle    string // 503
	EXTH           []EXTHRecord

	// CoverOffset is EXTH 201 (relative to FirstImage); valid if HasCoverOffset.
	CoverOffset    uint32
	HasCoverOffset bool
	// FirstImage is the record index of the first image (MOBI header); valid if HasFirstImage.
	FirstImage    uint32
	HasFirstImage bool

	// KF8Boundary is EXTH 121: record index of the KF8 record 0 in a hybrid file.
	KF8Boundary uint32
	HasKF8      bool
	// KF8 is the parsed KF8 part, nil if absent or unparsable.
	KF8 *Part

	ra   io.ReaderAt
	size int64
	db   *palmDB
}

// IsDRM reports whether the book is encrypted (assumption A38: any non-zero
// PalmDOC encryption type, i.e. 1 or 2, means DRM).
func (b *Book) IsDRM() bool { return b.Encryption != 0 }

type rec0 struct {
	compression, encryption uint16
	version, encoding       uint32
	fullName                string
	firstImage              uint32
	hasFirstImage           bool
	locale                  uint32
	exth                    *exthData
}

// parseRecord0 parses one record 0 (PalmDOC + MOBI header + EXTH + full name).
func parseRecord0(ra io.ReaderAt, size int64, r recInfo) (*rec0, error) {
	n := min(r.size(), MaxRecord0)
	d, err := readAt(ra, size, r.off, n)
	if err != nil {
		return nil, err
	}
	if len(d) < 20 {
		return nil, fmt.Errorf("%w: record 0 is %d bytes", ErrTruncated, len(d))
	}
	if string(d[16:20]) != "MOBI" {
		return nil, fmt.Errorf("%w: no MOBI header in record 0", ErrNotMOBI)
	}
	if len(d) < 24 {
		return nil, fmt.Errorf("%w: record 0 is %d bytes", ErrTruncated, len(d))
	}
	hl := uint64(be.Uint32(d[20:24]))
	if hl < 24 || 16+hl > uint64(len(d)) {
		return nil, fmt.Errorf("%w: MOBI header length %d in record of %d", ErrCorrupt, hl, len(d))
	}
	h := d[16 : 16+hl] // MOBI header; field offsets below are relative to it
	u32 := func(off int) (uint32, bool) {
		if uint64(off)+4 > hl {
			return 0, false
		}
		return be.Uint32(h[off:]), true
	}
	out := &rec0{compression: be.Uint16(d[0:2]), encryption: be.Uint16(d[12:14])}
	out.encoding, _ = u32(0x0C)
	out.version, _ = u32(0x14)
	if v, ok := u32(0x5C); ok && v != 0xFFFFFFFF {
		out.firstImage, out.hasFirstImage = v, true
	}

	out.locale, _ = u32(0x4C)

	// EXTH, if flagged.
	if fl, ok := u32(0x70); ok && fl&0x40 != 0 {
		ex, err := parseEXTH(d[16+hl:])
		if err != nil {
			return nil, err
		}
		out.exth = ex
	}

	// Full name (offsets relative to record 0 start).
	no, ok1 := u32(0x44)
	nl, ok2 := u32(0x48)
	if ok1 && ok2 && nl > 0 {
		if nl > MaxFullName {
			return nil, fmt.Errorf("%w: full name length %d (cap %d)", ErrCorrupt, nl, MaxFullName)
		}
		if uint64(no) > uint64(len(d)) || uint64(nl) > uint64(len(d))-uint64(no) {
			return nil, fmt.Errorf("%w: full name %d+%d outside record 0 (%d)", ErrCorrupt, no, nl, len(d))
		}
		out.fullName = decodeText(d[no:no+nl], out.encoding)
	}
	return out, nil
}

// Parse reads MOBI/AZW3 metadata from r (size bytes long).
func Parse(r io.ReaderAt, size int64) (*Book, error) {
	db, err := parsePalmDB(r, size)
	if err != nil {
		return nil, err
	}
	r0, err := parseRecord0(r, size, db.recs[0])
	if err != nil {
		return nil, err
	}
	b := &Book{
		DBName: db.name, DBType: db.typ, DBCreator: db.creator, RecordCount: len(db.recs),
		Compression: r0.compression, Encryption: r0.encryption, Version: r0.version,
		TextEncoding: r0.encoding, FullName: r0.fullName,
		LocaleLanguage: localeLanguage(r0.locale),
		FirstImage:     r0.firstImage, HasFirstImage: r0.hasFirstImage,
		ra: r, size: size, db: db,
	}
	if ex := r0.exth; ex != nil {
		b.EXTH = ex.records
		for _, a := range ex.all(exthAuthor) {
			if s := decodeText(a, r0.encoding); s != "" {
				b.Authors = append(b.Authors, s)
			}
		}
		str := func(t uint32) string {
			if v, ok := ex.first(t); ok {
				return decodeText(v, r0.encoding)
			}
			return ""
		}
		b.Publisher, b.Description, b.ISBN = str(exthPublisher), str(exthDescription), str(exthISBN)
		for _, t := range []uint32{exthISBN, exthISBN2} {
			for _, v := range ex.all(t) {
				if s := decodeText(v, r0.encoding); s != "" {
					b.ISBNs = append(b.ISBNs, s)
				}
			}
		}
		b.Subjects = ex.subjects(r0.encoding)
		b.PubDate, b.Language, b.UpdateTitle = str(exthPubDate), str(exthLanguage), str(exthUpdateTitle)
		if v, ok := ex.first(exthCoverOffset); ok {
			b.CoverOffset, b.HasCoverOffset = uint32Of(v)
		}
		if v, ok := ex.first(exthKF8Boundary); ok {
			if n, ok := uint32Of(v); ok && n != 0xFFFFFFFF {
				b.KF8Boundary, b.HasKF8 = n, true
			}
		}
	}
	if b.HasKF8 && uint64(b.KF8Boundary) < uint64(len(db.recs)) && b.KF8Boundary > 0 {
		if k, err := parseRecord0(r, size, db.recs[b.KF8Boundary]); err == nil {
			b.KF8 = &Part{Version: k.version, FullName: k.fullName}
		}
	}
	return b, nil
}

// CoverRecordIndex returns the record index of the cover image
// (FirstImage + EXTH 201), validated against the record count.
func (b *Book) CoverRecordIndex() (int, bool) {
	if !b.HasFirstImage || !b.HasCoverOffset {
		return 0, false
	}
	idx := uint64(b.FirstImage) + uint64(b.CoverOffset)
	if idx >= uint64(len(b.db.recs)) {
		return 0, false
	}
	return int(idx), true
}

// ReadCover returns the cover image bytes. It returns ErrNoCover if there is
// no valid cover record or it is not JPEG/PNG/GIF, and ErrCoverTooLarge if the
// record exceeds MaxCoverSize. The size is checked before any allocation.
func (b *Book) ReadCover() ([]byte, error) {
	idx, ok := b.CoverRecordIndex()
	if !ok {
		return nil, ErrNoCover
	}
	rec := b.db.recs[idx]
	if rec.size() > MaxCoverSize {
		return nil, fmt.Errorf("%w: %d bytes (cap %d)", ErrCoverTooLarge, rec.size(), MaxCoverSize)
	}
	data, err := readAt(b.ra, b.size, rec.off, rec.size())
	if err != nil {
		return nil, err
	}
	if !isImage(data) {
		return nil, fmt.Errorf("%w: record %d is not an image", ErrNoCover, idx)
	}
	return data, nil
}

func isImage(d []byte) bool {
	return bytes.HasPrefix(d, []byte{0xFF, 0xD8, 0xFF}) ||
		bytes.HasPrefix(d, []byte("\x89PNG\r\n\x1a\n")) ||
		bytes.HasPrefix(d, []byte("GIF8"))
}
