package cover

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func decodeGenerated(t *testing.T, data []byte) image.Image {
	t.Helper()
	if f, ok := sniff(data); !ok || f != FormatJPEG {
		t.Fatalf("generated cover sniffs as %q, want jpeg", f)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("generated cover does not decode: %v", err)
	}
	if b := img.Bounds(); b.Dx() != GeneratedWidth || b.Dy() != GeneratedHeight {
		t.Fatalf("generated cover is %v, want %dx%d", b.Size(), GeneratedWidth, GeneratedHeight)
	}
	return img
}

// samplePoints covers corners, the title block, the rule and the author line.
var samplePoints = []image.Point{
	{5, 5}, {594, 5}, {5, 894}, {594, 894},
	{300, 200}, {150, 230}, {450, 260}, {300, 400},
	{300, 800}, {200, 810}, {400, 790}, {300, 450},
}

// Determinism is checked on decoded pixels and dimensions, not encoded bytes,
// so an encoder change in a library bump cannot break it spuriously (R-9).
func TestGenerateIsDeterministic(t *testing.T) {
	a := decodeGenerated(t, Generate("The Left Hand of Darkness", "Ursula K. Le Guin"))
	b := decodeGenerated(t, Generate("The Left Hand of Darkness", "Ursula K. Le Guin"))
	for _, p := range samplePoints {
		if a.At(p.X, p.Y) != b.At(p.X, p.Y) {
			t.Errorf("pixel %v differs between identical calls", p)
		}
	}
}

func TestGenerateBackgroundComesFromTheTitle(t *testing.T) {
	img := decodeGenerated(t, Generate("Dune", "Frank Herbert"))
	want := backgroundColor("Dune")
	assertNear(t, img.At(3, 3), color.NRGBA{R: want.R, G: want.G, B: want.B, A: 255}, 6)

	// Case and surrounding space do not change the colour; the author does not either.
	if backgroundColor("Dune") != backgroundColor("  dUNE ") {
		t.Error("background depends on title case or padding")
	}
	other := decodeGenerated(t, Generate("Dune", "Someone Else"))
	if img.At(3, 3) != other.At(3, 3) {
		t.Error("background depends on the author")
	}

	if backgroundColor("Dune") == backgroundColor("Emma") {
		t.Error("two different titles produced the same background")
	}
}

// The title and author must actually be drawn: the title and author bands
// contain pixels far from the background.
func TestGenerateDrawsText(t *testing.T) {
	img := decodeGenerated(t, Generate("Middlemarch", "George Eliot"))
	bg := backgroundColor("Middlemarch")

	inked := func(y0, y1 int) int {
		n := 0
		for y := y0; y < y1; y += 2 {
			for x := 0; x < GeneratedWidth; x += 2 {
				r, g, b, _ := img.At(x, y).RGBA()
				d := absDiff(int(r>>8), int(bg.R)) + absDiff(int(g>>8), int(bg.G)) + absDiff(int(b>>8), int(bg.B))
				if d > 120 {
					n++
				}
			}
		}
		return n
	}
	if inked(genTitleTop, genTitleTop+80) == 0 {
		t.Error("no title ink found")
	}
	if inked(GeneratedHeight-genAuthorBottom-40, GeneratedHeight-genAuthorBottom+10) == 0 {
		t.Error("no author ink found")
	}
	if inked(0, 100) != 0 {
		t.Error("ink above the title block")
	}
}

func TestGenerateHostileTextDoesNotPanic(t *testing.T) {
	cases := map[string][2]string{
		"empty":         {"", ""},
		"blank":         {"   \t\n ", " "},
		"very long":     {strings.Repeat("Antidisestablishmentarianism ", 400), strings.Repeat("Author ", 300)},
		"one huge word": {strings.Repeat("W", 5000), strings.Repeat("x", 3000)},
		"emoji":         {"📚🐉 Dragons 🔥🔥🔥 and 👩‍👩‍👧‍👦 families", "🙂"},
		"rtl":           {"مئة عام من العزلة", "غابرييل غارسيا ماركيز"},
		"hebrew mixed":  {"שלום world עולם", "א. ב. יהושע"},
		"cjk":           {"三体", "刘慈欣"},
		"combining":     {"Zé́́́bra Z̵̡a̶lgo", "Ñ"},
		"invalid utf8":  {"bad \xff\xfe bytes \xc3", "\x80\x81"},
		"controls":      {"line\nbreak\x00nul​‮override", "tab\there"},
		"single rune":   {"X", "Y"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			decodeGenerated(t, Generate(tc[0], tc[1]))
		})
	}
}

func TestGenerateIsSafeForConcurrentUse(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if len(Generate(strings.Repeat("Parallel ", i+1), "Author")) == 0 {
				t.Error("empty cover")
			}
		}(i)
	}
	wg.Wait()
}

