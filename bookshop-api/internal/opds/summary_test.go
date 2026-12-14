package opds

import (
	"strings"
	"testing"
	"unicode/utf8"
)

//go:fix inline
func num(f float64) *float64 { return new(f) }

func TestBuildSummary(t *testing.T) {
	tests := []struct {
		name string
		in   SummaryInput
		want string
	}{
		{"empty", SummaryInput{}, ""},
		{"plain", SummaryInput{Description: "A short blurb."}, "A short blurb."},
		{"collapses whitespace runs", SummaryInput{Description: "  Hello \n\t world   again  "}, "Hello world again"},
		{"collapses nbsp", SummaryInput{Description: "a&nbsp;&nbsp;b"}, "a b"},
		{"strips markup then collapses", SummaryInput{Description: "<p>Hello</p>\n<p>World &amp; co</p>"}, "Hello World & co"},
		{"series prefix", SummaryInput{Description: "Desc.", SeriesName: "Dune", SeriesNumber: new(float64(1))}, "Dune #1. Desc."},
		{"fractional series number", SummaryInput{Description: "Desc.", SeriesName: "Dune", SeriesNumber: new(2.5)}, "Dune #2.5. Desc."},
		{"number without series gets no prefix", SummaryInput{Description: "Desc.", SeriesNumber: new(float64(3))}, "Desc."},
		{"prefix is added after collapsing", SummaryInput{Description: " <b>x</b>\n y ", SeriesName: "S", SeriesNumber: new(float64(4))}, "S #4. x y"},
		{"drm note appended", SummaryInput{Description: "Desc.", DRM: true}, "Desc. DRM protected."},
		{"drm note alone", SummaryInput{DRM: true}, "DRM protected."},
		{"series and drm", SummaryInput{Description: "Desc.", SeriesName: "S", SeriesNumber: new(float64(1)), DRM: true}, "S #1. Desc. DRM protected."},
		{"no drm note when false", SummaryInput{Description: "Desc."}, "Desc."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := BuildSummary(tt.in); got != tt.want {
				t.Errorf("BuildSummary = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildSummaryTruncation(t *testing.T) {
	long := strings.Repeat("a", 2000)

	t.Run("exactly 1000 runes is untouched", func(t *testing.T) {
		in := strings.Repeat("b", 1000)
		if got := BuildSummary(SummaryInput{Description: in}); got != in {
			t.Errorf("1000-rune description changed (len %d)", utf8.RuneCountInString(got))
		}
	})
	t.Run("1001 runes is truncated to 1000 with ASCII three dots", func(t *testing.T) {
		got := BuildSummary(SummaryInput{Description: strings.Repeat("b", 1001)})
		if n := utf8.RuneCountInString(got); n != 1000 {
			t.Errorf("rune count = %d, want 1000", n)
		}
		if want := strings.Repeat("b", 997) + "..."; got != want {
			t.Errorf("got tail %q", got[len(got)-10:])
		}
	})
	t.Run("ellipsis is three ASCII dots, not U+2026", func(t *testing.T) {
		got := BuildSummary(SummaryInput{Description: long})
		if strings.Contains(got, "…") || !strings.HasSuffix(got, "...") {
			t.Errorf("bad ellipsis in %q", got[len(got)-6:])
		}
	})
	t.Run("multibyte text truncates on rune boundaries", func(t *testing.T) {
		got := BuildSummary(SummaryInput{Description: strings.Repeat("é", 1200)})
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 1000 {
			t.Errorf("valid=%v runes=%d", utf8.ValidString(got), utf8.RuneCountInString(got))
		}
		if !strings.HasSuffix(got, strings.Repeat("é", 997)+"...") {
			t.Error("expected 997 runes then three dots")
		}
	})
	t.Run("length is measured after stripping markup", func(t *testing.T) {
		in := "<p>" + strings.Repeat("c", 990) + "</p>"
		if got := BuildSummary(SummaryInput{Description: in}); got != strings.Repeat("c", 990) {
			t.Errorf("990 visible runes were truncated (len %d)", utf8.RuneCountInString(got))
		}
	})
	t.Run("series prefix counts toward the 1000 runes", func(t *testing.T) {
		got := BuildSummary(SummaryInput{Description: long, SeriesName: "S", SeriesNumber: new(float64(1))})
		if !strings.HasPrefix(got, "S #1. a") || utf8.RuneCountInString(got) != 1000 || !strings.HasSuffix(got, "...") {
			t.Errorf("prefix/length wrong: runes=%d prefix=%q", utf8.RuneCountInString(got), got[:8])
		}
	})
	t.Run("drm note is appended after truncation and never cut (A22, A29)", func(t *testing.T) {
		got := BuildSummary(SummaryInput{Description: long, DRM: true})
		const note = " DRM protected."
		if !strings.HasSuffix(got, "..."+note) {
			t.Errorf("tail = %q, want ...%q", got[len(got)-20:], note)
		}
		if n := utf8.RuneCountInString(got); n != 1000+len([]rune(note)) {
			t.Errorf("rune count = %d, want %d", n, 1000+len([]rune(note)))
		}
	})
	t.Run("drm note survives an exactly full description", func(t *testing.T) {
		got := BuildSummary(SummaryInput{Description: strings.Repeat("d", 1000), DRM: true})
		if got != strings.Repeat("d", 1000)+" DRM protected." {
			t.Errorf("tail = %q", got[len(got)-20:])
		}
	})
}
