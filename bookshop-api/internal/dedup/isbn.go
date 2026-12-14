package dedup

import "strings"

// NormalizeISBN returns a valid ISBN-13 as bare digits. When isbn13 is empty or
// has a bad checksum and isbn10 is valid, the ISBN-10 is converted (978 prefix,
// new check digit). An invalid ISBN is ignored, not an error.
func NormalizeISBN(isbn13, isbn10 string) string {
	if d, ok := cleanISBN13(isbn13); ok {
		return d
	}
	if d, ok := cleanISBN10(isbn10); ok {
		body := "978" + d[:9]
		return body + string(rune('0'+isbn13Check(body)))
	}
	return ""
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

func cleanISBN13(s string) (string, bool) {
	s = stripISBN(s)
	if len(s) != 13 {
		return "", false
	}
	for i := range 13 {
		if s[i] < '0' || s[i] > '9' {
			return "", false
		}
	}
	if int(s[12]-'0') != isbn13Check(s[:12]) {
		return "", false
	}
	return s, true
}

// isbn13Check computes the check digit of a 12-digit ISBN-13 body.
func isbn13Check(body string) int {
	sum := 0
	for i := range 12 {
		d := int(body[i] - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return (10 - sum%10) % 10
}

func cleanISBN10(s string) (string, bool) {
	s = strings.ToUpper(stripISBN(s))
	if len(s) != 10 {
		return "", false
	}
	sum := 0
	for i := range 10 {
		var v int
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			v = int(c - '0')
		case c == 'X' && i == 9:
			v = 10
		default:
			return "", false
		}
		sum += v * (10 - i)
	}
	if sum%11 != 0 {
		return "", false
	}
	return s, true
}
