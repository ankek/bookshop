package archive

import (
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// decodeName returns the entry name per A1: raw bytes that are valid UTF-8
// are used as-is (regardless of flag 0x800), anything else is decoded as
// CP437.
func decodeName(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	out, err := charmap.CodePage437.NewDecoder().Bytes(raw)
	if err != nil {
		// CP437 maps every byte; this is unreachable, but never panic.
		return string(raw)
	}
	return string(out)
}

// normalizeName cleans a decoded name and reports whether it is safe
// (no `..` segment, not absolute, no drive letter, NUL or backslash, within
// the byte and segment limits).
func normalizeName(name string, l Limits) (string, bool) {
	if name == "" || strings.ContainsAny(name, "\x00\\") || strings.HasPrefix(name, "/") {
		return "", false
	}
	if len(name) >= 2 && name[1] == ':' && isASCIILetter(name[0]) {
		return "", false
	}
	for seg := range strings.SplitSeq(name, "/") {
		if seg == ".." {
			return "", false
		}
	}
	clean := path.Clean(name)
	if clean == "." || clean == "" {
		return "", false
	}
	if l.MaxNameBytes > 0 && len(clean) > l.MaxNameBytes {
		return "", false
	}
	if l.MaxSegments > 0 && strings.Count(clean, "/")+1 > l.MaxSegments {
		return "", false
	}
	return clean, true
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// ignorable reports whether a decoded name is a directory, __MACOSX content
// or contains a dot-segment (".git", ".DS_Store"); "." and ".." are not
// dot-segments here, ".." is an unsafe name.
func ignorable(name string) bool {
	if strings.HasSuffix(name, "/") {
		return true
	}
	segs := strings.Split(name, "/")
	if segs[0] == "__MACOSX" {
		return true
	}
	for _, s := range segs {
		if strings.HasPrefix(s, ".") && s != "." && s != ".." {
			return true
		}
	}
	return false
}
