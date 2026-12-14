package api_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// T040 (SC-012, FR-039, NFR-007): every zip-archive feature works with
// READ_ONLY_STORAGE=true and nothing under the library root is written. The
// library is chmod-locked as T014 does (skipped as root), and a before/after
// snapshot proves nothing changed. Own top-level test, one live server.

const safeLoose = "Safe Loose.epub"

// safeModeReconcile runs the watcher's single-archive reconcile (what a
// debounced fsnotify event for subPath ends in) against the server's DB.
func safeModeReconcile(t *testing.T, s *server, lib int64, subPath string) {
	t.Helper()
	resolver, err := pathx.New(s.root, s.root, true)
	if err != nil {
		t.Fatal(err)
	}
	covers, err := cover.New(s.data)
	if err != nil {
		t.Fatal(err)
	}
	libs := postgres.NewLibraryStore(s.pool)
	sc := &scanner.Scanner{
		Paths:      resolver,
		Books:      postgres.NewBookStore(s.pool),
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}),
		Covers:     covers,
		Archives:   libs,
		Opener: &archive.Opener{
			Paths: resolver, TempDir: filepath.Join(s.data, "tmp"), Limits: archive.DefaultLimits(),
		},
		TempDir: filepath.Join(s.data, "tmp"),
	}
	lb, err := libs.ByID(context.Background(), lib)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := sc.ReconcileChanges(ctx, lb, []scanner.FileChange{{Kind: scanner.ChangeModified, SubPath: subPath}}); err != nil {
		t.Fatalf("ReconcileChanges(%s): %v", subPath, err)
	}
}

func TestArchiveSafeMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permission bits; the chmod lock proves nothing as uid 0")
	}
	s := newServerStorage(t, true, nil, nil, nil, nil).asAdmin()
	specs, fx := auditFixtures(t)
	writeArchiveZips(t, s.root, specs)
	writeEPUB(t, s.root, safeLoose, "Safe Loose")
	lib := s.createArchiveLibrary("Safe Mode Zips")

	o := &opdsServer{server: s, gate: s.opdsGate()}
	authz := login("admin")

	if !lockLibrary(t, s.root) {
		t.Fatal("the read-only lock is not enforced for a non-root user")
	}
	before := snapshotTree(t, s.root)

	// Scan with scanArchives under READ_ONLY_STORAGE.
	if task := s.scan(lib); task["status"] != "COMPLETED" {
		t.Fatalf("scan under READ_ONLY_STORAGE ended %v, want COMPLETED: %v", task["status"], task)
	}
	rows := s.requireEntryRows(fx)
	loose := s.looseRow(safeLoose)

	// Stored and deflated downloads, full and Range, REST and OPDS.
	for _, c := range []struct {
		zip, entry string
		kind       downloadKind
	}{
		{"stored.zip", "alpha.epub", dlRESTFull},
		{"stored.zip", "beta.epub", dlRESTRange},
		{"deflated.zip", "gamma.epub", dlRESTFull},
		{"deflated.zip", "delta.epub", dlRESTRange},
		{"stored.zip", "alpha.epub", dlOPDSFull},
		{"stored.zip", "beta.epub", dlOPDSRange},
		{"deflated.zip", "gamma.epub", dlOPDSFull},
		{"deflated.zip", "delta.epub", dlOPDSRange},
	} {
		var body []byte
		for _, f := range fx {
			if f.Zip == c.zip && f.Entry == c.entry {
				body = f.Body
			}
		}
		if err := o.fetchEntry(c.kind, rows[c.zip+"!"+c.entry], body, authz); err != nil {
			t.Errorf("download %s!%s: %v", c.zip, c.entry, err)
		}
	}

	// Health works and reports the archives.
	var h struct {
		Archives dto.ArchiveHealth `json:"archives"`
	}
	s.decode(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d/health", lib), nil), http.StatusOK), &h)
	if h.Archives.Count != 3 || h.Archives.Unreadable != 0 {
		t.Errorf("health archives block = %+v, want 3 archives, 0 unreadable", h.Archives)
	}
	s.expect(s.do(http.MethodGet, "/api/v1/healthcheck", nil), http.StatusOK)

	// Delete order: any deleteFiles=true is 422 first, loose or zipped book.
	for _, c := range []struct {
		name string
		book int64
	}{
		{"zipped book", rows["stored.zip!alpha.epub"].BookID},
		{"loose book", loose.BookID},
	} {
		rec := s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", c.book), nil)
		if rec.Code != http.StatusUnprocessableEntity || errorCode(t, rec) != "STORAGE_READ_ONLY" {
			t.Errorf("%s: deleteFiles=true under READ_ONLY_STORAGE = %d %s, want 422 STORAGE_READ_ONLY", c.name, rec.Code, rec.Body)
		}
	}
	requireTreeUnchanged(t, "the library after scan, downloads, health and refused deletes", before, snapshotTree(t, s.root))

	// Re-extract: the harness unlocks only to replace stored.zip (the user
	// swapping a file), relocks, then ReconcileChanges re-reads it.
	replaced := archivetest.Build(
		archivetest.Spec{Name: "alpha.epub", Body: fx[0].Body},
		archivetest.Spec{Name: "omega.epub", Body: syntheticEPUB(t, "Safe Omega")},
	)
	zipPath := filepath.Join(s.root, "stored.zip")
	if err := os.Chmod(s.root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(zipPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, replaced, 0o644); err != nil {
		t.Fatal(err)
	}
	if !lockLibrary(t, s.root) {
		t.Fatal("the read-only lock could not be re-applied")
	}
	before = snapshotTree(t, s.root)

	safeModeReconcile(t, s, lib, "stored.zip")
	var omega bool
	for _, r := range s.archiveEntryRows() {
		if r.Zip == "stored.zip" && r.Entry == "omega.epub" {
			omega = true
		}
	}
	if !omega {
		t.Error("re-extract did not index omega.epub from the replaced stored.zip")
	}
	// A single-archive reconcile of an unchanged zip is a no-op that also works.
	safeModeReconcile(t, s, lib, "deflated.zip")

	s.decode(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d/health", lib), nil), http.StatusOK), &h)
	if h.Archives.Count != 3 {
		t.Errorf("health archives count after reconcile = %d, want 3", h.Archives.Count)
	}
	requireTreeUnchanged(t, "the library after the single-archive reconciles", before, snapshotTree(t, s.root))
	requireEmptyDir(t, filepath.Join(s.data, "tmp"))
}
