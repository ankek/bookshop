package api_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// TestExistingLibrariesUnchanged (SC-009, NFR-012): a library created through
// the API WITHOUT scanArchives stores false and ignores a zip in its tree: no
// entry rows, no library_archives rows, and the loose-file goldens (the same
// world as TestGoldenResponses: books-page, library, library-health) are
// byte-for-byte what they were before the zip feature. Own top-level test, one
// live server.
func TestExistingLibrariesUnchanged(t *testing.T) {
	s := newServer(t).asAdmin()

	// The TestGoldenResponses world, plus a zip holding a real EPUB.
	writeEPUBWithCover(t, s.root, "Dune.epub", "Dune")
	writeEPUB(t, s.root, "Children.epub", "Children of Dune")
	writeArchiveZips(t, s.root, map[string][]archivetest.Spec{
		"Ignored.zip": {{Name: "inside.epub", Body: syntheticEPUB(t, "Ignored Inside"), Method: archivetest.Store, Flags: archivetest.FlagUTF8}},
	})
	lib := s.createLibrary("Fiction") // no scanArchives key at all
	if task := s.scan(lib); task["status"] != "COMPLETED" {
		t.Fatalf("scan ended %v, want COMPLETED: %v", task["status"], task)
	}

	var got struct {
		ScanArchives bool `json:"scanArchives"`
	}
	s.decode(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d", lib), nil), http.StatusOK), &got)
	if got.ScanArchives {
		t.Error("a library created without scanArchives stores true, want false")
	}
	var stored bool
	if err := s.pool.QueryRow(context.Background(), `SELECT scan_archives FROM libraries WHERE id = $1`, lib).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored {
		t.Error("libraries.scan_archives = true, want false")
	}

	count := func(query string) int {
		var n int
		if err := s.pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM book_files WHERE archive_entry IS NOT NULL`); n != 0 {
		t.Errorf("archive entry rows = %d, want 0: a zip is ignored when scanArchives is off", n)
	}
	if n := count(`SELECT count(*) FROM library_archives`); n != 0 {
		t.Errorf("library_archives rows = %d, want 0", n)
	}
	if n := count(`SELECT count(*) FROM book_files WHERE file_name ILIKE '%.zip'`); n != 0 {
		t.Errorf("a zip became a book file (%d rows), want it ignored", n)
	}
	if n := count(`SELECT count(*) FROM books`); n != 2 {
		t.Errorf("books = %d, want 2 (the two loose EPUBs only)", n)
	}

	// The existing goldens, asserted against the files committed on main.
	for _, g := range []struct{ name, path string }{
		{"books-page", "/api/v1/books"},
		{"library", fmt.Sprintf("/api/v1/libraries/%d", lib)},
		{"library-health", fmt.Sprintf("/api/v1/libraries/%d/health", lib)},
	} {
		t.Run(g.name, func(t *testing.T) {
			rec := s.expect(s.do(http.MethodGet, g.path, nil), http.StatusOK)
			assertGolden(t, g.name, rec.Body.Bytes())
		})
	}
}
