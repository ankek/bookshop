// Package archivetest builds zip files in memory byte by byte, including the
// hostile shapes archive/zip's Writer cannot express: raw (invalid UTF-8)
// names, arbitrary flags, lying sizes and CRCs, unsupported methods, symlink
// modes and zip64 extras (research R-4). Bodies are synthetic only.
package archivetest

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
	"time"
)

// Zip flag bits.
const (
	FlagEncrypted      uint16 = 0x0001
	FlagDataDescriptor uint16 = 0x0008
	FlagUTF8           uint16 = 0x0800
)

// Compression methods.
const (
	Store   uint16 = 0
	Deflate uint16 = 8
	BZip2   uint16 = 12 // unsupported by the indexer; Body is written raw
	LZMA    uint16 = 14 // unsupported by the indexer; Body is written raw
)

// Unix mode helpers for Spec.Mode.
const (
	ModeSymlink uint32 = 0o120777
	ModeRegular uint32 = 0o100644
)

// Spec describes one entry. The zero value is a stored, regular, empty file
// named "" at 1980-01-01.
type Spec struct {
	Name    string // entry name; RawName wins when non-nil
	RawName []byte // raw name bytes (may be invalid UTF-8)
	Body    []byte // uncompressed content (written raw for BZip2/LZMA)
	Method  uint16 // Store (default), Deflate, BZip2, LZMA

	Flags          uint16 // extra raw flag bits (FlagUTF8 etc.)
	Encrypted      bool   // sets FlagEncrypted; Body is written as the "ciphertext"
	DataDescriptor bool   // sizes/CRC go in a trailing descriptor, zero in the local header

	Mode uint32 // unix mode (e.g. ModeSymlink); 0 = DOS-style entry without unix attrs

	// Lies: when non-nil, the header (local and central) declares these
	// values instead of the real ones.
	DeclCompressed   *uint64
	DeclUncompressed *uint64
	DeclCRC          *uint32

	Modified time.Time // zero = 1980-01-01 00:00
	Comment  string    // per-entry comment
	Zip64    bool      // 0xFFFFFFFF in the 32-bit size fields plus a zip64 extra
}

// U64 and U32 build pointers for the Decl* lie fields.
//
//go:fix inline
func U64(v uint64) *uint64 { return new(v) }

// U32 builds a pointer for Spec.DeclCRC.
//
//go:fix inline
func U32(v uint32) *uint32 { return new(v) }

// nameBytes returns the effective raw name of the spec.
func (s Spec) nameBytes() []byte {
	if s.RawName != nil {
		return s.RawName
	}
	return []byte(s.Name)
}

func dosTime(t time.Time) (date, tm uint16) {
	if t.IsZero() || t.Year() < 1980 {
		return 0x21, 0 // 1980-01-01 00:00:00
	}
	date = uint16(t.Year()-1980)<<9 | uint16(t.Month())<<5 | uint16(t.Day())
	tm = uint16(t.Hour())<<11 | uint16(t.Minute())<<5 | uint16(t.Second()/2)
	return
}

func deflateBytes(b []byte) []byte {
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.BestCompression)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

type built struct {
	spec       Spec
	name       []byte
	flags      uint16
	method     uint16
	crc        uint32
	csize      uint64 // declared
	usize      uint64 // declared
	data       []byte // bytes physically written
	offset     uint32
	localExtra []byte
	cenExtra   []byte
}

func prepare(s Spec) built {
	b := built{spec: s, name: s.nameBytes(), method: s.Method}
	data := s.Body
	if s.Method == Deflate {
		data = deflateBytes(s.Body)
	}
	b.data = data
	b.flags = s.Flags
	if s.Encrypted {
		b.flags |= FlagEncrypted
	}
	if s.DataDescriptor {
		b.flags |= FlagDataDescriptor
	}
	b.crc = crc32.ChecksumIEEE(s.Body)
	b.csize = uint64(len(data))
	b.usize = uint64(len(s.Body))
	if s.DeclCRC != nil {
		b.crc = *s.DeclCRC
	}
	if s.DeclCompressed != nil {
		b.csize = *s.DeclCompressed
	}
	if s.DeclUncompressed != nil {
		b.usize = *s.DeclUncompressed
	}
	if s.Zip64 {
		ex := make([]byte, 20)
		binary.LittleEndian.PutUint16(ex[0:], 0x0001)
		binary.LittleEndian.PutUint16(ex[2:], 16)
		binary.LittleEndian.PutUint64(ex[4:], b.usize)
		binary.LittleEndian.PutUint64(ex[12:], b.csize)
		b.localExtra, b.cenExtra = ex, ex
	}
	return b
}