func testFace(t *testing.T) font.Face {
	t.Helper()
	bold, _ := fonts()
	if bold == nil {
		t.Fatal("bundled fonts failed to parse")
	}
	face, err := opentype.NewFace(bold, &opentype.FaceOptions{Size: genTitleSize, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { face.Close() })
	return face
}

func TestWrap(t *testing.T) {
	face := testFace(t)
	width := fixed.I(GeneratedWidth - 2*genMargin)

	t.Run("short text is one line", func(t *testing.T) {
		got := wrap(face, "Emma", width, 6)
		if len(got) != 1 || got[0] != "Emma" {
			t.Errorf("wrap = %q", got)
		}
	})
	t.Run("empty text is no lines", func(t *testing.T) {
		if got := wrap(face, "", width, 6); len(got) != 0 {
			t.Errorf("wrap = %q", got)
		}
	})
	t.Run("lines fit and overflow is ellipsised", func(t *testing.T) {
		got := wrap(face, strings.Repeat("word ", 200), width, 3)
		if len(got) != 3 {
			t.Fatalf("got %d lines, want 3", len(got))
		}
		for _, l := range got {
			if font.MeasureString(face, l) > width {
				t.Errorf("line %q is wider than the cover", l)
			}
		}
		if !strings.HasSuffix(got[2], ellipsis) {
			t.Errorf("last line %q has no ellipsis", got[2])
		}
		if strings.HasSuffix(got[0], ellipsis) {
			t.Error("ellipsis on a non-final line")
		}
	})
	t.Run("text that fits is not ellipsised", func(t *testing.T) {
		got := wrap(face, "A Tale of Two Cities", width, 6)
		if strings.Contains(strings.Join(got, " "), ellipsis) {
			t.Errorf("wrap = %q, want no ellipsis", got)
		}
		if strings.Join(got, " ") != "A Tale of Two Cities" {
			t.Errorf("wrap lost words: %q", got)
		}
	})
	t.Run("overlong word is split", func(t *testing.T) {
		word := strings.Repeat("M", 40)
		got := wrap(face, word, width, 6)
		if len(got) < 2 {
			t.Fatalf("wrap = %q, want the word split over lines", got)
		}
		if strings.Join(got, "") != word {
			t.Errorf("split lost runes: %q", got)
		}
		for _, l := range got {
			if font.MeasureString(face, l) > width {
				t.Errorf("line %q is wider than the cover", l)
			}
		}
	})
	t.Run("zero width still makes progress", func(t *testing.T) {
		got := wrap(face, "abc def", 0, 10)
		if strings.Join(got, "") != "abcdef" {
			t.Errorf("wrap = %q", got)
		}
	})
}

func TestClean(t *testing.T) {
	if got := clean("  a\n\tb\x00c​d  "); got != "a b c d" {
		t.Errorf("clean = %q", got)
	}
	if got := clean(strings.Repeat("é", 2*genMaxRunes)); len([]rune(got)) != genMaxRunes {
		t.Errorf("clean kept %d runes, want %d", len([]rune(got)), genMaxRunes)
	}
	if got := clean("x\xffy"); got != "x�y" {
		t.Errorf("clean = %q", got)
	}
}

func TestTextColorContrasts(t *testing.T) {
	if c := textColor(color.RGBA{R: 255, G: 255, B: 255, A: 255}); c.R > 0x40 {
		t.Errorf("text on white = %v, want dark", c)
	}
	if c := textColor(color.RGBA{A: 255}); c.R < 0xC0 {
		t.Errorf("text on black = %v, want light", c)
	}
	if c := textColor(color.RGBA{R: 2, G: 2, B: 2, A: 255}); c.R < 0xC0 {
		t.Errorf("text on near-black = %v, want light", c)
	}
}

func TestHSLToRGB(t *testing.T) {
	cases := []struct {
		h    float64
		want color.RGBA
	}{
		{0, color.RGBA{255, 0, 0, 255}},
		{60, color.RGBA{255, 255, 0, 255}},
		{120, color.RGBA{0, 255, 0, 255}},
		{180, color.RGBA{0, 255, 255, 255}},
		{240, color.RGBA{0, 0, 255, 255}},
		{300, color.RGBA{255, 0, 255, 255}},
	}
	for _, tc := range cases {
		if got := hslToRGB(tc.h, 1, 0.5); got != tc.want {
			t.Errorf("hsl(%v,1,0.5) = %v, want %v", tc.h, got, tc.want)
		}
	}
	if got := hslToRGB(200, 0, 0.5); got.R != got.G || got.G != got.B {
		t.Errorf("zero saturation = %v, want grey", got)
	}
}

func absDiff(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}
