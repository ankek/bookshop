package format

import "testing"

func TestIsArchiveContainer(t *testing.T) {
	cases := map[string]bool{
		"a.zip": true, "A.ZIP": true, "x/y/b.Zip": true,
		"a.cbz": false, "a.epub": false, "a.cbr": false, "a.cb7": false,
		"zip": false, "a.zip.txt": false, "": false,
	}
	for p, want := range cases {
		if got := IsArchiveContainer(p); got != want {
			t.Errorf("IsArchiveContainer(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestIsArchiveContainerLeavesTypeForPath(t *testing.T) {
	if _, ok := TypeForPath("a.zip"); ok {
		t.Error("TypeForPath must not recognise .zip")
	}
	if ft, ok := TypeForPath("a.cbz"); !ok || ft != "CBX" {
		t.Errorf("TypeForPath(a.cbz) = %q, %v", ft, ok)
	}
}

func TestIsImage(t *testing.T) {
	cases := map[string]bool{
		"1.jpg": true, "1.JPEG": true, "p/2.png": true, "3.GIF": true,
		"4.webp": true, "5.bmp": true, "6.tif": true, "7.tiff": true,
		"a.epub": false, "ComicInfo.xml": false, "jpg": false, "": false,
	}
	for p, want := range cases {
		if got := IsImage(p); got != want {
			t.Errorf("IsImage(%q) = %v, want %v", p, got, want)
		}
	}
}
