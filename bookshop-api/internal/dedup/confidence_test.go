package dedup

import "testing"

func TestGroupConfidence(t *testing.T) {
	cases := []struct {
		name string
		rows []Row
		want Confidence
	}{
		{"title and authors, normal title", []Row{
			book(1, "Dune", "Frank Herbert"), book(2, "Dune", "Frank Herbert")}, ConfidenceHigh},
		{"isbn match with equal titles", []Row{
			withISBN(book(1, "Dune"), isbnA), withISBN(book(2, "Dune"), isbnA)}, ConfidenceHigh},
		{"isbn and title+authors together", []Row{
			withISBN(book(1, "Dune", "Frank Herbert"), isbnA), withISBN(book(2, "Dune", "Frank Herbert"), isbnA)}, ConfidenceHigh},
		{"isbn-only pair with differing titles", []Row{
			withISBN(book(1, "Alpha", "A One"), isbnA), withISBN(book(2, "Beta", "B Two"), isbnA)}, ConfidenceLow},
		{"isbn-only joiner with differing title", []Row{
			withISBN(book(1, "Dune", "Frank Herbert"), isbnA), book(2, "Dune", "Frank Herbert"),
			withISBN(book(3, "Unrelated Name"), isbnA)}, ConfidenceLow},
		{"title two runes", []Row{
			book(1, "Ab", "Some Author"), book(2, "Ab", "Some Author")}, ConfidenceLow},
		{"title one rune after folding", []Row{
			book(1, "A!", "Some Author"), book(2, "a", "Some Author")}, ConfidenceLow},
		{"title it", []Row{
			book(1, "It", "Stephen King"), book(2, "It", "Stephen King")}, ConfidenceLow},
		{"title all digits", []Row{
			book(1, "1984", "George Orwell"), book(2, "1984", "George Orwell")}, ConfidenceLow},
		{"title all digits fullwidth", []Row{
			book(1, "２０２４", "Some Author"), book(2, "2024", "Some Author")}, ConfidenceLow},
		{"title three runes", []Row{
			book(1, "Abc", "Some Author"), book(2, "Abc", "Some Author")}, ConfidenceHigh},
		{"title with digits and letters", []Row{
			book(1, "Catch 22", "Joseph Heller"), book(2, "Catch 22", "Joseph Heller")}, ConfidenceHigh},
		{"blocked pair joined transitively", []Row{
			withLang(book(1, "Dune", "Frank Herbert"), "en"),
			withLang(book(2, "Dune", "Frank Herbert"), "de"),
			book(3, "Dune", "Frank Herbert")}, ConfidenceLow},
		{"series blocked pair joined transitively", []Row{
			withSeries(book(1, "Saga", "S Author"), "1"),
			withSeries(book(2, "Saga", "S Author"), "2"),
			book(3, "Saga", "S Author")}, ConfidenceLow},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gs := Group(c.rows, nil)
			if len(gs) != 1 {
				t.Fatalf("want one group, got %v", groupIDs(gs))
			}
			if gs[0].Confidence != c.want {
				t.Fatalf("Confidence = %q, want %q", gs[0].Confidence, c.want)
			}
		})
	}
}
