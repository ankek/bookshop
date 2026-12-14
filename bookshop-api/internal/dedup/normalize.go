package dedup

import (
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// maxNormalizePasses bounds the fixed-point loop in NormalizeTitle. Folding
// converges in one or two passes; the cap only guards against pathological input.
const maxNormalizePasses = 8

// NormalizeTitle folds a title to its comparison key: NFKC, lower case, the
// Cyrillic yo folded to ye, Latin diacritics stripped, punctuation, symbols and
// control characters dropped, whitespace collapsed and the result re-composed
// to NFC. Invalid UTF-8 bytes are dropped. The result is a fixed point, so the
// function is idempotent.
func NormalizeTitle(s string) string {
	cur := strings.ToValidUTF8(s, "")
	for range maxNormalizePasses {
		next := normalizePass(cur)
		if next == cur {
			return cur
		}
		cur = next
	}
	return cur
}

// normalizePass applies the fold once.
func normalizePass(s string) string {
	if s == "" {
		return ""
	}
	// Drop symbols and punctuation before compatibility folding, which would
	// otherwise turn a symbol such as the trade mark sign into letters.
	s = strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return -1
		}
		return r
	}, s)
	// Compatibility folding can expand a rune a lot; keep the output bounded by
	// falling back to canonical composition when it would more than quadruple.
	folded := norm.NFKC.String(s)
	if len(folded) > 4*len(s) {
		folded = norm.NFC.String(s)
	}
	folded = strings.ToLower(folded)
	folded = strings.NewReplacer("ё", "е").Replace(folded)

	var b strings.Builder
	b.Grow(len(folded))
	var base rune
	for _, r := range norm.NFD.String(folded) {
		switch {
		case unicode.Is(unicode.Mn, r):
			// Strip accents only on Latin bases, so Cyrillic й stays distinct from и.
			if unicode.Is(unicode.Latin, base) {
				continue
			}
			b.WriteRune(r)
			continue
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case unicode.IsPunct(r), unicode.IsSymbol(r), unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			// dropped
		default:
			b.WriteRune(r)
		}
		base = r
	}
	return norm.NFC.String(strings.Join(strings.Fields(b.String()), " "))
}

// AuthorKey folds a set of author names to a comparison key. Each name is
// normalized like a title, its tokens are sorted and joined with a space; empty
// names are dropped, the names are sorted and joined with "|". No authors gives
// "" (which never matches).
func AuthorKey(names []string) string {
	keys := make([]string, 0, len(names))
	for _, n := range names {
		tokens := strings.Fields(NormalizeTitle(n))
		if len(tokens) == 0 {
			continue
		}
		sort.Strings(tokens)
		keys = append(keys, strings.Join(tokens, " "))
	}
	sort.Strings(keys)
	return strings.Join(keys, "|")
}
