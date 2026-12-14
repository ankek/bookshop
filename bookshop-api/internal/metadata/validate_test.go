package metadata

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidISBN13(t *testing.T) {
	ok := map[string]string{
		"9780441013593":     "9780441013593",
		"978-0-441-01359-3": "9780441013593",
		"978 0 441 01359 3": "9780441013593",
		"9791090636071":     "9791090636071",
	}
	for in, want := range ok {
		got, err := ValidISBN13(in)
		if err != nil || got != want {
			t.Errorf("ValidISBN13(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "9780441013594", "978044101359", "97804410135933", "978044101359X", "abc", "0441013597"} {
		if got, err := ValidISBN13(in); err == nil {
			t.Errorf("ValidISBN13(%q) = %q, want error", in, got)
		}
	}
}

func TestValidISBN10(t *testing.T) {
	ok := map[string]string{
		"0441013597":    "0441013597",
		"0-441-01359-7": "0441013597",
		"080442957X":    "080442957X",
		"0-8044-2957-x": "080442957X",
	}
	for in, want := range ok {
		got, err := ValidISBN10(in)
		if err != nil || got != want {
			t.Errorf("ValidISBN10(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0441013598", "044101359", "04410135977", "X441013597", "044101359Y", "9780441013593"} {
		if got, err := ValidISBN10(in); err == nil {
			t.Errorf("ValidISBN10(%q) = %q, want error", in, got)
		}
	}
}

func TestISBN10To13(t *testing.T) {
	got, err := ISBN10To13("0441013597")
	if err != nil || got != "9780441013593" {
		t.Errorf("ISBN10To13 = %q, %v", got, err)
	}
	got, err = ISBN10To13("080442957X")
	if err != nil || got != "9780804429573" {
		t.Errorf("ISBN10To13(X) = %q, %v", got, err)
	}
	if got, err := ISBN10To13("0441013598"); err == nil {
		t.Errorf("ISBN10To13(bad checksum) = %q, want error", got)
	}
}

func TestNormalizeISBN(t *testing.T) {
	for _, in := range []string{"0441013597", "0-441-01359-7", "9780441013593", "978-0-441-01359-3"} {
		got, err := NormalizeISBN(in)
		if err != nil || got != "9780441013593" {
			t.Errorf("NormalizeISBN(%q) = %q, %v", in, got, err)
		}
	}
	if got, err := NormalizeISBN("12345"); err == nil {
		t.Errorf("NormalizeISBN(12345) = %q, want error", got)
	}
}

func TestValidateLanguage(t *testing.T) {
	ok := map[string]string{"en": "en", "en-us": "en-US", "EN-gb": "en-GB", "de-DE": "de-DE", "zh-Hant-TW": "zh-Hant-TW", "pt-br": "pt-BR"}
	for in, want := range ok {
		got, err := ValidateLanguage(in)
		if err != nil || got != want {
			t.Errorf("ValidateLanguage(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "not a tag", "!!", "12", "en-"} {
		if got, err := ValidateLanguage(in); err == nil {
			t.Errorf("ValidateLanguage(%q) = %q, want error", in, got)
		}
	}
}

func TestValidatePublishedDate(t *testing.T) {
	ok := map[string]string{
		"1965":                      "1965-01-01",
		"1965-08":                   "1965-08-01",
		"1965-08-01":                "1965-08-01",
		"2024-02-29":                "2024-02-29",
		"2020-05-17T10:00:00Z":      "2020-05-17",
		"2020-05-17T10:00:00+02:00": "2020-05-17",
	}
	for in, want := range ok {
		got, err := ValidatePublishedDate(in)
		if err != nil || got != want {
			t.Errorf("ValidatePublishedDate(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "20", "2020-13", "2020-00", "2020-02-30", "2023-02-29", "2020/05/17", "2020-5", "2020-05-17T25:00:00Z", "2020-05-17 10:00", "10000"} {
		if got, err := ValidatePublishedDate(in); err == nil {
			t.Errorf("ValidatePublishedDate(%q) = %q, want error", in, got)
		}
	}
}

func TestValidateTitle(t *testing.T) {
	if got, err := ValidateTitle("  Dune  "); err != nil || got != "Dune" {
		t.Errorf("trim: %q, %v", got, err)
	}
	for _, in := range []string{"", "   ", strings.Repeat("a", MaxTitle+1)} {
		if _, err := ValidateTitle(in); err == nil {
			t.Errorf("ValidateTitle(len %d) accepted", len(in))
		}
	}
	if got, err := ValidateTitle(strings.Repeat("é", MaxTitle)); err != nil || got == "" {
		t.Errorf("512 runes rejected: %v", err)
	}
}

func TestValidateOptionalText(t *testing.T) {
	if got, err := ValidateOptionalText("  Ace ", 512); err != nil || got != "Ace" {
		t.Errorf("trim: %q, %v", got, err)
	}
	if got, err := ValidateOptionalText("   ", 512); err != nil || got != "" {
		t.Errorf("empty => null (empty string): %q, %v", got, err)
	}
	if _, err := ValidateOptionalText(strings.Repeat("a", 513), 512); err == nil {
		t.Error("513 chars accepted")
	}
	if got, err := ValidateOptionalText(strings.Repeat("a", 512), 512); err != nil || len(got) != 512 {
		t.Errorf("512 chars: %d, %v", len(got), err)
	}
}

func TestValidateDescription(t *testing.T) {
	if got, err := ValidateDescription(strings.Repeat("d", MaxDescription)); err != nil || len(got) != MaxDescription {
		t.Errorf("20000 chars: %d, %v", len(got), err)
	}
	if _, err := ValidateDescription(strings.Repeat("d", MaxDescription+1)); err == nil {
		t.Error("20001 chars accepted")
	}
}

func TestValidateList(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"trim", []string{"  a ", "b"}, []string{"a", "b"}},
		{"case-insensitive dedupe keeps first", []string{"Sci-Fi", "sci-fi", "SCI-FI", "Fantasy"}, []string{"Sci-Fi", "Fantasy"}},
		{"dedupe after trim", []string{"x", " X "}, []string{"x"}},
		{"order of first occurrence", []string{"c", "a", "b", "A"}, []string{"c", "a", "b"}},
		{"unicode case fold", []string{"Émile", "émile"}, []string{"Émile"}},
		{"empty list", []string{}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ValidateList(c.in)
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			if len(got) != len(c.want) || (len(c.want) > 0 && !reflect.DeepEqual(got, c.want)) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	t.Run("empty entry rejected", func(t *testing.T) {
		for _, in := range [][]string{{"a", ""}, {"  "}} {
			if got, err := ValidateList(in); err == nil {
				t.Errorf("ValidateList(%q) = %q, want error", in, got)
			}
		}
	})
	t.Run("entry length cap", func(t *testing.T) {
		if _, err := ValidateList([]string{strings.Repeat("a", MaxListEntry+1)}); err == nil {
			t.Error("256 chars accepted")
		}
		if got, err := ValidateList([]string{strings.Repeat("é", MaxListEntry)}); err != nil || len(got) != 1 {
			t.Errorf("255 runes: %v, %v", got, err)
		}
	})
}

func TestValidateNumbers(t *testing.T) {
	if err := ValidatePageCount(0); err != nil {
		t.Errorf("0 pages: %v", err)
	}
	if err := ValidatePageCount(-1); err == nil {
		t.Error("-1 pages accepted")
	}
	if err := ValidateSeriesNumber(1.5); err != nil {
		t.Errorf("1.5: %v", err)
	}
	if err := ValidateSeriesNumber(-0.5); err == nil {
		t.Error("-0.5 accepted")
	}
}
