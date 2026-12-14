package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// Delete refusal for books that live (partly) inside a zip (T026; SC-006,
// SC-012; FR-038, FR-039, FR-049; risk R3, critical). Every test is its own
// top-level test with one live server, over a synthetic temp library only.
//
// A scan never groups a loose file with a zip entry (Q13), so the mixed book
// (one loose PDF + one zip entry) is built by moving the loose file's
// book_files row onto the entry's book after the scan.

const (
	mixedLoosePDF = "Loose.pdf"
	mixedZip      = "Pack.zip"
	mixedEntry    = "inside/Entry Book.epub"
	plainEPUB     = "Plain.epub"
)

type mixedEnv struct {
	s          *server
	lib        int64
	bookID     int64 // the mixed book: loose PDF + zip entry
	plainBook  int64 // a loose-only EPUB book (0 when not created)
	zipBytes   []byte
	looseBytes string
}

// newMixedEnv scans a library holding Pack.zip (one EPUB entry) and a loose
// Loose.pdf, then makes both files one book. withPlain adds a loose-only book.
func newMixedEnv(t *testing.T, readOnly, withPlain bool) *mixedEnv {
	t.Helper()
	s := newServerStorage(t, readOnly, nil, nil, nil, nil).asAdmin()
	body := syntheticEPUB(t, "Entry Book")
	zips := writeArchiveZips(t, s.root, map[string][]archivetest.Spec{
		mixedZip: {{Name: mixedEntry, Body: body, Method: archivetest.Store, Flags: archivetest.FlagUTF8}},
	})
	e := &mixedEnv{s: s, zipBytes: zips[mixedZip], looseBytes: "%PDF-1.4\n% synthetic loose pdf for the delete refusal test\n%%EOF\n"}
	writeRaw(t, s.root, mixedLoosePDF, e.looseBytes)
	if withPlain {
		writeEPUB(t, s.root, plainEPUB, "Plain Book")
	}
	e.lib = s.createArchiveLibrary("Mixed Delete")
	if task := s.scan(e.lib); task["status"] != "COMPLETED" {
		t.Fatalf("scan ended %v, want COMPLETED: %v", task["status"], task)
	}
	entry := s.requireEntryRows([]archiveEntryFixture{{Zip: mixedZip, Entry: mixedEntry}})[mixedZip+"!"+mixedEntry]
	loose := s.looseRow(mixedLoosePDF)
	if withPlain {
		e.plainBook = s.looseRow(plainEPUB).BookID
	}

	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `UPDATE book_files SET book_id = $1 WHERE id = $2`, entry.BookID, loose.FileID); err != nil {
		t.Fatalf("move the loose pdf onto the entry's book: %v", err)
	}
	if loose.BookID != entry.BookID {
		if _, err := s.pool.Exec(ctx, `DELETE FROM books WHERE id = $1`, loose.BookID); err != nil {
			t.Fatalf("drop the emptied loose book: %v", err)
		}
	}
	e.bookID = entry.BookID

	// Preconditions: the fixture is what the test says it is.
	var book struct {
		Files []struct {
			FileName     string  `json:"fileName"`
			ArchiveEntry *string `json:"archiveEntryPath"`
		} `json:"files"`
	}
	s.decode(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", e.bookID), nil), http.StatusOK), &book)
	if len(book.Files) != 2 {
		t.Fatalf("mixed book has %d files, want 2 (loose pdf + zip entry): %+v", len(book.Files), book.Files)
	}
	if _, err := os.Stat(e.coverPath()); err != nil {
		t.Fatalf("precondition: the scan stored no cover for the mixed book: %v", err)
	}
	return e
}

func (e *mixedEnv) coverPath() string {
	return filepath.Join(e.s.data, "covers", fmt.Sprintf("%d.img", e.bookID))
}

func (e *mixedEnv) deletePath(deleteFiles bool) string {
	return fmt.Sprintf("/api/v1/books/%d?deleteFiles=%t", e.bookID, deleteFiles)
}

func (s *server) auditTotal() int {
	s.t.Helper()
	rows, _, err := s.audit.List(context.Background(), auditlog.Filter{}, auditlog.Page{Limit: 1000, Direction: "asc"})
	if err != nil {
		s.t.Fatal(err)
	}
	return len(rows)
}

