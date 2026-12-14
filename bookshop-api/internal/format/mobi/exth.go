package mobi

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// EXTH record types handled by this package.
const (
	exthAuthor      = 100
	exthPublisher   = 101
	exthDescription = 103
	exthISBN        = 104
	exthSubject     = 105
	exthPubDate     = 106
	exthISBN2       = 108
	exthKF8Boundary = 121
	exthCoverOffset = 201
	exthUpdateTitle = 503
	exthLanguage    = 524
)

// EXTHRecord is one raw EXTH entry (data is copied, length-capped).
type EXTHRecord struct {
	Type uint32
	Data []byte
}

type exthData struct {
	records []EXTHRecord
}

// parseEXTH parses an EXTH block that starts at data[0]. data must already be
// bounded to the enclosing record.
func parseEXTH(data []byte) (*exthData, error) {
	if len(data) < 12 || string(data[0:4]) != "EXTH" {
		return nil, fmt.Errorf("%w: bad EXTH magic", ErrCorrupt)
	}
	total := uint64(be.Uint32(data[4:8]))
	count := uint64(be.Uint32(data[8:12]))
	if total < 12 || total > MaxEXTHLen || total > uint64(len(data)) {
		return nil, fmt.Errorf("%w: EXTH length %d (record has %d, cap %d)", ErrCorrupt, total, len(data), MaxEXTHLen)
	}
	if count > MaxEXTHRecords {
		return nil, fmt.Errorf("%w: EXTH record count %d (cap %d)", ErrCorrupt, count, MaxEXTHRecords)
	}
	body := data[:total]
	pos := uint64(12)
	ex := &exthData{}
	for i := range count {
		if total-pos < 8 {
			return nil, fmt.Errorf("%w: EXTH record %d header beyond block", ErrCorrupt, i)
		}
		typ := be.Uint32(body[pos:])
		l := uint64(be.Uint32(body[pos+4:]))
		if l < 8 || l > total-pos {
			return nil, fmt.Errorf("%w: EXTH record %d length %d", ErrCorrupt, i, l)
		}
		if l-8 > MaxEXTHValue {
			return nil, fmt.Errorf("%w: EXTH record %d value %d bytes (cap %d)", ErrCorrupt, i, l-8, MaxEXTHValue)
		}
		v := make([]byte, l-8)
		copy(v, body[pos+8:pos+l])
		ex.records = append(ex.records, EXTHRecord{Type: typ, Data: v})
		pos += l
	}
	return ex, nil
}

func (e *exthData) all(typ uint32) [][]byte {
	var out [][]byte
	for _, r := range e.records {
		if r.Type == typ {
			out = append(out, r.Data)
		}
	}
	return out
}

func (e *exthData) first(typ uint32) ([]byte, bool) {
	for _, r := range e.records {
		if r.Type == typ {
			return r.Data, true
		}
	}
	return nil, false
}

// decodeText converts raw header bytes to clean UTF-8. encoding is the MOBI
// text-encoding field (65001 = UTF-8, 1252 = Windows-1252); other values are
// treated as UTF-8 with invalid bytes replaced.
func decodeText(b []byte, encoding uint32) string {
	var s string
	if encoding == 1252 && !utf8.Valid(b) {
		rs := make([]rune, len(b))
		for i, c := range b {
			rs[i] = rune(c) // Latin-1 superset approximation of cp1252
		}
		s = string(rs)
	} else {
		s = strings.ToValidUTF8(string(b), "�")
	}
	return strings.TrimSpace(strings.Trim(s, "\x00"))
}

func uint32Of(b []byte) (uint32, bool) {
	if len(b) != 4 {
		return 0, false
	}
	return be.Uint32(b), true
}

// MaxSubjects caps the number of EXTH 105 subjects returned.
const MaxSubjects = 32

// MaxSubjectLen caps one subject in bytes.
const MaxSubjectLen = 255

// subjects returns the cleaned EXTH 105 values: trimmed, non-empty, at most
// MaxSubjectLen bytes, de-duplicated case-insensitively, at most MaxSubjects.
func (e *exthData) subjects(encoding uint32) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range e.all(exthSubject) {
		s := decodeText(raw, encoding)
		if s == "" || len(s) > MaxSubjectLen {
			continue
		}
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
		if len(out) >= MaxSubjects {
			break
		}
	}
	return out
}

// localeLanguage maps the primary language id (low 10 bits of the MOBI header
// locale, a Windows LANGID) to an ISO 639-1 code; "" if unknown.
func localeLanguage(locale uint32) string {
	return localeLangs[locale&0x3FF]
}

var localeLangs = map[uint32]string{
	1: "ar", 2: "bg", 3: "ca", 4: "zh", 5: "cs", 6: "da", 7: "de", 8: "el", 9: "en",
	10: "es", 11: "fi", 12: "fr", 13: "he", 14: "hu", 15: "is", 16: "it", 17: "ja",
	18: "ko", 19: "nl", 20: "no", 21: "pl", 22: "pt", 24: "ro", 25: "ru", 26: "hr",
	27: "sk", 29: "sv", 30: "th", 31: "tr", 34: "uk", 36: "sl", 37: "lv", 39: "et",
}
