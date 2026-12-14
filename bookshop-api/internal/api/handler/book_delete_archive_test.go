package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// removeSpy records the paths the watcher suppressor was asked to cover and
// runs the removal. Paths is a concrete *pathx.Resolver (no seam to spy on
// Remove itself), so "never reaches Remove" is asserted three ways: the spy
// sees no Suppress call, the files are still on disk, and no audit row exists.
type removeSpy struct{ calls [][]string }

func (s *removeSpy) Suppress(_ int64, paths []string, fn func() error) error {
	s.calls = append(s.calls, append([]string(nil), paths...))
	return fn()
}

// TestRemoveFilesRefusesEntry (FR-038; R3): removeFiles returns errArchiveEntry
// for a book with an archive-entry row and never reaches Remove, not even for
// the loose file that precedes the entry.
func TestRemoveFilesRefusesEntry(t *testing.T) {
	root := t.TempDir()
	resolver, err := pathx.New(root, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte("bytes of "+name), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	loosePath, zipPath := write("loose.pdf"), write("pack.zip")

	entry := "inside/book.epub"
	book := &domain.Book{ID: 7, LibraryID: 1, Files: []domain.BookFile{
		{ID: 1, FileSubPath: "loose.pdf", FileName: "loose.pdf", FileType: domain.FileTypePDF},
		{ID: 2, FileSubPath: "pack.zip", FileName: "book.epub", FileType: domain.FileTypeEPUB, ArchiveEntry: &entry},
	}}

	spy := &removeSpy{}
	h := &Book{Paths: resolver, Suppressor: spy}
	store := &fakeAuditStore{}
	var got error
	WithAuditStore(store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = h.removeFiles(r, book)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/x", nil))

	if !errors.Is(got, errArchiveEntry) {
		t.Errorf("removeFiles error = %v, want errArchiveEntry", got)
	}
	for _, p := range []string{loosePath, zipPath} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed (R3: all-or-nothing): %v", filepath.Base(p), err)
		}
	}
	if len(spy.calls) != 0 {
		t.Errorf("the removal ran under the suppressor for %v; an entry book must be refused before any removal", spy.calls)
	}
	if n := len(store.entries); n != 0 {
		t.Errorf("%d audit rows written (%v), want none", n, store.entries)
	}
}

// TestRemoveFilesRefusesEntryOnly: a book whose only file is an archive entry
// is refused too, with nothing removed and no audit.
func TestRemoveFilesRefusesEntryOnly(t *testing.T) {
	root := t.TempDir()
	resolver, err := pathx.New(root, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(root, "pack.zip")
	if err := os.WriteFile(zipPath, []byte("zip bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := "inside/book.epub"
	book := &domain.Book{ID: 8, LibraryID: 1, Files: []domain.BookFile{
		{ID: 2, FileSubPath: "pack.zip", FileName: "book.epub", FileType: domain.FileTypeEPUB, ArchiveEntry: &entry},
	}}
	spy := &removeSpy{}
	h := &Book{Paths: resolver, Suppressor: spy}
	store := &fakeAuditStore{}
	var got error
	WithAuditStore(store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = h.removeFiles(r, book)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/x", nil))

	if !errors.Is(got, errArchiveEntry) {
		t.Errorf("removeFiles error = %v, want errArchiveEntry", got)
	}
	if _, err := os.Stat(zipPath); err != nil {
		t.Errorf("zip was removed: %v", err)
	}
	if len(spy.calls) != 0 || len(store.entries) != 0 {
		t.Errorf("suppress calls %v, audit rows %v; want none", spy.calls, store.entries)
	}
}
