package dedup

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

const (
	isbnA  = "9780306406157" // ISBN-10 0306406152
	isbnA0 = "0306406152"
	isbnB  = "9781861972712"
	isbnC  = "9780131103627"
)

// book builds a synthetic row (DEC-116: never real library data).
func book(id int64, title string, authors ...string) Row {
	return Row{ID: id, Title: title, Authors: authors, FileType: "epub", PrimarySize: 100, AddedAt: t0}
}

func withISBN(r Row, isbn13 string) Row   { r.ISBN13 = isbn13; return r }
func withISBN10(r Row, isbn10 string) Row { r.ISBN10 = isbn10; return r }
func withLang(r Row, l string) Row        { r.Language = l; return r }
func withSeries(r Row, s string) Row      { r.SeriesNumber = s; return r }

func groupIDs(gs []Cluster) [][]int64 {
	out := make([][]int64, 0, len(gs))
	for _, g := range gs {
		ids := make([]int64, 0, len(g.Members))
		for _, m := range g.Members {
			ids = append(ids, m.ID)
		}
		slices.Sort(ids)
		out = append(out, ids)
	}
	return out
}

func sortedGroups(ids [][]int64) [][]int64 {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b []int64) int { return slices.Compare(a, b) })
	return out
}

func TestGroupSignals(t *testing.T) {
	dune := func(id int64) Row { return book(id, "Dune", "Frank Herbert") }
	cases := []struct {
		name      string
		rows      []Row
		dismissed map[[2]int64]struct{}
		want      [][]int64
	}{
		{"no rows", nil, nil, nil},
		{"single book", []Row{dune(1)}, nil, nil},
		{"equal isbn13 different titles and authors", []Row{
			withISBN(book(1, "Alpha", "A One"), isbnA), withISBN(book(2, "Beta", "B Two"), isbnA)}, nil, [][]int64{{1, 2}}},
		{"isbn10 equals isbn13", []Row{
			withISBN(book(1, "Alpha", "A One"), isbnA), withISBN10(book(2, "Beta", "B Two"), isbnA0)}, nil, [][]int64{{1, 2}}},
		{"invalid isbn checksum never matches", []Row{
			withISBN(book(1, "Alpha", "A One"), "9780306406158"), withISBN(book(2, "Beta", "B Two"), "9780306406158")}, nil, nil},
		{"different valid isbns alone do not match", []Row{
			withISBN(book(1, "Alpha", "A One"), isbnA), withISBN(book(2, "Beta", "B Two"), isbnB)}, nil, nil},
		{"title and authors equal after folding", []Row{
			book(1, "Dune", "Frank Herbert"), book(2, "“DUNE.”", "Herbert, Frank")}, nil, [][]int64{{1, 2}},
		},
		{"title alone never matches", []Row{
			book(1, "Dune", "Frank Herbert"), book(2, "Dune", "Someone Else")}, nil, nil},
		{"same title both without authors never matches", []Row{
			book(1, "Dune"), book(2, "Dune")}, nil, nil},
		{"same title one without authors never matches", []Row{
			book(1, "Dune", "Frank Herbert"), book(2, "Dune")}, nil, nil},
		{"same authors different title", []Row{
			book(1, "Dune", "Frank Herbert"), book(2, "Children of Dune", "Frank Herbert")}, nil, nil},
		{"subtitle makes titles differ", []Row{
			book(1, "Dune", "Frank Herbert"), book(2, "Dune: Messiah", "Frank Herbert")}, nil, nil},
		{"latin diacritics fold", []Row{
			book(1, "Café", "René Goscinny"), book(2, "cafe", "Rene Goscinny")}, nil, [][]int64{{1, 2}}},
		{"cyrillic yo folds", []Row{
			book(1, "Ёлка", "Иван Иванов"),
			book(2, "елка", "Иванов Иван")}, nil, [][]int64{{1, 2}}},
		{"cyrillic short i is not folded", []Row{
			book(1, "Война", "Иван Иванов"),
			book(2, "Воина", "Иван Иванов")}, nil, nil},
		{"language both set and different blocks", []Row{
			withLang(dune(1), "en"), withLang(dune(2), "de")}, nil, nil},
		{"language blocks an isbn match too", []Row{
			withLang(withISBN(book(1, "Alpha", "A One"), isbnA), "en"),
			withLang(withISBN(book(2, "Beta", "B Two"), isbnA), "de")}, nil, nil},
		{"language empty on one side does not block", []Row{
			withLang(dune(1), "en"), dune(2)}, nil, [][]int64{{1, 2}}},
		{"language equal does not block", []Row{
			withLang(dune(1), "en"), withLang(dune(2), "en")}, nil, [][]int64{{1, 2}}},
		{"series numbers differ blocks", []Row{
			withSeries(dune(1), "1"), withSeries(dune(2), "2")}, nil, nil},
		{"series number set versus unset does not block", []Row{
			withSeries(dune(1), "1"), dune(2)}, nil, [][]int64{{1, 2}}},
		{"series numbers equal does not block", []Row{
			withSeries(dune(1), "1"), withSeries(dune(2), "1")}, nil, [][]int64{{1, 2}}},
		{"format and location are ignored", []Row{
			func() Row { r := dune(1); r.FileType = "fb2"; r.InArchive = true; return r }(),
			func() Row { r := dune(2); r.FileType = "epub"; return r }()}, nil, [][]int64{{1, 2}}},
		{"dismissed pair does not group", []Row{dune(1), dune(2)},
			map[[2]int64]struct{}{{1, 2}: {}}, nil},
		{"dismissal of one pair leaves other pairs", []Row{dune(1), dune(2), dune(3)},
			map[[2]int64]struct{}{{1, 2}: {}, {1, 3}: {}}, [][]int64{{2, 3}}},
		{"isbn and title joins chain transitively", []Row{
			withISBN(book(1, "Alpha", "A One"), isbnA),
			withISBN(dune(2), isbnA),
			dune(3)}, nil, [][]int64{{1, 2, 3}}},
		{"two separate groups", []Row{
			dune(1), dune(2), book(3, "Emma", "Jane Austen"), book(4, "Emma", "Jane Austen")}, nil, [][]int64{{1, 2}, {3, 4}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sortedGroups(groupIDs(Group(c.rows, c.dismissed)))
			if !reflect.DeepEqual(got, sortedGroups(c.want)) && !(len(got) == 0 && len(c.want) == 0) {
				t.Fatalf("groups = %v, want %v", got, c.want)
			}
		})
	}
}

