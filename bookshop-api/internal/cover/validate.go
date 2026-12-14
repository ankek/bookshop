package cover

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
)

// Image limits for user-supplied covers (FR-013, contracts/covers.md).
const (
	// MaxBytes is the largest accepted cover, in bytes. Validate never accepts
	// more than this regardless of the limit its caller passes.
	MaxBytes int64 = 10 << 20
	// MaxSide is the largest accepted width or height, in pixels. It is checked
	// against the header (DecodeConfig) before any pixel buffer is allocated.
	MaxSide = 10_000
)

// Errors returned by Validate. Every one of them satisfies
// errors.Is(err, ErrInvalidImage), which the API maps to 422
// COVER_INVALID_IMAGE; the narrower sentinels exist for logging and tests.
var (
	ErrInvalidImage      = errors.New("cover: invalid image")
	ErrTooLarge          = fmt.Errorf("%w: exceeds byte limit", ErrInvalidImage)
	ErrUnsupportedFormat = fmt.Errorf("%w: not JPEG, PNG or WebP", ErrInvalidImage)
	ErrDimensions        = fmt.Errorf("%w: dimensions out of range", ErrInvalidImage)
)

// Format identifies an accepted source encoding, sniffed from the bytes.
type Format string

const (
	FormatJPEG Format = "jpeg"
	FormatPNG  Format = "png"
	FormatWebP Format = "webp"
)

// Validated is a cover that passed Validate and is ready for Store.Put.
type Validated struct {
	// Data is what to store: the original bytes for JPEG and PNG, a JPEG
	// re-encoding for WebP (A16).
	Data []byte
	// Source is the format the bytes arrived in.
	Source Format
	// ContentType is the media type of Data, not of the source.
	ContentType string
	Width       int
	Height      int
}

// Validate reads a user-supplied cover and checks it against the image rules:
// the type comes from magic bytes (JPEG, PNG or WebP; any declared
// Content-Type or filename is irrelevant), the size is at most max bytes
// (clamped to MaxBytes), each side is at most MaxSide pixels as declared by
// the header, and the whole image decodes. The header check runs before the
// full decode, so a decompression bomb — a tiny file declaring enormous
// dimensions — is rejected without allocating its pixel buffer.
//
// At most max+1 bytes are read from r. An error from r itself is returned
// wrapped and does not satisfy ErrInvalidImage: a failed upload stream is not
// a bad image.
func Validate(r io.Reader, max int64) (Validated, error) {
	return validate(r, max, MaxSide)
}

// validate is Validate with an adjustable side cap, so the fuzz target can
// bound the allocation of a single execution without weakening production.
func validate(r io.Reader, max int64, maxSide int) (Validated, error) {
	if max <= 0 || max > MaxBytes {
		max = MaxBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return Validated{}, fmt.Errorf("cover: read image: %w", err)
	}
	if int64(len(data)) > max {
		return Validated{}, fmt.Errorf("%w (limit %d bytes)", ErrTooLarge, max)
	}

	format, ok := sniff(data)
	if !ok {
		return Validated{}, ErrUnsupportedFormat
	}

	cfg, err := decodeConfig(format, data)
	if err != nil {
		return Validated{}, fmt.Errorf("%w: %s header: %v", ErrInvalidImage, format, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxSide || cfg.Height > maxSide {
		return Validated{}, fmt.Errorf("%w: %dx%d (limit %d per side)", ErrDimensions, cfg.Width, cfg.Height, maxSide)
	}

	img, err := decodeFull(format, data)
	if err != nil {
		return Validated{}, fmt.Errorf("%w: %s data: %v", ErrInvalidImage, format, err)
	}
	// A decoder must agree with its own header; a mismatch means the header
	// check above did not bound what was actually allocated.
	if b := img.Bounds(); b.Dx() != cfg.Width || b.Dy() != cfg.Height {
		return Validated{}, fmt.Errorf("%w: header says %dx%d, image is %dx%d",
			ErrInvalidImage, cfg.Width, cfg.Height, b.Dx(), b.Dy())
	}

	out := Validated{Source: format, Width: cfg.Width, Height: cfg.Height}
	switch format {
	case FormatWebP:
		jpg, err := encodeJPEG(img)
		if err != nil {
			return Validated{}, fmt.Errorf("cover: re-encode WebP: %w", err)
		}
		out.Data, out.ContentType = jpg, "image/jpeg"
	case FormatPNG:
		out.Data, out.ContentType = data, "image/png"
	default:
		out.Data, out.ContentType = data, "image/jpeg"
	}
	return out, nil
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// sniff identifies the format from leading magic bytes only.
func sniff(data []byte) (Format, bool) {
	switch {
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return FormatJPEG, true
	case bytes.HasPrefix(data, pngMagic):
		return FormatPNG, true
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return FormatWebP, true
	}
	return "", false
}

// decodeConfig and decodeFull call the format's own decoder rather than the
// image registry, so a sniffed type can never be decoded as another format.
func decodeConfig(f Format, data []byte) (image.Config, error) {
	r := bytes.NewReader(data)
	switch f {
	case FormatPNG:
		return png.DecodeConfig(r)
	case FormatWebP:
		return webpDecodeConfig(r)
	default:
		return jpeg.DecodeConfig(r)
	}
}

func decodeFull(f Format, data []byte) (image.Image, error) {
	r := bytes.NewReader(data)
	switch f {
	case FormatPNG:
		return png.Decode(r)
	case FormatWebP:
		return webpDecode(r)
	default:
		return jpeg.Decode(r)
	}
}
