package dedup

import (
	"strings"
	"testing"
	"unicode/utf8"
)

var fuzzSeeds = []string{
	"", "Dune", "DUNE.", "“Dune”", "Dune: Messiah", "Café", "Café",
	"Ёлка", "Война", "ＤＵＮＥ",
	"  spaced   out  ", "a\xffb", "\x00", "A ™ B", "1984", "ẞß", "ﬁ", "Frank Herbert",
	"herbert, frank", "İstanbul", "̇", "à́̂",
}

func FuzzNormalizeTitle(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		once := NormalizeTitle(s)
		if !utf8.ValidString(once) {
			t.Fatalf("invalid UTF-8 output %q for %q", once, s)
		}
		if len(once) > 4*len(s) {
			t.Fatalf("output %q longer than 4x input %q", once, s)
		}
		if twice := NormalizeTitle(once); twice != once {
			t.Fatalf("not idempotent: %q -> %q -> %q", s, once, twice)
		}
	})
}

func FuzzAuthorKey(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		names := strings.Split(s, "\n")
		once := AuthorKey(names)
		if !utf8.ValidString(once) {
			t.Fatalf("invalid UTF-8 output %q for %q", once, s)
		}
		if len(once) > 4*len(s)+len(names) { // separators between names are added
			t.Fatalf("output %q too long for input %q", once, s)
		}
		// Idempotence on a single name: its key contains no separator.
		single := AuthorKey([]string{s})
		if again := AuthorKey([]string{single}); again != single {
			t.Fatalf("not idempotent: %q -> %q -> %q", s, single, again)
		}
	})
}
