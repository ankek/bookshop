package cover

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"

	"golang.org/x/image/webp"
)

// jpegQuality is used for every JPEG this package encodes: re-encoded WebP
// uploads (A16) and generated covers (R-9).
const jpegQuality = 90

// WebP is accepted on input but never stored: OPDS and e-reader clients may
// not render it (A16), so it is decoded here and re-encoded as JPEG.
func webpDecodeConfig(r io.Reader) (image.Config, error) { return webp.DecodeConfig(r) }

func webpDecode(r io.Reader) (image.Image, error) { return webp.Decode(r) }

// encodeJPEG encodes img as JPEG. JPEG has no alpha channel, so an image
// that is not fully opaque is first composited onto white; encoding it
// directly would turn transparent areas black.
func encodeJPEG(img image.Image) ([]byte, error) {
	if !isOpaque(img) {
		b := img.Bounds()
		flat := image.NewRGBA(b)
		draw.Draw(flat, b, image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.Draw(flat, b, img, b.Min, draw.Over)
		img = flat
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func isOpaque(img image.Image) bool {
	o, ok := img.(interface{ Opaque() bool })
	return ok && o.Opaque()
}
