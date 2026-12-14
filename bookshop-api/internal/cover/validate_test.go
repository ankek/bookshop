package cover

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"testing"
	"testing/iotest"
)

// ---- fixtures -------------------------------------------------------------

func solidImage(w, h int, c color.Color) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	return img
}

func encodePNG(tb testing.TB, w, h int) []byte {
	tb.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidImage(w, h, color.NRGBA{R: 200, G: 30, B: 30, A: 255})); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

func encodeTestJPEG(tb testing.TB, w, h int) []byte {
	tb.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, solidImage(w, h, color.NRGBA{R: 30, G: 30, B: 200, A: 255}), nil); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// pngWithDimensions rewrites the IHDR of a real 1x1 PNG to declare w x h and
// fixes its CRC: a well-formed header in front of almost no pixel data, the
// shape of a decompression bomb.
func pngWithDimensions(tb testing.TB, w, h uint32) []byte {
	tb.Helper()
	data := encodePNG(tb, 1, 1)
	// signature(8) | length(4) "IHDR"(4) width(4) height(4) ... crc(4)
	binary.BigEndian.PutUint32(data[16:20], w)
	binary.BigEndian.PutUint32(data[20:24], h)
	crc := crc32.ChecksumIEEE(data[12:29])
	binary.BigEndian.PutUint32(data[29:33], crc)
	return data
}

// jpegWithDimensions rewrites the SOF0 frame header of a real 8x8 JPEG.
func jpegWithDimensions(tb testing.TB, w, h uint16) []byte {
	tb.Helper()
	data := encodeTestJPEG(tb, 8, 8)
	i := bytes.Index(data, []byte{0xFF, 0xC0})
	if i < 0 {
		tb.Fatal("no SOF0 marker in encoded JPEG")
	}
	// FFC0 | length(2) | precision(1) | height(2) | width(2)
	binary.BigEndian.PutUint16(data[i+5:], h)
	binary.BigEndian.PutUint16(data[i+7:], w)
	return data
}

// vp8lSolid builds a lossless WebP of one solid colour.
//
// Go has no WebP encoder, so fixtures are produced here by a minimal VP8L
// encoder following the WebP Lossless Bitstream Specification (RFC 9649):
// no transforms, no colour cache, no meta prefix codes, and five "simple"
// prefix codes holding a single symbol each (green, red, blue, alpha,
// distance). A single-symbol code costs zero bits per pixel, so the pixel
// data is empty and the file is ~30 bytes for any size up to 16384x16384 —
// which also makes it a natural decompression-bomb fixture.
func vp8lSolid(w, h int, c color.NRGBA, alphaUsed bool) []byte {
	var bw bitWriter
	bw.write(0x2F, 8) // VP8L signature
	bw.write(uint64(w-1), 14)
	bw.write(uint64(h-1), 14)
	if alphaUsed {
		bw.write(1, 1)
	} else {
		bw.write(0, 1)
	}
	bw.write(0, 3) // version
	bw.write(0, 1) // no transform
	bw.write(0, 1) // no colour cache
	bw.write(0, 1) // no meta prefix codes
	for _, sym := range []uint8{c.G, c.R, c.B, c.A} {
		bw.write(1, 1) // simple code
		bw.write(0, 1) // one symbol
		bw.write(1, 1) // 8-bit symbol
		bw.write(uint64(sym), 8)
	}
	bw.write(1, 1) // distance: simple code
	bw.write(0, 1) // one symbol
	bw.write(0, 1) // 1-bit symbol
	bw.write(0, 1) // symbol 0
	return riffWebP("VP8L", bw.bytes())
}

func riffWebP(fourcc string, payload []byte) []byte {
	var b bytes.Buffer
	pad := len(payload) % 2
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(4+8+len(payload)+pad))
	b.WriteString("WEBP")
	b.WriteString(fourcc)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	if pad == 1 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

type bitWriter struct {
	buf []byte
	acc uint64
	n   uint
}

// write appends the low bits of v, least significant bit first (VP8L order).
func (w *bitWriter) write(v uint64, bits uint) {
	w.acc |= (v & (1<<bits - 1)) << w.n
	w.n += bits
	for w.n >= 8 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		w.n -= 8
	}
}

func (w *bitWriter) bytes() []byte {
	if w.n > 0 {
		return append(w.buf, byte(w.acc))
	}
	return w.buf
}

// ---- acceptance -----------------------------------------------------------

