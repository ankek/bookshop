package metadata

import (
	"math"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Identity is the identity evidence of a book or a provider record.
type Identity struct {
	ISBN    string // ISBN-10 or ISBN-13, any hyphenation; "" if unknown
	Title   string
	Authors []string
}

// MatchScore scores evidence against a record, 0..100 (research R-6): a shared
// normalised ISBN-13 is 100, otherwise round(0.6*titleSim + 0.4*authorSim); a
// side without authors caps the score at 60.
func MatchScore(evidence, record Identity) int {
	if a, err := NormalizeISBN(evidence.ISBN); err == nil {
		if b, err := NormalizeISBN(record.ISBN); err == nil && a == b {
			return 100
		}
	}
	return int(math.Round(60*titleSim(evidence.Title, record.Title) + 40*authorSim(evidence.Authors, record.Authors)))
}

// leadingArticles are dropped from the front of a title (R-6).
var leadingArticles = map[string]bool{"the": true, "a": true, "an": true, "der": true, "die": true, "das": true, "le": true, "la": true}

// titleSim is max(normalised Levenshtein, token-set Jaccard) in 0..1.
func titleSim(a, b string) float64 {
	// A subtitle is dropped only when the other side has none.
	ca, cb := strings.Contains(a, ":"), strings.Contains(b, ":")
	if ca && !cb {
		a, _, _ = strings.Cut(a, ":")
	} else if cb && !ca {
		b, _, _ = strings.Cut(b, ":")
	}
	ta, tb := titleTokens(a), titleTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	ra, rb := []rune(strings.Join(ta, " ")), []rune(strings.Join(tb, " "))
	lev := 1 - float64(levenshtein(ra, rb))/float64(max(len(ra), len(rb)))
	return max(lev, jaccard(ta, tb))
}

func titleTokens(s string) []string {
	t := tokens(s)
	if len(t) > 1 && leadingArticles[t[0]] {
		t = t[1:]
	}
	return t
}

// authorSim is the Jaccard index of the surname sets in 0..1; 0 when either
// side has no (non-blank) authors.
func authorSim(a, b []string) float64 {
	return jaccard(surnames(a), surnames(b))
}

// surnames maps each author to its normalised surname: the part before the
// comma of "Last, First", else the last token.
func surnames(names []string) []string {
	var out []string
	for _, n := range names {
		if last, _, ok := strings.Cut(n, ","); ok {
			n = last
		}
		if t := tokens(n); len(t) > 0 {
			out = append(out, t[len(t)-1])
		}
	}
	return out
}

// tokens normalises s (lowercase, NFKD, diacritics and punctuation removed)
// and splits it on whitespace.
func tokens(s string) []string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			// combining mark left over by NFKD: drop the diacritic
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Fields(b.String())
}

// jaccard is |A∩B| / |A∪B| over the token sets; 0 when either set is empty.
func jaccard(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	sa := make(map[string]bool, len(a))
	for _, t := range a {
		sa[t] = true
	}
	sb := make(map[string]bool, len(b))
	inter := 0
	for _, t := range b {
		if !sb[t] {
			sb[t] = true
			if sa[t] {
				inter++
			}
		}
	}
	return float64(inter) / float64(len(sa)+len(sb)-inter)
}

// levenshtein is the edit distance between a and b in runes.
func levenshtein(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
