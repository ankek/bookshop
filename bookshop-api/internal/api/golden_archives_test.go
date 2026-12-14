package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Goldens for the zip-archive wire additions (T007). Each test that starts a
// live server is its own top-level Test*: a second fixture in one test lets
// its River scan job be stolen by the first.

// TestGoldenArchiveEntryBook pins the BookFile shape of an archive entry: a
// non-null archiveEntryPath with fileSubPath naming the zip. The store does
// not read archive_entry yet, so the file is taken from a real response and
// re-marshalled through the real DTO.
func TestGoldenArchiveEntryBook(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUB(t, s.root, "Dune.epub", "Dune")
	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	id := int64(page["content"].([]any)[0].(map[string]any)["id"].(float64))

	rec := s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", id), nil), http.StatusOK)
	var book dto.Book
	s.decode(rec, &book)
	if len(book.Files) == 0 {
		t.Fatal("book has no files")
	}
	entry := "Dune.epub"
	book.Files[0].FileSubPath = "books.zip"
	book.Files[0].ArchiveEntryPath = &entry
	body, err := json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	assertGolden(t, "book-archive-entry", body)
}

// TestGoldenLibraryScanArchivesOn creates a library with scanArchives through
// the API and checks the update semantics (A5, A6).
func TestGoldenLibraryScanArchivesOn(t *testing.T) {
	s := newServer(t).asAdmin()

	rec := s.expect(s.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": "Zips", "paths": []string{"."},
		"organizationMode": "AUTO_DETECT",
		"allowedFormats":   []string{"EPUB", "PDF", "CBX"},
		"formatPriority":   []string{"EPUB", "PDF"},
		"watch":            false, "fileNamingPattern": nil,
		"scanArchives": true,
	}), http.StatusCreated)
	assertGolden(t, "library-scan-archives-on", rec.Body.Bytes())

	var lib struct {
		ID           int64 `json:"id"`
		ScanArchives bool  `json:"scanArchives"`
	}
	s.decode(rec, &lib)
	if !lib.ScanArchives {
		t.Fatal("scanArchives not persisted on create")
	}
	path := fmt.Sprintf("/api/v1/libraries/%d", lib.ID)

	// Omitted keeps the stored value.
	s.decode(s.expect(s.do(http.MethodPut, path, map[string]any{"name": "Zips 2"}), http.StatusOK), &lib)
	if !lib.ScanArchives {
		t.Error("PUT without scanArchives changed it")
	}
	// Explicit null keeps it too.
	s.decode(s.expect(s.do(http.MethodPut, path, map[string]any{"scanArchives": nil}), http.StatusOK), &lib)
	if !lib.ScanArchives {
		t.Error("PUT with null scanArchives changed it")
	}
	s.decode(s.expect(s.do(http.MethodPut, path, map[string]any{"scanArchives": false}), http.StatusOK), &lib)
	if lib.ScanArchives {
		t.Error("PUT scanArchives=false did not apply")
	}
	if rows := s.auditRows("LIBRARY_UPDATE"); len(rows) != 3 {
		t.Errorf("LIBRARY_UPDATE audit rows = %d, want 3", len(rows))
	}
}

// TestGoldenArchiveErrors pins the two new error bodies and the OPDS 503.
func TestGoldenArchiveErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *httpx.Error
		path string
		want int
	}{
		{"error-archive-entry-not-deletable",
			httpx.NewError(httpx.ErrArchiveEntryNotDeletable, "Books inside a zip archive cannot be deleted from disk"),
			"/api/v1/books/1", http.StatusConflict},
		{"error-service-unavailable",
			httpx.NewError(httpx.ErrServiceUnavailable, "Too many downloads in progress, retry shortly"),
			"/api/v1/books/1/download", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httpx.WriteError(rec, httptest.NewRequest(http.MethodGet, tc.path, nil), tc.err)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			assertGolden(t, tc.name, rec.Body.Bytes())
		})
	}

	// OPDS answers plain text. The handler's opdsError helper is unexported
	// (and the 503 call site lands with the download task), so the response is
	// written here with the same shape: text/plain, nosniff, Retry-After.
	t.Run("opds-503", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rec.Header().Set("X-Content-Type-Options", "nosniff")
		rec.Header().Set("Retry-After", "2")
		rec.WriteHeader(http.StatusServiceUnavailable)
		_, _ = rec.WriteString("Busy, retry shortly\n")
		assertGoldenRaw(t, "opds-503", "txt", rec.Code, rec.Body.Bytes(), rec.Header())
	})
}

// TestGoldenLibraryHealthArchives pins the health archives block with real
// rows (T011): an UNREADABLE + CORRUPT item, an OK item with skipped entries
// and a null errorCode, and a clean archive that counts but is not listed. The
// same document, wrapped in the push envelope, is pinned as the push
// library-health-archives golden (the push emitter forwards the REST resource
// unchanged; see push.LibraryHealthEvents).
func TestGoldenLibraryHealthArchives(t *testing.T) {
	s := newServer(t).asAdmin()
	lib := s.createLibrary("Fiction")

	libs := postgres.NewLibraryStore(s.pool)
	mod := time.Unix(1_700_000_000, 0).UTC()
	corrupt := domain.ArchiveErrCorrupt
	for _, a := range []domain.Archive{
		{SubPath: "bad.zip", Kind: domain.ArchiveKindContainer, Status: domain.ArchiveStatusUnreadable, ErrorCode: &corrupt},
		{SubPath: "mixed.zip", Kind: domain.ArchiveKindContainer, Status: domain.ArchiveStatusOK,
			EntryCount: 3, SkippedCount: 2, EncryptedCount: 1},
		{SubPath: "clean.zip", Kind: domain.ArchiveKindContainer, Status: domain.ArchiveStatusOK, EntryCount: 5},
	} {
		a.LibraryID, a.SizeBytes, a.ModifiedAt, a.LastScannedAt = lib, 10, mod, mod
		if err := libs.UpsertArchive(context.Background(), a); err != nil {
			t.Fatal(err)
		}
	}

	rec := s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d/health", lib), nil), http.StatusOK)
	assertGolden(t, "library-health-archives", rec.Body.Bytes())

	var h struct {
		Archives dto.ArchiveHealth `json:"archives"`
	}
	s.decode(rec, &h)
	if a := h.Archives; a.Count != 3 || a.Unreadable != 1 || a.SkippedEntries != 2 || a.EncryptedEntries != 1 || len(a.Items) != 2 {
		t.Errorf("archives block = %+v", a)
	}

	// Push frame: topic envelope around the same payload, written in the push
	// golden format (sorted keys, two-space indent).
	var payload any
	s.decode(rec, &payload)
	frame := map[string]any{"topic": push.TopicLibraryHealth, "payload": normalizeVolatile(payload)}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(frame); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("..", "push", "testdata", "golden", "library-health-archives.json")
	if *updateGolden {
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading push golden: %v (regenerate with -update)", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("push library-health-archives changed.\n--- want ---\n%s\n--- got ---\n%s", want, buf.Bytes())
	}
}
