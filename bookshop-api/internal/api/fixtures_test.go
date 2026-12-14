package api_test

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// writeEPUB puts a real EPUB on disk so the tests exercise the actual
// extractor rather than a stub.
func writeEPUB(t *testing.T, root, relPath, title string) {
	t.Helper()
	writeEPUBWith(t, root, relPath, title, "Frank Herbert")
}

func writeEPUBWith(t *testing.T, root, relPath, title, author string) {
	t.Helper()
	writeEPUBArchive(t, root, relPath, title, author, nil)
}

// writeEPUBWithCover embeds a cover image so the cover extraction and media
// route are exercised end to end.
func writeEPUBWithCover(t *testing.T, root, relPath, title string) {
	t.Helper()
	writeEPUBArchive(t, root, relPath, title, "Frank Herbert", pngBytes(t))
}

func writeEPUBArchive(t *testing.T, root, relPath, title, author string, coverPNG []byte) {
	t.Helper()

	manifest := ""
	if coverPNG != nil {
		manifest = `<item id="cover-image" href="cover.png" media-type="image/png" properties="cover-image"/>`
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	add := func(name string, body []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}

	add("mimetype", []byte("application/epub+zip"))
	add("META-INF/container.xml", []byte(`<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`))
	add("content.opf", []byte(`<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
    <dc:creator>`+author+`</dc:creator>
    <dc:language>en</dc:language>
  </metadata>
  <manifest>`+manifest+`</manifest>
</package>`))
	if coverPNG != nil {
		add("cover.png", coverPNG)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	full := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pngBytes(t *testing.T) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 60, 90))
	img.Set(0, 0, color.RGBA{R: 200, G: 40, B: 40, A: 255})

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
