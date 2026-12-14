package cover

import (
	"bytes"
	"errors"
	"image/color"
	"image/jpeg"
	"testing"
)

// fuzzMaxSide bounds one execution's pixel allocation. Production uses
// MaxSide (10,000), where a well-formed header in front of garbage can make a
// decoder allocate ~400 MB before failing — legitimate behaviour, but it would
// turn the fuzzer into an OOM test. The code path is identical.
const fuzzMaxSide = 1024

// FuzzValidate checks Validate's invariants on arbitrary bytes: it never
// panics; every rejection maps to COVER_INVALID_IMAGE; every acceptance has
// in-range dimensions, a JPEG or PNG payload, and JPEG/PNG passed through
// byte-for-byte while WebP is re-encoded to a decodable JPEG.
func FuzzValidate(f *testing.F) {
	jpg := encodeTestJPEG(f, 16, 16)
	pngData := encodePNG(f, 16, 16)
	webp := vp8lSolid(16, 16, color.NRGBA{R: 10, G: 200, B: 30, A: 255}, false)

	seeds := [][]byte{
		nil,
		[]byte("not an image"),
		jpg,
		pngData,
		webp,
		vp8lSolid(3, 5, color.NRGBA{A: 0}, true),
		jpg[:len(jpg)/2],
		pngData[:len(pngData)-10],
		webp[:len(webp)-3],
		pngWithDimensions(f, 1_000_000, 1),
		jpegWithDimensions(f, 60_000, 60_000),
		vp8lSolid(16_384, 16_384, color.NRGBA{A: 255}, false),
		{0xFF, 0xD8, 0xFF},
		pngMagic,
		[]byte("RIFF\x00\x00\x00\x00WEBPVP8 \x00\x00\x00\x00"),
		[]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00"),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := validate(bytes.NewReader(data), 1<<20, fuzzMaxSide)
		if err != nil {
			if !errors.Is(err, ErrInvalidImage) {
				t.Fatalf("rejection %v does not map to COVER_INVALID_IMAGE", err)
			}
			return
		}
		if v.Width <= 0 || v.Height <= 0 || v.Width > fuzzMaxSide || v.Height > fuzzMaxSide {
			t.Fatalf("accepted %dx%d", v.Width, v.Height)
		}
		switch v.Source {
		case FormatJPEG, FormatPNG:
			if !bytes.Equal(v.Data, data) {
				t.Fatal("JPEG/PNG not stored as received")
			}
		case FormatWebP:
			if v.ContentType != "image/jpeg" {
				t.Fatalf("WebP stored as %s", v.ContentType)
			}
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(v.Data))
			if err != nil {
				t.Fatalf("re-encoded WebP does not decode: %v", err)
			}
			if cfg.Width != v.Width || cfg.Height != v.Height {
				t.Fatalf("re-encoded %dx%d, reported %dx%d", cfg.Width, cfg.Height, v.Width, v.Height)
			}
		default:
			t.Fatalf("accepted unknown source %q", v.Source)
		}
	})
}

// FuzzGenerate checks that no title/author text panics the layout.
func FuzzGenerate(f *testing.F) {
	for _, s := range [][2]string{
		{"", ""},
		{"Dune", "Frank Herbert"},
		{"📚🔥", "مئة عام"},
		{"\xff\xfe", "\x00\n"},
		{"Supercalifragilisticexpialidocious-and-then-some-more-letters", "X"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, title, author string) {
		if len(Generate(title, author)) == 0 {
			t.Fatal("empty cover")
		}
	})
}
