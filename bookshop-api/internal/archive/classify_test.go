package archive

import (
	"fmt"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

func ixOf(other int, entryNames ...string) Index {
	ix := Index{Skipped: map[Reason]int{}, Other: other}
	for _, n := range entryNames {
		ix.Entries = append(ix.Entries, Entry{Name: n})
	}
	return ix
}

func pages(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%03d.jpg", i+1)
	}
	return out
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		ix   Index
		cbx  bool
		want Kind
	}{
		{"one EPUB is a container", ixOf(0, "a.epub"), true, KindContainer},
		{"books in folders", ixOf(0, "x/a.epub", "y/b.pdf"), false, KindContainer},
		{"container needs no CBX", ixOf(0, "a.fb2"), false, KindContainer},
		{"images plus one EPUB is a container", ixOf(0, append(pages(5), "book.epub")...), true, KindContainer},
		{"container survives a stray txt", ixOf(1, "a.epub"), true, KindContainer},
		{"nested CBZ counts as a book", ixOf(0, "vol1.cbz"), true, KindContainer},

		{"comic: 2 images", ixOf(0, pages(2)...), true, KindComic},
		{"comic: many images and ComicInfo", ixOf(0, append(pages(20), "ComicInfo.xml")...), true, KindComic},
		{"comic: ComicInfo any case", ixOf(0, append(pages(3), "comicinfo.XML")...), true, KindComic},
		{"comic: images in subfolder", ixOf(0, "pages/001.png", "pages/002.PNG", "ComicInfo.xml"), true, KindComic},

		{"one image is empty", ixOf(0, "001.jpg"), true, KindEmpty},
		{"one image plus ComicInfo is empty", ixOf(0, "001.jpg", "ComicInfo.xml"), true, KindEmpty},
		{"CBX not allowed -> empty", ixOf(0, pages(10)...), false, KindEmpty},
		{"stray txt disqualifies a comic (A11)", ixOf(1, pages(10)...), true, KindEmpty},
		{"stray nfo disqualifies even with ComicInfo", ixOf(2, append(pages(10), "ComicInfo.xml")...), true, KindEmpty},
		{"no entries is empty", ixOf(0), true, KindEmpty},
		{"only ComicInfo is empty", ixOf(0, "ComicInfo.xml"), true, KindEmpty},
		{"only other files is empty", ixOf(4), true, KindEmpty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.ix, tc.cbx); got != tc.want {
				t.Errorf("Classify = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClassifyFromIndex(t *testing.T) {
	cases := []struct {
		name  string
		specs []spec
		cbx   bool
		want  Kind
	}{
		{"comic with ignorables", []spec{{Name: "__MACOSX/._001.jpg"}, {Name: "001.jpg"}, {Name: "002.jpg"}, {Name: "ComicInfo.xml"}, {Name: "pages/"}, {Name: ".DS_Store"}}, true, KindComic},
		{"stray txt in a real zip", []spec{{Name: "001.jpg"}, {Name: "002.jpg"}, {Name: "notes.txt"}}, true, KindEmpty},
		{"one image", []spec{{Name: "001.jpg"}}, true, KindEmpty},
		{"images plus EPUB", []spec{{Name: "001.jpg"}, {Name: "002.jpg"}, {Name: "b.epub"}}, true, KindContainer},
		{"comic with CBX off", []spec{{Name: "001.jpg"}, {Name: "002.jpg"}}, false, KindEmpty},
		{"unreadable names do not make a comic", []spec{{Name: "../001.jpg"}, {Name: "../002.jpg"}}, true, KindEmpty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix, err := readIndex(t, archivetest.Build(tc.specs...), DefaultLimits())
			if err != nil {
				t.Fatalf("ReadIndex: %v", err)
			}
			if got := Classify(ix, tc.cbx); got != tc.want {
				t.Errorf("Classify = %q, want %q (index %+v)", got, tc.want, ix)
			}
		})
	}
}
