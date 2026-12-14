package cover

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 1, A: 255})

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPutRecordsDimensionsAndRoundTrips(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	data := pngBytes(t, 120, 180)
	info, err := s.Put(7, data)
	if err != nil {
		t.Fatal(err)
	}
	if info.Width != 120 || info.Height != 180 {
		t.Errorf("dimensions = %dx%d, want 120x180", info.Width, info.Height)
	}
	if info.Hash == "" {
		t.Error("hash is empty; nothing can detect a changed cover")
	}

	f, _, err := s.Open(7)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Error("stored bytes differ from what was written")
	}
}

// The hash is what detects a changed cover, so identical bytes must hash
// identically and different bytes must not.
func TestHashTracksContent(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	first, err := s.Put(1, pngBytes(t, 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	same, err := s.Put(2, pngBytes(t, 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Put(3, pngBytes(t, 11, 10))
	if err != nil {
		t.Fatal(err)
	}

	if first.Hash != same.Hash {
		t.Error("identical covers hashed differently")
	}
	if first.Hash == other.Hash {
		t.Error("different covers hashed identically")
	}
}

// A replaced cover must not leave a temporary file behind: the directory holds
// one file per book and nothing else.
func TestReplaceLeavesNoTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Put(4, pngBytes(t, 10, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(4, pngBytes(t, 20, 20)); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(filepath.Join(dir, "covers"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("cover directory holds %v, want exactly the one cover", names)
	}
}

func TestRemoveIsIdempotent(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(99); err != nil {
		t.Errorf("removing a cover that was never written: %v", err)
	}
}

// A cover whose format cannot be decoded still stores; it simply records no
// dimensions. A publisher's odd image must not drop the book.
func TestUndecodableCoverStillStores(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	info, err := s.Put(5, []byte("not an image"))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if info.Width != 0 || info.Height != 0 {
		t.Errorf("dimensions = %dx%d, want 0x0", info.Width, info.Height)
	}
}

func TestContentTypeFallsBackToJPEG(t *testing.T) {
	if got := ContentType([]byte{0x00, 0x01, 0x02}); got != "image/jpeg" {
		t.Errorf("ContentType = %q, want the image/jpeg fallback", got)
	}
	if got := ContentType([]byte("\x89PNG\r\n\x1a\n")); got != "image/png" {
		t.Errorf("ContentType = %q, want image/png", got)
	}
}