func le16(w *bytes.Buffer, v uint16) { _ = binary.Write(w, binary.LittleEndian, v) }
func le32(w *bytes.Buffer, v uint32) { _ = binary.Write(w, binary.LittleEndian, v) }

func sz32(b built, v uint64) uint32 {
	if b.spec.Zip64 {
		return 0xFFFFFFFF
	}
	return uint32(v)
}

// Build returns the bytes of a zip holding the entries in order.
func Build(entries ...Spec) []byte {
	var out bytes.Buffer
	bs := make([]built, len(entries))
	for i, e := range entries {
		b := prepare(e)
		b.offset = uint32(out.Len())
		date, tm := dosTime(e.Modified)
		le32(&out, 0x04034b50)
		ver := uint16(20)
		if e.Zip64 {
			ver = 45
		}
		le16(&out, ver)
		le16(&out, b.flags)
		le16(&out, b.method)
		le16(&out, tm)
		le16(&out, date)
		if e.DataDescriptor {
			le32(&out, 0)
			le32(&out, 0)
			le32(&out, 0)
		} else {
			le32(&out, b.crc)
			le32(&out, sz32(b, b.csize))
			le32(&out, sz32(b, b.usize))
		}
		le16(&out, uint16(len(b.name)))
		le16(&out, uint16(len(b.localExtra)))
		out.Write(b.name)
		out.Write(b.localExtra)
		out.Write(b.data)
		if e.DataDescriptor {
			le32(&out, 0x08074b50)
			le32(&out, b.crc)
			if e.Zip64 {
				_ = binary.Write(&out, binary.LittleEndian, b.csize)
				_ = binary.Write(&out, binary.LittleEndian, b.usize)
			} else {
				le32(&out, uint32(b.csize))
				le32(&out, uint32(b.usize))
			}
		}
		bs[i] = b
	}
	cenStart := out.Len()
	for _, b := range bs {
		e := b.spec
		date, tm := dosTime(e.Modified)
		le32(&out, 0x02014b50)
		host := uint16(0) // MS-DOS
		var ext uint32
		if e.Mode != 0 {
			host = 3 // Unix
			ext = e.Mode << 16
		}
		ver := uint16(20)
		if e.Zip64 {
			ver = 45
		}
		le16(&out, host<<8|ver)
		le16(&out, ver)
		le16(&out, b.flags)
		le16(&out, b.method)
		le16(&out, tm)
		le16(&out, date)
		le32(&out, b.crc)
		le32(&out, sz32(b, b.csize))
		le32(&out, sz32(b, b.usize))
		le16(&out, uint16(len(b.name)))
		le16(&out, uint16(len(b.cenExtra)))
		le16(&out, uint16(len(e.Comment)))
		le16(&out, 0) // disk
		le16(&out, 0) // internal attrs
		le32(&out, ext)
		le32(&out, b.offset)
		out.Write(b.name)
		out.Write(b.cenExtra)
		out.WriteString(e.Comment)
	}
	cenSize := out.Len() - cenStart
	le32(&out, 0x06054b50)
	le16(&out, 0)
	le16(&out, 0)
	le16(&out, uint16(len(bs)))
	le16(&out, uint16(len(bs)))
	le32(&out, uint32(cenSize))
	le32(&out, uint32(cenStart))
	le16(&out, 0)
	return out.Bytes()
}

// BuildMany returns a zip of n tiny stored entries named book00000.epub,
// book00001.epub, ... (the 10 000 / 10 001 entry-limit cases).
func BuildMany(n int) []byte {
	specs := make([]Spec, n)
	for i := range specs {
		specs[i] = Spec{Name: manyName(i), Body: []byte{'x'}}
	}
	return Build(specs...)
}

// ManyName is the name BuildMany gives entry i.
func ManyName(i int) string { return manyName(i) }

func manyName(i int) string {
	const digits = "0123456789"
	b := []byte("book00000.epub")
	for p := 8; p >= 4 && i > 0; p-- {
		b[p] = digits[i%10]
		i /= 10
	}
	return string(b)
}

// Truncate returns a copy of zip cut to its first n bytes (a mid-copy file).
// A negative n or n beyond the length keeps the whole file.
func Truncate(zip []byte, n int) []byte {
	if n < 0 || n > len(zip) {
		n = len(zip)
	}
	return append([]byte(nil), zip[:n]...)
}
