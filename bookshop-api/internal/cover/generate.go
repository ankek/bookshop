package cover

import (
	"bytes"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Generated cover geometry (R-9). Font sizes are in pixels (72 DPI).
const (
	GeneratedWidth  = 600
	GeneratedHeight = 900

	genMargin         = 60
	genTitleSize      = 56
	genAuthorSize     = 30
	genTitleMaxLines  = 6
	genAuthorMaxLines = 2
	genTitleTop       = 150 // y of the first title line's top
	genAuthorBottom   = 90  // gap between the last author baseline and the bottom edge
	genRuleHeight     = 4
	genRuleWidth      = 120

	// genMaxRunes bounds the text considered for layout; nothing beyond six
	// title lines is drawn, so a megabyte title must not cost a megabyte of
	// glyph measurement.
	genMaxRunes = 512

	ellipsis = "…"
)

// Background saturation and lightness are fixed; only the hue comes from the
// title, so every generated cover has similar weight and the text stays
// readable whatever the hue.
const (
	genSaturation = 0.45
	genLightness  = 0.36
)

// fonts parses the bundled Go fonts once. sfnt.Font is safe for concurrent
// use; faces are not, so each Generate call makes its own.
var fonts = sync.OnceValues(func() (*opentype.Font, *opentype.Font) {
	bold, errB := opentype.Parse(gobold.TTF)
	regular, errR := opentype.Parse(goregular.TTF)
	if errB != nil || errR != nil {
		return nil, nil
	}
	return bold, regular
})

// Generate renders a 600x900 JPEG placeholder cover: the title (wrapped,
// ellipsised after six lines) and the author (two lines) over a background
// whose hue is derived from the title. The output is deterministic: the same
// title and author always produce the same pixels.
//
// It never fails. Text the bundled fonts cannot draw (emoji, most non-Latin
// scripts) renders as the font's missing-glyph box; right-to-left text is
// drawn in logical order without shaping.
func Generate(title, author string) []byte {
	bg := backgroundColor(title)
	fg := textColor(bg)

	img := image.NewRGBA(image.Rect(0, 0, GeneratedWidth, GeneratedHeight))
	draw.Draw(img, img.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)

	if bold, regular := fonts(); bold != nil && regular != nil {
		drawText(img, fg, bold, regular, clean(title), clean(author))
	}

	var buf bytes.Buffer
	// Encoding an in-memory RGBA into a bytes.Buffer cannot fail.
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality})
	return buf.Bytes()
}

