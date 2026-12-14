package api_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestBookFilesCarryDRMProtected: the scan-time DRM flag reaches the wire on
// both the list and detail resources, true for a DRM file and false otherwise.
func TestBookFilesCarryDRMProtected(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUB(t, s.root, "Plain.epub", "Plain Book")
	// A real DRM fixture: encryption.xml references a content document. The
	// scanner, not SQL, must set drm_protected (A77).
	locked, err := os.ReadFile(filepath.Join("..", "format", "testdata", "drm", "epub-content-encrypted.epub"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.root, "Locked.epub"), locked, 0o644); err != nil {
		t.Fatal(err)
	}
	lib := s.createLibrary("DRM")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	want := map[string]bool{"Plain Book": false, "DRM Content Epub": true}
	seen := 0
	for _, b := range page["content"].([]any) {
		book := b.(map[string]any)
		title := book["metadata"].(map[string]any)["title"].(string)
		exp, ok := want[title]
		if !ok {
			continue
		}
		seen++
		check := func(where string, files []any) {
			if len(files) != 1 {
				t.Fatalf("%s %q: want 1 file, got %d", where, title, len(files))
			}
			got, present := files[0].(map[string]any)["drmProtected"]
			if !present {
				t.Fatalf("%s %q: drmProtected key missing", where, title)
			}
			if got != exp {
				t.Errorf("%s %q: drmProtected = %v, want %v", where, title, got, exp)
			}
		}
		check("list", book["files"].([]any))

		id := int64(book["id"].(float64))
		detail := s.raw(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", id), nil), http.StatusOK))
		check("detail", detail["files"].([]any))
	}
	if seen != 2 {
		t.Fatalf("expected both seeded books, saw %d", seen)
	}
}
