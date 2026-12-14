package dedup

import "testing"

func TestNormalizeISBN(t *testing.T) {
	cases := []struct {
		name, isbn13, isbn10, want string
	}{
		{"none", "", "", ""},
		{"valid 13", "9780306406157", "", "9780306406157"},
		{"valid 13 with hyphens", "978-0-306-40615-7", "", "9780306406157"},
		{"valid 13 with spaces", "978 0 306 40615 7", "", "9780306406157"},
		{"isbn10 converted", "", "0306406152", "9780306406157"},
		{"isbn10 with hyphens", "", "0-306-40615-2", "9780306406157"},
		{"isbn10 check digit X", "", "080442957X", "9780804429573"},
		{"isbn10 lowercase x", "", "080442957x", "9780804429573"},
		{"invalid 13 checksum ignored", "9780306406158", "", ""},
		{"invalid 10 checksum ignored", "", "0306406153", ""},
		{"invalid 13 falls back to valid 10", "9780306406158", "0306406152", "9780306406157"},
		{"valid 13 wins over 10", "9780131103627", "0306406152", "9780131103627"},
		{"wrong length", "97803064061", "", ""},
		{"non digits", "97803064O6157", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := NormalizeISBN(c.isbn13, c.isbn10); got != c.want {
				t.Fatalf("NormalizeISBN(%q, %q) = %q, want %q", c.isbn13, c.isbn10, got, c.want)
			}
		})
	}
}