func TestGroupReasons(t *testing.T) {
	rows := []Row{
		withISBN(book(1, "Dune", "Frank Herbert"), isbnA),
		withISBN(book(2, "Dune", "Frank Herbert"), isbnA),
		withISBN(book(3, "Other Title"), isbnA), // joins by ISBN only
	}
	gs := Group(rows, nil)
	if len(gs) != 1 || len(gs[0].Members) != 3 {
		t.Fatalf("want one group of 3, got %v", groupIDs(gs))
	}
	want := map[int64][]Reason{
		1: {ReasonISBN13, ReasonTitleAuthors},
		2: {ReasonISBN13, ReasonTitleAuthors},
		3: {ReasonISBN13},
	}
	for _, m := range gs[0].Members {
		got := slices.Clone(m.Reasons)
		slices.Sort(got)
		if !reflect.DeepEqual(got, want[m.ID]) {
			t.Errorf("member %d reasons = %v, want %v", m.ID, got, want[m.ID])
		}
	}
	// A title+authors-only group carries only TITLE_AUTHORS.
	gs = Group([]Row{book(1, "Emma", "Jane Austen"), book(2, "Emma", "Jane Austen")}, nil)
	if len(gs) != 1 {
		t.Fatalf("want one group, got %v", groupIDs(gs))
	}
	for _, m := range gs[0].Members {
		if !reflect.DeepEqual(m.Reasons, []Reason{ReasonTitleAuthors}) {
			t.Errorf("member %d reasons = %v, want [TITLE_AUTHORS]", m.ID, m.Reasons)
		}
	}
}

func TestGroupDifferentISBN(t *testing.T) {
	keeper := withISBN(book(1, "Dune", "Frank Herbert"), isbnA)
	keeper.Completeness = 8 // wins FR-015 completeness, all else equal
	rows := []Row{
		keeper,
		withISBN(book(2, "Dune", "Frank Herbert"), isbnB),           // different valid ISBN-13: flagged
		book(3, "Dune", "Frank Herbert"),                            // no ISBN: not flagged
		withISBN(book(4, "Dune", "Frank Herbert"), isbnA),           // same ISBN: not flagged
		withISBN10(book(5, "Dune", "Frank Herbert"), isbnA0),        // ISBN-10 of the same: not flagged
		withISBN(book(6, "Dune", "Frank Herbert"), "9780306406158"), // invalid ISBN: not flagged
	}
	gs := Group(rows, nil)
	if len(gs) != 1 || len(gs[0].Members) != 6 {
		t.Fatalf("want one group of 6, got %v", groupIDs(gs))
	}
	if gs[0].SuggestedKeeperID != 1 {
		t.Fatalf("SuggestedKeeperID = %d, want 1", gs[0].SuggestedKeeperID)
	}
	for _, m := range gs[0].Members {
		if want := m.ID == 2; m.DifferentISBN != want {
			t.Errorf("member %d DifferentISBN = %v, want %v", m.ID, m.DifferentISBN, want)
		}
	}
}