func drawText(img *image.RGBA, fg color.Color, bold, regular *opentype.Font, title, author string) {
	titleFace, err := opentype.NewFace(bold, &opentype.FaceOptions{Size: genTitleSize, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return
	}
	defer titleFace.Close()
	authorFace, err := opentype.NewFace(regular, &opentype.FaceOptions{Size: genAuthorSize, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return
	}
	defer authorFace.Close()

	width := fixed.I(GeneratedWidth - 2*genMargin)
	src := image.NewUniform(fg)

	// Title, top-down from genTitleTop.
	tm := titleFace.Metrics()
	y := fixed.I(genTitleTop) + tm.Ascent
	titleLines := wrap(titleFace, title, width, genTitleMaxLines)
	for _, line := range titleLines {
		drawCentered(img, src, titleFace, line, y)
		y += tm.Height
	}

	// A short rule under the title separates it from the author.
	ruleY := (y - tm.Height + tm.Descent).Ceil() + 30
	if len(titleLines) == 0 {
		ruleY = genTitleTop
	}
	rule := image.Rect((GeneratedWidth-genRuleWidth)/2, ruleY, (GeneratedWidth+genRuleWidth)/2, ruleY+genRuleHeight)
	draw.Draw(img, rule, src, image.Point{}, draw.Over)

	// Author, bottom-up so a one-line name sits at a fixed place.
	am := authorFace.Metrics()
	authorLines := wrap(authorFace, author, width, genAuthorMaxLines)
	ay := fixed.I(GeneratedHeight-genAuthorBottom) - am.Height.Mul(fixed.I(len(authorLines)-1))
	for _, line := range authorLines {
		drawCentered(img, src, authorFace, line, ay)
		ay += am.Height
	}
}

func drawCentered(dst draw.Image, src image.Image, face font.Face, s string, baseline fixed.Int26_6) {
	d := &font.Drawer{Dst: dst, Src: src, Face: face}
	w := d.MeasureString(s)
	d.Dot = fixed.Point26_6{X: (fixed.I(GeneratedWidth) - w) / 2, Y: baseline}
	d.DrawString(s)
}

// clean makes arbitrary metadata safe to lay out: invalid UTF-8 is replaced,
// control and format characters become spaces, runs of space collapse, and
// the text is cut to genMaxRunes.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == genMaxRunes {
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// wrap breaks text into at most maxLines lines no wider than width. Words
// wider than a line are split between runes. When text remains after the
// last line, that line ends with an ellipsis.
func wrap(face font.Face, text string, width fixed.Int26_6, maxLines int) []string {
	words := strings.Fields(text)
	var lines []string
	cur := ""
	for len(words) > 0 {
		w := words[0]
		cand := w
		if cur != "" {
			cand = cur + " " + w
		}
		if font.MeasureString(face, cand) <= width {
			cur = cand
			words = words[1:]
			continue
		}
		if cur == "" {
			// A single word wider than the line: take as much as fits.
			head, tail := splitToFit(face, w, width)
			cur = head
			if tail == "" {
				words = words[1:]
			} else {
				words[0] = tail
			}
		}
		lines = append(lines, cur)
		cur = ""
		if len(lines) == maxLines {
			break
		}
	}
	if cur != "" && len(lines) < maxLines {
		lines = append(lines, cur)
	}
	if len(words) > 0 && len(lines) > 0 {
		last := len(lines) - 1
		lines[last] = withEllipsis(face, lines[last], width)
	}
	return lines
}

// splitToFit returns the longest rune prefix of s that fits width — always at
// least one rune, so wrapping makes progress — and the remainder.
func splitToFit(face font.Face, s string, width fixed.Int26_6) (string, string) {
	end := 0
	for i, r := range s {
		next := i + utf8.RuneLen(r)
		if end > 0 && font.MeasureString(face, s[:next]) > width {
			break
		}
		end = next
	}
	return s[:end], s[end:]
}

// withEllipsis trims line from the end until it plus an ellipsis fits width.
func withEllipsis(face font.Face, line string, width fixed.Int26_6) string {
	line = strings.TrimRight(line, " ")
	for line != "" && font.MeasureString(face, line+ellipsis) > width {
		_, size := utf8.DecodeLastRuneInString(line)
		line = strings.TrimRight(line[:len(line)-size], " ")
	}
	return line + ellipsis
}

// backgroundColor derives the cover colour from the title alone: the hue is
// FNV-1a of the lowercased, trimmed title, saturation and lightness fixed.
func backgroundColor(title string) color.RGBA {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(title))))
	hue := float64(h.Sum32() % 360)
	return hslToRGB(hue, genSaturation, genLightness)
}

// textColor picks near-white or near-black, whichever contrasts more with bg
// (WCAG relative luminance).
func textColor(bg color.RGBA) color.RGBA {
	lin := func(c uint8) float64 {
		v := float64(c) / 255
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	l := 0.2126*lin(bg.R) + 0.7152*lin(bg.G) + 0.0722*lin(bg.B)
	// Contrast against white is 1.05/(l+0.05), against black (l+0.05)/0.05;
	// they are equal at l ≈ 0.179.
	if l > 0.179 {
		return color.RGBA{R: 0x1A, G: 0x1A, B: 0x1A, A: 0xFF}
	}
	return color.RGBA{R: 0xFA, G: 0xFA, B: 0xFA, A: 0xFF}
}

// hslToRGB converts hue in degrees [0, 360) and s, l in [0, 1].
func hslToRGB(h, s, l float64) color.RGBA {
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g, b = c, x, 0
	case h < 120:
		r, g, b = x, c, 0
	case h < 180:
		r, g, b = 0, c, x
	case h < 240:
		r, g, b = 0, x, c
	case h < 300:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	to8 := func(v float64) uint8 { return uint8(math.Round((v + m) * 255)) }
	return color.RGBA{R: to8(r), G: to8(g), B: to8(b), A: 0xFF}
}
