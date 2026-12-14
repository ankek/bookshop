package metadata

import "testing"

func TestMatchScoreExactISBN(t *testing.T) {
	cases := []struct {
		name string
		a, b Identity
	}{
		{"isbn13 equal", Identity{ISBN: "9780441013593", Title: "x"}, Identity{ISBN: "9780441013593", Title: "totally different"}},
		{"hyphenated", Identity{ISBN: "978-0-441-01359-3"}, Identity{ISBN: "9780441013593", Title: "y", Authors: []string{"z"}}},
		{"isbn10 vs isbn13", Identity{ISBN: "0441013597", Title: "a"}, Identity{ISBN: "9780441013593", Title: "b"}},
		{"isbn13 vs isbn10", Identity{ISBN: "9780441013593"}, Identity{ISBN: "0-441-01359-7"}},
		{"isbn10 vs isbn10", Identity{ISBN: "0441013597"}, Identity{ISBN: "0441013597"}},
		{"no authors still 100", Identity{ISBN: "9780441013593", Title: "A"}, Identity{ISBN: "9780441013593", Title: "B"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MatchScore(c.a, c.b); got != 100 {
				t.Errorf("MatchScore = %d, want 100", got)
			}
			if got := MatchScore(c.b, c.a); got != 100 {
				t.Errorf("reversed MatchScore = %d, want 100", got)
			}
		})
	}
}

func TestMatchScoreEmptyISBNIsNotAMatch(t *testing.T) {
	got := MatchScore(Identity{Title: "Alpha"}, Identity{Title: "Zebra Crossing"})
	if got >= 60 {
		t.Errorf("two blank ISBNs must not match; got %d", got)
	}
	// the stub returns 0, so also require a positive control
	if MatchScore(Identity{Title: "Alpha", Authors: []string{"A B"}}, Identity{Title: "Alpha", Authors: []string{"A B"}}) != 100 {
		t.Error("control: identical identity should score 100")
	}
}

func TestMatchScoreDifferentISBNsFallBackToFormula(t *testing.T) {
	a := Identity{ISBN: "9780441013593", Title: "Dune", Authors: []string{"Frank Herbert"}}
	b := Identity{ISBN: "9780306406157", Title: "Dune", Authors: []string{"Frank Herbert"}}
	if got := MatchScore(a, b); got != 100 {
		t.Errorf("same title+author, different ISBN: %d, want 100 via formula", got)
	}
}

func TestMatchScoreWeighting(t *testing.T) {
	cases := []struct {
		name string
		a, b Identity
		want int
	}{
		{"identical", Identity{Title: "Dune", Authors: []string{"Frank Herbert"}}, Identity{Title: "Dune", Authors: []string{"Frank Herbert"}}, 100},
		{"title identical, authors disjoint = 60", Identity{Title: "Dune", Authors: []string{"Frank Herbert"}}, Identity{Title: "Dune", Authors: []string{"Isaac Asimov"}}, 60},
		{"authors identical, title disjoint = 40", Identity{Title: "abc", Authors: []string{"Frank Herbert"}}, Identity{Title: "xyz", Authors: []string{"Frank Herbert"}}, 40},
		{"both disjoint = 0", Identity{Title: "abc", Authors: []string{"Frank Herbert"}}, Identity{Title: "xyz", Authors: []string{"Isaac Asimov"}}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MatchScore(c.a, c.b); got != c.want {
				t.Errorf("MatchScore = %d, want %d", got, c.want)
			}
		})
	}
}

func TestMatchScoreAuthorJaccard(t *testing.T) {
	// surname sets {herbert, anderson} vs {herbert}: Jaccard 1/2 -> authorSim 50; title 100 => 60 + 20 = 80
	a := Identity{Title: "Dune", Authors: []string{"Frank Herbert", "Kevin Anderson"}}
	b := Identity{Title: "Dune", Authors: []string{"Frank Herbert"}}
	if got := MatchScore(a, b); got != 80 {
		t.Errorf("MatchScore = %d, want 80", got)
	}
}

func TestMatchScoreNoAuthorsCapsAt60(t *testing.T) {
	cases := []struct {
		name string
		a, b Identity
	}{
		{"evidence authorless", Identity{Title: "Dune"}, Identity{Title: "Dune", Authors: []string{"Frank Herbert"}}},
		{"record authorless", Identity{Title: "Dune", Authors: []string{"Frank Herbert"}}, Identity{Title: "Dune"}},
		{"both authorless", Identity{Title: "Dune"}, Identity{Title: "Dune"}},
		{"blank author entries", Identity{Title: "Dune", Authors: []string{" ", ""}}, Identity{Title: "Dune", Authors: []string{"Frank Herbert"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MatchScore(c.a, c.b); got != 60 {
				t.Errorf("MatchScore = %d, want exactly 60 (identical title, no authors)", got)
			}
		})
	}
}

func TestMatchScoreNormalisation(t *testing.T) {
	herbert := []string{"Frank Herbert"}
	cases := []struct {
		name   string
		ta, tb string
		aa, ab []string
		want   int
	}{
		{"case", "DUNE", "dune", herbert, herbert, 100},
		{"punctuation", "Dune!", "Dune", herbert, herbert, 100},
		{"whitespace", "  Dune   Messiah ", "Dune Messiah", herbert, herbert, 100},
		{"diacritics", "Café Müller", "Cafe Muller", herbert, herbert, 100},
		{"leading article the", "The Hobbit", "Hobbit", herbert, herbert, 100},
		{"leading article a", "A Game of Thrones", "Game of Thrones", herbert, herbert, 100},
		{"leading article der", "Der Prozess", "Prozess", herbert, herbert, 100},
		{"leading article le", "Le Petit Prince", "Petit Prince", herbert, herbert, 100},
		{"subtitle dropped when other side has none", "Dune: Messiah", "Dune", herbert, herbert, 100},
		{"subtitle dropped (reverse)", "Dune", "Dune: Messiah", herbert, herbert, 100},
		{"last, first author", "Dune", "Dune", []string{"Herbert, Frank"}, herbert, 100},
		{"author diacritics and case", "Dune", "Dune", []string{"FRANK HERBERT"}, []string{"Frank Herbért"}, 100},
		{"author surname only matches by surname", "Dune", "Dune", []string{"F. Herbert"}, herbert, 100},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := MatchScore(Identity{Title: c.ta, Authors: c.aa}, Identity{Title: c.tb, Authors: c.ab})
			if got != c.want {
				t.Errorf("MatchScore = %d, want %d", got, c.want)
			}
		})
	}
}

func TestMatchScoreTitleSimilarityIsPartial(t *testing.T) {
	a := Identity{Title: "Dune Messiah", Authors: []string{"Frank Herbert"}}
	b := Identity{Title: "Children of Dune", Authors: []string{"Frank Herbert"}}
	got := MatchScore(a, b)
	if got < 40 || got >= 100 {
		t.Errorf("partial title match should land in [40,100), got %d", got)
	}
}
