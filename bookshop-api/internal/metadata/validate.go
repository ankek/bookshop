package metadata

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/language"
)

// Length caps (characters, i.e. runes).
const (
	MaxTitle       = 512
	MaxShortText   = 512 // subtitle, publisher, series name
	MaxDescription = 20000
	MaxListEntry   = 255
)

var errTitleRequired = errors.New("metadata: title is required")

// ValidateTitle trims; required, 1..MaxTitle.
func ValidateTitle(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errTitleRequired
	}
	return checkLen(s, MaxTitle)
}

// ValidateOptionalText trims and checks <= max; an empty result means null.
func ValidateOptionalText(s string, max int) (string, error) {
	return checkLen(strings.TrimSpace(s), max)
}

// ValidateDescription checks <= MaxDescription characters.
func ValidateDescription(s string) (string, error) { return checkLen(s, MaxDescription) }

func checkLen(s string, max int) (string, error) {
	if n := utf8.RuneCountInString(s); n > max {
		return "", fmt.Errorf("metadata: %d characters exceed the limit of %d", n, max)
	}
	return s, nil
}

// ValidateList trims every entry (each 1..MaxListEntry, empty entries are errors),
// de-duplicates case-insensitively keeping the first occurrence and its order.
func ValidateList(items []string) ([]string, error) {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for i, s := range items {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, fmt.Errorf("metadata: list entry %d is empty", i)
		}
		if _, err := checkLen(s, MaxListEntry); err != nil {
			return nil, fmt.Errorf("list entry %d: %w", i, err)
		}
		if k := listKey(s); !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// stripISBN removes hyphens and spaces.
func stripISBN(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, s)
}

// ValidISBN10 strips hyphens/spaces, checks the checksum and returns digits (X upper-case).
func ValidISBN10(s string) (string, error) {
	d := strings.ToUpper(stripISBN(s))
	if len(d) != 10 {
		return "", fmt.Errorf("metadata: ISBN-10 %q: want 10 characters", s)
	}
	sum := 0
	for i := range 10 {
		c := d[i]
		var v int
		switch {
		case c >= '0' && c <= '9':
			v = int(c - '0')
		case c == 'X' && i == 9:
			v = 10
		default:
			return "", fmt.Errorf("metadata: ISBN-10 %q: invalid character", s)
		}
		sum += (10 - i) * v
	}
	if sum%11 != 0 {
		return "", fmt.Errorf("metadata: ISBN-10 %q: bad checksum", s)
	}
	return d, nil
}

// ValidISBN13 strips hyphens/spaces, checks the checksum and returns digits.
func ValidISBN13(s string) (string, error) {
	d := stripISBN(s)
	if len(d) != 13 {
		return "", fmt.Errorf("metadata: ISBN-13 %q: want 13 digits", s)
	}
	sum := 0
	for i := range 13 {
		c := d[i]
		if c < '0' || c > '9' {
			return "", fmt.Errorf("metadata: ISBN-13 %q: invalid character", s)
		}
		w := 1
		if i%2 == 1 {
			w = 3
		}
		sum += w * int(c-'0')
	}
	if sum%10 != 0 {
		return "", fmt.Errorf("metadata: ISBN-13 %q: bad checksum", s)
	}
	return d, nil
}

// ISBN10To13 converts a valid ISBN-10 to its ISBN-13.
func ISBN10To13(s string) (string, error) {
	d, err := ValidISBN10(s)
	if err != nil {
		return "", err
	}
	body := "978" + d[:9]
	sum := 0
	for i := range 12 {
		w := 1
		if i%2 == 1 {
			w = 3
		}
		sum += w * int(body[i]-'0')
	}
	return body + string(rune('0'+(10-sum%10)%10)), nil
}

// NormalizeISBN accepts a valid ISBN-10 or ISBN-13 and returns the ISBN-13 digits.
func NormalizeISBN(s string) (string, error) {
	if len(stripISBN(s)) == 10 {
		return ISBN10To13(s)
	}
	return ValidISBN13(s)
}

// ValidateLanguage parses BCP-47 and returns the canonical form.
func ValidateLanguage(s string) (string, error) {
	tag, err := language.Parse(s)
	if err != nil {
		return "", fmt.Errorf("metadata: language %q: %w", s, err)
	}
	return tag.String(), nil
}

// ValidatePublishedDate accepts YYYY, YYYY-MM, YYYY-MM-DD or RFC 3339 and
// returns YYYY-MM-DD (missing parts default to 01).
func ValidatePublishedDate(s string) (string, error) {
	layout := time.RFC3339
	switch len(s) {
	case 4:
		layout = "2006"
	case 7:
		layout = "2006-01"
	case 10:
		layout = time.DateOnly
	}
	t, err := time.Parse(layout, s)
	if err != nil {
		return "", fmt.Errorf("metadata: published date %q: %w", s, err)
	}
	return t.Format(time.DateOnly), nil
}

// ValidatePageCount requires n >= 0.
func ValidatePageCount(n int) error {
	if n < 0 {
		return fmt.Errorf("metadata: page count %d is negative", n)
	}
	return nil
}

// ValidateSeriesNumber requires n >= 0 (seriesNumber and seriesTotal).
func ValidateSeriesNumber(n float64) error {
	if !(n >= 0) { // also rejects NaN
		return fmt.Errorf("metadata: series number %v is negative", n)
	}
	return nil
}