func TestGroupExistingKeeperAndHidden(t *testing.T) {
	keeperID := int64(7)
	weak := book(7, "Dune", "Frank Herbert") // worst on every FR-015 criterion
	weak.FileType, weak.DRM, weak.InArchive, weak.PrimarySize = "pdf", true, true, 1
	weak.AddedAt = t0.Add(48 * time.Hour)
	hidden := book(2, "Dune", "Frank Herbert")
	hidden.KeeperID = &keeperID
	hidden.Completeness = 8
	fresh := book(3, "Dune", "Frank Herbert")
	fresh.Completeness = 8
	gs := Group([]Row{hidden, fresh, weak}, nil)
	if len(gs) != 1 || len(gs[0].Members) != 3 {
		t.Fatalf("want one group of 3, got %v", groupIDs(gs))
	}
	if gs[0].SuggestedKeeperID != keeperID {
		t.Fatalf("SuggestedKeeperID = %d, want existing keeper %d", gs[0].SuggestedKeeperID, keeperID)
	}
	for _, m := range gs[0].Members {
		if want := m.ID == 2; m.Hidden != want {
			t.Errorf("member %d Hidden = %v, want %v", m.ID, m.Hidden, want)
		}
	}
}

func TestGroupOutputOrder(t *testing.T) {
	rows := []Row{
		book(1, "Alpha", "A One"), book(2, "Alpha", "A One"),
		book(3, "Beta", "B Two"), book(4, "Beta", "B Two"),
		book(10, "Zeta", "Z Nine"), book(11, "Zeta", "Z Nine"), book(12, "Zeta", "Z Nine"),
		// Same keeper title as the pair below, so the keeper id decides.
		book(5, "Dune", "Frank Herbert"), book(6, "Dune", "Frank Herbert"),
		book(8, "Dune", "Other Author"), book(9, "Dune", "Other Author"),
	}
	want := [][]int64{{10, 11, 12}, {1, 2}, {3, 4}, {5, 6}, {8, 9}}
	// size desc, then suggested keeper title, then id: Alpha < Beta < Dune.
	// Zeta has the largest size so it leads.
	for _, order := range [][]Row{rows, reversed(rows)} {
		if got := groupIDs(Group(order, nil)); !reflect.DeepEqual(got, want) {
			t.Fatalf("group order = %v, want %v", got, want)
		}
	}
}

func reversed(rows []Row) []Row {
	out := slices.Clone(rows)
	slices.Reverse(out)
	return out
}

func TestGroupDeterministicUnderShuffle(t *testing.T) {
	keeperID := int64(40)
	hidden := book(41, "Hidden Copy", "Casey Writer")
	hidden.KeeperID = &keeperID
	rows := []Row{
		withISBN(book(1, "Dune", "Frank Herbert"), isbnA), withISBN(book(2, "DUNE.", "Herbert, Frank"), isbnA),
		withISBN(book(3, "Other Title"), isbnA),
		book(10, "Emma", "Jane Austen"), book(11, "Emma", "Jane Austen"), withLang(book(12, "Emma", "Jane Austen"), "en"),
		withLang(book(13, "Emma", "Jane Austen"), "de"), // blocked against 12, joined via others: LOW
		book(20, "Ab", "Short Title"), book(21, "ab", "Short Title"),
		withISBN(book(30, "One", "A B"), isbnB), withISBN(book(31, "Two", "C D"), isbnB),
		book(40, "Hidden Copy", "Casey Writer"), hidden,
		withSeries(book(50, "Saga", "S Author"), "1"), withSeries(book(51, "Saga", "S Author"), "2"),
	}
	dismissed := map[[2]int64]struct{}{{20, 21}: {}}
	base := Group(rows, dismissed)
	if len(base) != 4 {
		t.Fatalf("want 4 groups, got %v", groupIDs(base))
	}
	if again := Group(rows, dismissed); !reflect.DeepEqual(base, again) {
		t.Fatal("Group is not idempotent for identical input")
	}
	rng := rand.New(rand.NewPCG(7, 11))
	for i := range 50 {
		shuffled := slices.Clone(rows)
		rng.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		if got := Group(shuffled, dismissed); !reflect.DeepEqual(base, got) {
			t.Fatalf("shuffle %d changed the output:\nbase = %+v\ngot  = %+v", i, base, got)
		}
	}
}