// JPEG and PNG are stored exactly as received (A16): no re-encoding, no
// metadata stripping, so the stored hash is the hash of the upload.
func TestValidateStoresJPEGAndPNGAsReceived(t *testing.T) {
	cases := []struct {
		name   string
		data   []byte
		source Format
		ct     string
	}{
		{"jpeg", encodeTestJPEG(t, 40, 60), FormatJPEG, "image/jpeg"},
		{"png", encodePNG(t, 40, 60), FormatPNG, "image/png"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := Validate(bytes.NewReader(tc.data), MaxBytes)
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if !bytes.Equal(v.Data, tc.data) {
				t.Error("stored bytes differ from the upload")
			}
			if v.Source != tc.source || v.ContentType != tc.ct {
				t.Errorf("source/type = %s/%s, want %s/%s", v.Source, v.ContentType, tc.source, tc.ct)
			}
			if v.Width != 40 || v.Height != 60 {
				t.Errorf("dimensions = %dx%d, want 40x60", v.Width, v.Height)
			}
		})
	}
}

// WebP is decoded and re-encoded as JPEG (A16); the pixels survive.
func TestValidateWebPRoundTripsToJPEG(t *testing.T) {
	want := color.NRGBA{R: 40, G: 160, B: 90, A: 255}
	src := vp8lSolid(33, 47, want, false)

	v, err := Validate(bytes.NewReader(src), MaxBytes)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if v.Source != FormatWebP || v.ContentType != "image/jpeg" {
		t.Errorf("source/type = %s/%s, want webp/image/jpeg", v.Source, v.ContentType)
	}
	if v.Width != 33 || v.Height != 47 {
		t.Errorf("dimensions = %dx%d, want 33x47", v.Width, v.Height)
	}
	if sniffed, _ := sniff(v.Data); sniffed != FormatJPEG {
		t.Fatalf("stored bytes sniff as %q, want jpeg", sniffed)
	}
	img, err := jpeg.Decode(bytes.NewReader(v.Data))
	if err != nil {
		t.Fatalf("stored bytes are not a decodable JPEG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 33 || b.Dy() != 47 {
		t.Errorf("re-encoded size = %v, want 33x47", b.Size())
	}
	assertNear(t, img.At(16, 23), want, 6)
}

// JPEG has no alpha; a transparent WebP must come out white, not black.
func TestValidateTransparentWebPFlattensOntoWhite(t *testing.T) {
	src := vp8lSolid(16, 16, color.NRGBA{R: 0, G: 0, B: 0, A: 0}, true)

	v, err := Validate(bytes.NewReader(src), MaxBytes)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(v.Data))
	if err != nil {
		t.Fatal(err)
	}
	assertNear(t, img.At(8, 8), color.NRGBA{R: 255, G: 255, B: 255, A: 255}, 6)
}

func TestValidateAcceptsExactlyTheLimit(t *testing.T) {
	data := encodePNG(t, 4, 4)
	if _, err := Validate(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Errorf("a cover of exactly the limit was rejected: %v", err)
	}
}

// ---- rejection ------------------------------------------------------------