func (s *server) bookFileRows(bookID int64) int {
	s.t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM book_files WHERE book_id = $1`, bookID).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *server) bookExists(bookID int64) bool {
	s.t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM books WHERE id = $1`, bookID).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n == 1
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var b struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("not an error body: %v: %.200s", err, rec.Body)
	}
	return b.Code
}

// TestDeleteArchiveEntryRefused (SC-006, FR-038, FR-049): all-or-nothing. The
// loose PDF is NOT deleted although it alone could have been.
func TestDeleteArchiveEntryRefused(t *testing.T) {
	e := newMixedEnv(t, false, false)
	s := e.s
	before := snapshotTree(t, s.root)
	coverBefore, err := os.ReadFile(e.coverPath())
	if err != nil {
		t.Fatal(err)
	}
	auditBefore := s.auditTotal()
	filesBefore := s.bookFileRows(e.bookID)

	rec := s.do(http.MethodDelete, e.deletePath(true), nil)

	// Record the damage first (R3), whatever the status was.
	after := snapshotTree(t, s.root)
	if _, ok := after[mixedLoosePDF]; !ok {
		t.Errorf("R3: the loose %s was DELETED by deleteFiles=true on a mixed book", mixedLoosePDF)
	}
	if _, ok := after[mixedZip]; !ok {
		t.Errorf("R3: the zip %s was DELETED by deleteFiles=true (every book inside it loses its file)", mixedZip)
	}
	requireTreeUnchanged(t, "the library tree after a refused delete", before, after)
	if got, _ := os.ReadFile(filepath.Join(s.root, mixedZip)); string(got) != string(e.zipBytes) {
		t.Errorf("the zip bytes changed")
	}
	if got, _ := os.ReadFile(filepath.Join(s.root, mixedLoosePDF)); string(got) != e.looseBytes {
		t.Errorf("the loose pdf bytes changed")
	}

	if rec.Code != http.StatusConflict {
		t.Errorf("DELETE ?deleteFiles=true on a mixed book = %d, want 409 ARCHIVE_ENTRY_NOT_DELETABLE: %s", rec.Code, rec.Body)
	} else if code := errorCode(t, rec); code != "ARCHIVE_ENTRY_NOT_DELETABLE" {
		t.Errorf("error code = %s, want ARCHIVE_ENTRY_NOT_DELETABLE", code)
	}
	requireErrorGolden(t, "error-archive-entry-not-deletable", fmt.Sprintf("/api/v1/books/%d", e.bookID), rec.Body.Bytes())

	if n := s.bookFileRows(e.bookID); n != filesBefore {
		t.Errorf("book_files rows of the book = %d, want %d (no row purged)", n, filesBefore)
	}
	if !s.bookExists(e.bookID) {
		t.Errorf("the books row was purged")
	}
	if rec := s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", e.bookID), nil); rec.Code != http.StatusOK {
		t.Errorf("the book is no longer visible: GET = %d", rec.Code)
	}
	coverAfter, err := os.ReadFile(e.coverPath())
	if err != nil {
		t.Errorf("the cover file is gone: %v", err)
	} else if string(coverAfter) != string(coverBefore) {
		t.Errorf("the cover file changed")
	}
	if n := s.auditTotal(); n != auditBefore {
		t.Errorf("audit rows = %d, want %d: a refused delete writes none (FR-049): %v / %v",
			n, auditBefore, s.auditRows(auditlog.ActionBookDelete), s.auditRows(auditlog.ActionBookFileDelete))
	}
}

