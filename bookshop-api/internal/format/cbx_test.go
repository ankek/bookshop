package format

import (
	"archive/zip"
	"bytes"
	"context"
	"testing"
)

func buildCBZ(t *testing.T, files map[string][]byte) ([]byte, int64) {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), int64(buf.Len())
}

const comicInfoXML = `<?xml version="1.0"?>
<ComicInfo>
  <Title>The Coming of Galactus</Title>
  <Series>Fantastic Four</Series>
  <Number>48</Number>
  <Summary>Galactus arrives.</Summary>
  <Year>1966</Year><Month>3</Month><Day>1</Day>
  <Writer>Stan Lee</Writer>
  <Penciller>Jack Kirby</Penciller>
  <Publisher>Marvel</Publisher>
  <Genre>Superhero, Action</Genre>
  <PageCount>20</PageCount>
  <LanguageISO>en</LanguageISO>
</ComicInfo>`

func TestCBZExtractWithComicInfo(t *testing.T) {
	data, size := buildCBZ(t, map[string][]byte{
		"ComicInfo.xml": []byte(comicInfoXML),
		"page01.jpg":    []byte("img1"),
		"page02.jpg":    []byte("img2"),
	})

	m, err := CBZ{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}

	if m.Title != "The Coming of Galactus" {
		t.Errorf("title = %q", m.Title)
	}
	if m.SeriesName != "Fantastic Four" {
		t.Errorf("series = %q", m.SeriesName)
	}
	if m.SeriesNumber == nil || *m.SeriesNumber != 48 {
		t.Errorf("seriesNumber = %v", m.SeriesNumber)
	}
	// Writer first, then penciller: the order a reader expects.
	if len(m.Authors) != 2 || m.Authors[0] != "Stan Lee" || m.Authors[1] != "Jack Kirby" {
		t.Errorf("authors = %v", m.Authors)
	}
	if len(m.Categories) != 2 {
		t.Errorf("categories = %v", m.Categories)
	}
	// ComicInfo's PageCount counts story pages and wins over the image count,
	// which includes covers and ads.
	if m.PageCount == nil || *m.PageCount != 20 {
		t.Errorf("pageCount = %v, want 20 from ComicInfo", m.PageCount)
	}
	if m.PublishedAt == nil || m.PublishedAt.Year() != 1966 {
		t.Errorf("publishedAt = %v", m.PublishedAt)
	}
}

// Most comic archives carry no ComicInfo.xml at all. Page count from the image
// count must still work.
func TestCBZWithoutComicInfoStillCountsPages(t *testing.T) {
	data, size := buildCBZ(t, map[string][]byte{
		"001.jpg": []byte("a"), "002.jpg": []byte("b"), "003.png": []byte("c"),
	})

	m, err := CBZ{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if m.PageCount == nil || *m.PageCount != 3 {
		t.Errorf("pageCount = %v, want 3", m.PageCount)
	}
}

// Page order is by name, case-insensitively: archives mix "Page01" and
// "page02", and a case-sensitive sort would scramble the book and pick the
// wrong cover.
func TestCBZCoverIsFirstPageCaseInsensitively(t *testing.T) {
	data, size := buildCBZ(t, map[string][]byte{
		"page02.jpg": []byte("second"),
		"Page01.jpg": []byte("first"),
		"page03.jpg": []byte("third"),
	})

	cover, err := CBZ{}.Cover(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if string(cover.Data) != "first" {
		t.Errorf("cover = %q, want the first page by case-insensitive name", cover.Data)
	}
	if cover.ContentType != "image/jpeg" {
		t.Errorf("contentType = %q", cover.ContentType)
	}
}

// macOS resource forks are images by extension and sort before real pages.
// Without filtering they become the cover of every archive zipped on a Mac.
func TestCBZIgnoresMacOSResourceForks(t *testing.T) {
	data, size := buildCBZ(t, map[string][]byte{
		"__MACOSX/._page01.jpg": []byte("junk"),
		"page01.jpg":            []byte("real"),
	})

	cover, err := CBZ{}.Cover(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if string(cover.Data) != "real" {
		t.Errorf("cover = %q, want the real page", cover.Data)
	}

	m, err := CBZ{}.Extract(context.Background(), bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if m.PageCount == nil || *m.PageCount != 1 {
		t.Errorf("pageCount = %v, want 1", m.PageCount)
	}
}

func TestCBZWithNoImages(t *testing.T) {
	data, size := buildCBZ(t, map[string][]byte{"readme.txt": []byte("nothing here")})

	if _, err := (CBZ{}).Cover(context.Background(), bytes.NewReader(data), size); err == nil {
		t.Fatal("expected an error when the archive holds no images")
	}
}