func TestValidateRejects(t *testing.T) {
	jpg := encodeTestJPEG(t, 32, 32)
	pngData := encodePNG(t, 32, 32)
	webp := vp8lSolid(32, 32, color.NRGBA{R: 1, G: 2, B: 3, A: 255}, false)

	cases := []struct {
		name string
		data []byte
		max  int64
		want error
	}{
		{"empty", nil, MaxBytes, ErrUnsupportedFormat},
		{"text", []byte("definitely not an image"), MaxBytes, ErrUnsupportedFormat},
		{"gif magic", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), MaxBytes, ErrUnsupportedFormat},
		{"riff but not webp", []byte("RIFF\x04\x00\x00\x00WAVEfmt "), MaxBytes, ErrUnsupportedFormat},
		{"bmp magic", []byte("BM\x00\x00\x00\x00"), MaxBytes, ErrUnsupportedFormat},
		{"jpeg magic only", []byte{0xFF, 0xD8, 0xFF}, MaxBytes, ErrInvalidImage},
		{"png magic only", pngMagic, MaxBytes, ErrInvalidImage},
		{"webp riff only", []byte("RIFF\x00\x00\x00\x00WEBP"), MaxBytes, ErrInvalidImage},
		{"truncated jpeg", jpg[:len(jpg)/2], MaxBytes, ErrInvalidImage},
		{"truncated png", pngData[:len(pngData)-20], MaxBytes, ErrInvalidImage},
		{"truncated webp", webp[:len(webp)-4], MaxBytes, ErrInvalidImage},
		{"png body with jpeg magic", append([]byte{0xFF, 0xD8, 0xFF}, pngData...), MaxBytes, ErrInvalidImage},
		{"oversize", jpg, int64(len(jpg) - 1), ErrTooLarge},
		{"zero-width png", pngWithDimensions(t, 0, 10), MaxBytes, ErrInvalidImage},
		// Decompression bombs: tiny files declaring huge dimensions. The
		// header check rejects them before any pixel buffer exists.
		{"png bomb", pngWithDimensions(t, 1_000_000, 1_000_000), MaxBytes, ErrDimensions},
		{"png tall", pngWithDimensions(t, 1, MaxSide+1), MaxBytes, ErrDimensions},
		{"jpeg bomb", jpegWithDimensions(t, 65_000, 65_000), MaxBytes, ErrDimensions},
		{"jpeg wide", jpegWithDimensions(t, MaxSide+1, 1), MaxBytes, ErrDimensions},
		{"webp bomb", vp8lSolid(16_384, 16_384, color.NRGBA{A: 255}, false), MaxBytes, ErrDimensions},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := Validate(bytes.NewReader(tc.data), tc.max)
			if err == nil {
				t.Fatalf("accepted (%s %dx%d), want %v", v.Source, v.Width, v.Height, tc.want)
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if !errors.Is(err, ErrInvalidImage) {
				t.Errorf("err = %v does not map to COVER_INVALID_IMAGE", err)
			}
			if v.Data != nil {
				t.Error("rejected image returned data")
			}
		})
	}
}

// countingReader yields an endless JPEG-looking stream and counts what was
// consumed, proving Validate bounds its read rather than buffering the body.
type countingReader struct{ n int64 }

func (c *countingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0xFF
	}
	c.n += int64(len(p))
	return len(p), nil
}

func TestValidateBoundsTheRead(t *testing.T) {
	for _, max := range []int64{0, -1, MaxBytes + 1, 1 << 40} {
		r := &countingReader{}
		_, err := Validate(r, max)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("max=%d: err = %v, want ErrTooLarge", max, err)
		}
		// Whatever max the caller passes, at most MaxBytes+1 bytes are read.
		if r.n > MaxBytes+1 {
			t.Errorf("max=%d: read %d bytes, limit is %d", max, r.n, MaxBytes+1)
		}
	}
}

func TestValidateReadErrorIsNotAnInvalidImage(t *testing.T) {
	boom := errors.New("connection reset")
	_, err := Validate(iotest.ErrReader(boom), MaxBytes)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the reader's error", err)
	}
	if errors.Is(err, ErrInvalidImage) {
		t.Error("a failed stream was reported as an invalid image")
	}
}

func TestSniff(t *testing.T) {
	cases := map[string]Format{
		"\xFF\xD8\xFF\xE0":             FormatJPEG,
		"\x89PNG\r\n\x1a\nxx":          FormatPNG,
		"RIFF\x00\x00\x00\x00WEBPVP8 ": FormatWebP,
		"\xFF\xD8":                     "",
		"RIFF\x00\x00\x00\x00WEB":      "",
	}
	for in, want := range cases {
		got, ok := sniff([]byte(in))
		if got != want || ok != (want != "") {
			t.Errorf("sniff(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestStoredValidatedCoverRoundTrips(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v, err := Validate(bytes.NewReader(vp8lSolid(20, 30, color.NRGBA{R: 9, G: 9, B: 9, A: 255}, false)), MaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.Put(1, v.Data)
	if err != nil {
		t.Fatal(err)
	}
	if info.Width != 20 || info.Height != 30 {
		t.Errorf("stored dimensions = %dx%d, want 20x30", info.Width, info.Height)
	}
	f, _, err := s.Open(1)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	if ct := ContentType(head[:n]); ct != "image/jpeg" {
		t.Errorf("served content type = %q, want image/jpeg", ct)
	}
}

func assertNear(t *testing.T, got color.Color, want color.NRGBA, tol int) {
	t.Helper()
	r, g, b, _ := got.RGBA()
	d := func(a uint32, b uint8) int {
		x := int(a>>8) - int(b)
		if x < 0 {
			return -x
		}
		return x
	}
	if d(r, want.R) > tol || d(g, want.G) > tol || d(b, want.B) > tol {
		t.Errorf("colour = (%d,%d,%d), want ~(%d,%d,%d) ±%d", r>>8, g>>8, b>>8, want.R, want.G, want.B, tol)
	}
}
