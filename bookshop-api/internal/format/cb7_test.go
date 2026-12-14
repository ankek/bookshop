package format

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
)

func readFixture(t *testing.T, name string) ([]byte, int64) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b, int64(len(b))
}

func TestCB7ExtractFixtures(t *testing.T) {
	tests := []struct {
		file, title, series, lang string
		number                    float64
		authors                   []string
		year                      int
		pages                     int32
		cover                     string
	}{
		{"cb7/test-comic-one.cb7", "Test Comic One", "Fixture Comics", "en", 1, []string{"Fixture Author", "Fixture Artist"}, 2020, 3, "image/png"},
		{"cb7/test-comic-two.cb7", "Test Comic Two", "Fixture Comics", "ja", 2, []string{"Fixture Author", "Second Writer"}, 2021, 0, "image/jpeg"},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			data, size := readFixture(t, tc.file)
			m, err := CBZ{}.Extract(context.Background(), bytes.NewReader(data), size)
			if err != nil {
				t.Fatal(err)
			}
			if m.Title != tc.title || m.SeriesName != tc.series || m.Language != tc.lang {
				t.Errorf("got title=%q series=%q lang=%q", m.Title, m.SeriesName, m.Language)
			}
			if m.SeriesNumber == nil || *m.SeriesNumber != tc.number {
				t.Errorf("series number = %v, want %v", m.SeriesNumber, tc.number)
			}
			for _, want := range tc.authors {
				if !slices.Contains(m.Authors, want) {
					t.Errorf("authors = %v, missing %q", m.Authors, want)
				}
			}
			if m.PublishedAt == nil || m.PublishedAt.Year() != tc.year {
				t.Errorf("published = %v, want year %d", m.PublishedAt, tc.year)
			}
			if tc.pages > 0 && (m.PageCount == nil || *m.PageCount != tc.pages) {
				t.Errorf("page count = %v, want %d", m.PageCount, tc.pages)
			}

			cover, err := CBZ{}.Cover(context.Background(), bytes.NewReader(data), size)
			if err != nil {
				t.Fatal(err)
			}
			if len(cover.Data) == 0 || cover.ContentType != tc.cover {
				t.Errorf("cover len=%d type=%q, want non-empty %q", len(cover.Data), cover.ContentType, tc.cover)
			}
		})
	}
}

func TestCB7HostileInputsError(t *testing.T) {
	for _, f := range []string{"hostile/truncated.cb7", "hostile/garbage.cb7"} {
		t.Run(f, func(t *testing.T) {
			data, size := readFixture(t, f)
			if _, err := (CBZ{}).Extract(context.Background(), bytes.NewReader(data), size); err == nil {
				t.Error("Extract: want error")
			}
			if _, err := (CBZ{}).Cover(context.Background(), bytes.NewReader(data), size); err == nil {
				t.Error("Cover: want error")
			}
		})
	}
}

// fakeArchive lets tests describe an entry whose header lies about its size.
type fakeArchive struct {
	entry archiveEntry
	body  []byte
}

func (f fakeArchive) Entries() []archiveEntry { return []archiveEntry{f.entry} }
func (f fakeArchive) Open(archiveEntry) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f.body)), nil
}

func TestReadEntryCapped(t *testing.T) {
	// Declared size over the cap is rejected before reading.
	over := fakeArchive{entry: archiveEntry{Name: "a.png", Size: 11}, body: []byte("x")}
	if _, err := readEntryCapped(over, over.entry, 10); !errors.Is(err, errEntryTooLarge) {
		t.Errorf("declared overflow: got %v", err)
	}
	// A header that under-declares but streams more is caught while reading.
	liar := fakeArchive{entry: archiveEntry{Name: "a.png", Size: 1}, body: bytes.Repeat([]byte("x"), 50)}
	if _, err := readEntryCapped(liar, liar.entry, 10); !errors.Is(err, errEntryTooLarge) {
		t.Errorf("streamed overflow: got %v", err)
	}
	ok := fakeArchive{entry: archiveEntry{Name: "a.png", Size: 10}, body: bytes.Repeat([]byte("x"), 10)}
	if b, err := readEntryCapped(ok, ok.entry, 10); err != nil || len(b) != 10 {
		t.Errorf("at cap: len=%d err=%v", len(b), err)
	}
}

func TestCBZOversizedCoverEntryErrors(t *testing.T) {
	big := bytes.Repeat([]byte{0}, maxCoverBytes+1)
	data, size := buildCBZ(t, map[string][]byte{"001.jpg": big})
	if _, err := (CBZ{}).Cover(context.Background(), bytes.NewReader(data), size); !errors.Is(err, errEntryTooLarge) {
		t.Errorf("got %v, want errEntryTooLarge", err)
	}
}

func TestCBZViaSharedInterface(t *testing.T) {
	data, size := buildCBZ(t, map[string][]byte{
		"b.jpg": []byte("b"), "A.png": []byte("a"), "ComicInfo.xml": []byte(comicInfoXML), "dir/": nil,
	})
	a, err := openComicArchive(bytes.NewReader(data), size)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.(zipArchive); !ok {
		t.Fatalf("zip magic should yield zipArchive, got %T", a)
	}
	imgs := imageEntries(a)
	if len(imgs) != 2 || imgs[0].Name != "A.png" {
		t.Fatalf("images = %v", imgs)
	}
	if info := readComicInfo(a); info == nil || info.Series != "Fantastic Four" {
		t.Errorf("comic info = %+v", info)
	}
	b, err := readEntryCapped(a, imgs[0], maxCoverBytes)
	if err != nil || string(b) != "a" {
		t.Errorf("cover = %q, %v", b, err)
	}

	d, dsize := readFixture(t, "cb7/test-comic-one.cb7")
	a7, err := openComicArchive(bytes.NewReader(d), dsize)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a7.(sevenZipArchive); !ok {
		t.Fatalf("7z magic should yield sevenZipArchive, got %T", a7)
	}
}