// TestDeleteArchiveSoftDelete: deleteFiles=false works as today for a zipped
// book: hidden, nothing on disk touched.
func TestDeleteArchiveSoftDelete(t *testing.T) {
	e := newMixedEnv(t, false, false)
	s := e.s
	before := snapshotTree(t, s.root)

	s.expect(s.do(http.MethodDelete, e.deletePath(false), nil), http.StatusNoContent)

	requireTreeUnchanged(t, "the library tree after a soft delete", before, snapshotTree(t, s.root))
	s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", e.bookID), nil), http.StatusNotFound)
	if n := s.bookFileRows(e.bookID); n != 2 {
		t.Errorf("book_files rows = %d, want 2 (soft delete keeps them)", n)
	}
	if !s.bookExists(e.bookID) {
		t.Errorf("a soft delete must retain the books row")
	}
	if _, err := os.Stat(e.coverPath()); err != nil {
		t.Errorf("a soft delete removed the cover: %v", err)
	}
	row := s.onlyAuditRow(auditlog.ActionBookDelete)
	if row.Details["deleteFiles"] != false {
		t.Errorf("BOOK_DELETE details = %v, want deleteFiles=false", row.Details)
	}
	if rows := s.auditRows(auditlog.ActionBookFileDelete); len(rows) != 0 {
		t.Errorf("a soft delete wrote %d BOOK_FILE_DELETE rows", len(rows))
	}
}

// TestDeleteArchiveReadOnlyPrecedence (A4, FR-039): with READ_ONLY_STORAGE the
// 422 comes first, for a mixed book and for a loose-only book alike, and
// permission and visibility errors still win over both.
func TestDeleteArchiveReadOnlyPrecedence(t *testing.T) {
	e := newMixedEnv(t, true, true)
	s := e.s
	before := snapshotTree(t, s.root)

	type tc struct {
		name string
		book int64
	}
	for _, c := range []tc{{"mixed book", e.bookID}, {"loose-only book", e.plainBook}} {
		rec := s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", c.book), nil)
		if rec.Code != http.StatusUnprocessableEntity || errorCode(t, rec) != "STORAGE_READ_ONLY" {
			t.Errorf("%s: deleteFiles=true under READ_ONLY_STORAGE = %d %s, want 422 STORAGE_READ_ONLY", c.name, rec.Code, rec.Body)
		}
	}
	requireTreeUnchanged(t, "the library tree under read-only storage", before, snapshotTree(t, s.root))

	// Permission wins: a member without CAN_DELETE_BOOK gets 403, not 422/409.
	s.addMember("nodelete", map[string]bool{"CAN_DOWNLOAD": true}, e.lib)
	// Visibility wins: CAN_DELETE_BOOK without a grant on the library gets 404.
	s.addMember("outsider", map[string]bool{"CAN_DELETE_BOOK": true})
	for _, c := range []struct {
		user string
		want int
		code string
	}{
		{"nodelete", http.StatusForbidden, "FORBIDDEN"},
		{"outsider", http.StatusNotFound, "BOOK_NOT_FOUND"},
	} {
		m := *s
		m.token = s.tokenFor(c.user)
		rec := m.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", e.bookID), nil)
		if rec.Code != c.want || errorCode(t, rec) != c.code {
			t.Errorf("%s: DELETE = %d %s, want %d %s", c.user, rec.Code, rec.Body, c.want, c.code)
		}
	}
}

// TestDeleteRefusalNoWrite (SC-012, FR-039): the refusal path writes nothing
// under the library root. The tree is locked read-only, so any write (or a
// removal) fails loudly, and nothing may be newer than the start marker.
func TestDeleteRefusalNoWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permission bits; the chmod lock proves nothing as uid 0")
	}
	e := newMixedEnv(t, false, false)
	s := e.s
	if !lockLibrary(t, s.root) {
		t.Fatal("the read-only lock is not enforced for a non-root user")
	}
	before := snapshotTree(t, s.root)
	marker := time.Now()
	auditBefore := s.auditTotal()

	rec := s.do(http.MethodDelete, e.deletePath(true), nil)

	if rec.Code != http.StatusConflict || errorCode(t, rec) != "ARCHIVE_ENTRY_NOT_DELETABLE" {
		t.Errorf("DELETE ?deleteFiles=true = %d %s, want 409 ARCHIVE_ENTRY_NOT_DELETABLE (the refusal must come before any removal attempt)", rec.Code, rec.Body)
	}
	requireTreeUnchanged(t, "the locked library tree", before, snapshotTree(t, s.root))
	requireNoNewerThan(t, s.root, marker)
	if n := s.auditTotal(); n != auditBefore {
		t.Errorf("audit rows = %d, want %d", n, auditBefore)
	}
}
