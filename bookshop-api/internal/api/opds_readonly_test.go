package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// READ_ONLY_STORAGE (FR-032, FR-024, architecture 11): the catalog only reads
// the library, so feeds, search, covers and downloads keep working.

const readOnlyTitle = "Read Only Tale"

// newReadOnlyFixture is a server whose storage is read-only, holding one
// scanned book and a member who may use the catalog and download.
func newReadOnlyFixture(t *testing.T) (*opdsServer, int64, int64) {
	t.Helper()
	srv := newServerStorage(t, true, nil, nil, nil, nil).asAdmin()
	s := &opdsServer{server: srv, gate: srv.opdsGate()}

	writeIsoEPUB(t, s.root, "ro/tale.epub", readOnlyTitle, "Rhea Reader", "", 0, pngBytes(t))
	lib := (&isoFixture{opdsServer: s}).createLibraryAt("Read Only Library", "ro", "EPUB")
	s.scan(lib)

	var book, file int64
	if err := s.pool.QueryRow(context.Background(),
		`SELECT b.id, f.id FROM books b
		   JOIN book_metadata m ON m.book_id = b.id
		   JOIN book_files f ON f.book_id = b.id
		  WHERE m.title = $1`, readOnlyTitle).Scan(&book, &file); err != nil {
		t.Fatalf("fixture: the book was not scanned: %v", err)
	}
	return s, book, file
}

func TestOPDSReadOnlyCatalogStillServes(t *testing.T) {
	s, book, file := newReadOnlyFixture(t)

	var settings struct {
		Runtime struct {
			ReadOnlyStorage bool `json:"readOnlyStorage"`
		} `json:"runtime"`
	}
	s.decode(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK), &settings)
	if !settings.Runtime.ReadOnlyStorage {
		t.Fatal("the server is not in read-only storage mode, so the checks below prove nothing")
	}

	get := func(path string) *httptest.ResponseRecorder {
		return s.routerReq(http.MethodGet, path, login("admin"))
	}

	for _, path := range []string{opdsPath, opdsPath + "/recent", opdsPath + "/books", opdsPath + "/random"} {
		rec := get(path)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/atom+xml") {
			t.Errorf("GET %s = %d %q, want an Atom feed", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	search := get(opdsPath + "/search?q=" + url.QueryEscape("Read Only"))
	if search.Code != http.StatusOK || !strings.Contains(search.Body.String(), readOnlyTitle) {
		t.Errorf("search = %d, want 200 listing %q:\n%s", search.Code, readOnlyTitle, search.Body)
	}

	for _, kind := range []string{"cover", "thumbnail"} {
		rec := get(fmt.Sprintf("%s/books/%d/%s", opdsPath, book, kind))
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") || rec.Body.Len() == 0 {
			t.Errorf("%s = %d %q (%d bytes), want an image", kind, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
	}

	dl := get(fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath, book, file))
	if dl.Code != http.StatusOK || dl.Body.Len() == 0 {
		t.Errorf("download = %d (%d bytes), want the file", dl.Code, dl.Body.Len())
	}
}
