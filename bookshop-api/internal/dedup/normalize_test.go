package dedup

import "testing"

func TestNormalizeTitle(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"plain", "Dune", "dune"},
		{"upper", "DUNE", "dune"},
		{"trailing period", "Dune.", "dune"},
		{"curly quotes", "“Dune”", "dune"},
		{"straight quotes", "\"Dune\"", "dune"},
		{"punctuation", "Hello, World!", "hello world"},
		{"whitespace collapse", "  The   Hobbit \t", "the hobbit"},
		{"leading article kept", "The Hobbit", "the hobbit"},
		{"subtitle kept", "Dune: Messiah", "dune messiah"},
		{"nfkc fullwidth", "ＤＵＮＥ", "dune"},
		{"nfkc digits", "２０２４", "2024"},
		{"latin diacritic", "Café", "cafe"},
		{"latin diacritic decomposed", "Café", "cafe"},
		{"yo folds to ye", "Ёлка", "елка"},
		{"short i stays", "Война", "война"},
		{"invalid utf8 dropped", "a\xffb", "ab"},
		{"symbols dropped", "A ™ B", "a b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := NormalizeTitle(c.in); got != c.want {
				t.Fatalf("NormalizeTitle(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestNormalizeTitleEquivalences(t *testing.T) {
	equal := [][]string{
		{"Dune", "DUNE", "Dune.", "“Dune”"},
		{"Ёлка", "елка"},
		{"Café", "cafe"},
	}
	for _, set := range equal {
		want := NormalizeTitle(set[0])
		if want == "" {
			t.Fatalf("NormalizeTitle(%q) is empty", set[0])
		}
		for _, s := range set[1:] {
			if got := NormalizeTitle(s); got != want {
				t.Errorf("NormalizeTitle(%q) = %q, want %q (equal to %q)", s, got, want, set[0])
			}
		}
	}
	different := [][2]string{
		{"Dune: Messiah", "Dune"},
		{"Война", "Воина"},
	}
	for _, p := range different {
		a, b := NormalizeTitle(p[0]), NormalizeTitle(p[1])
		if a == "" || b == "" || a == b {
			t.Errorf("NormalizeTitle(%q)=%q and NormalizeTitle(%q)=%q must be non-empty and differ", p[0], a, p[1], b)
		}
	}
}

func TestNormalizeTitleIdempotent(t *testing.T) {
	for _, s := range []string{"Dune", "“Dune: Messiah.”", "Café  au lait", "Ёлка", "Война и мир"} {
		once := NormalizeTitle(s)
		if once == "" {
			t.Fatalf("NormalizeTitle(%q) is empty", s)
		}
		if twice := NormalizeTitle(once); twice != once {
			t.Errorf("not idempotent for %q: %q then %q", s, once, twice)
		}
	}
}

func TestAuthorKey(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"nil", nil, ""},
		{"empty names only", []string{"", "  "}, ""},
		{"single", []string{"Frank Herbert"}, "frank herbert"},
		{"reversed tokens", []string{"Herbert Frank"}, "frank herbert"},
		{"comma form", []string{"herbert, frank"}, "frank herbert"},
		{"two names sorted", []string{"B Smith", "A Jones"}, "a jones|b smith"},
		{"empty dropped", []string{"B Smith", "", "A Jones"}, "a jones|b smith"},
		{"diacritics folded", []string{"René Descartes"}, "descartes rene"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AuthorKey(c.in); got != c.want {
				t.Fatalf("AuthorKey(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}
