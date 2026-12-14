package api_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Red in T014, green in T015 (scan wiring), T016 (scan and reconcile) and T019
// (download). Each audit is its own top-level test with one live server: a
// second fixture in one Test* lets its River scan job be stolen by the first.

// TestNoPersistedExtraction (SC-002, NFR-001, FR-011): after a scan of stored
// and deflated zips and 100 downloads (full and Range, REST and OPDS), the
// only new bytes on disk are cover JPEGs under DATA_DIR/covers; DATA_DIR/tmp
// is empty; every zip is byte- and mtime-identical; nothing under the library
// root is newer than the start marker.
func TestNoPersistedExtraction(t *testing.T) {
	s := newServer(t).asAdmin()
	specs, fx := auditFixtures(t)
	zips := writeArchiveZips(t, s.root, specs)
	lib := s.createArchiveLibrary("Audit Zips")

	o := &opdsServer{server: s, gate: s.opdsGate()}
	authz := login("admin")

	// The marker postdates the fixtures; the sleep clears coarse filesystem
	// timestamps.
	time.Sleep(50 * time.Millisecond)
	marker := time.Now()
	libBefore := snapshotTree(t, s.root)
	dataBefore := snapshotTree(t, s.data)

	if task := s.scan(lib); task["status"] != "COMPLETED" {
		t.Fatalf("scan ended %v, want COMPLETED: %v", task["status"], task)
	}
	rows := s.requireEntryRows(fx)
	bodies := map[string][]byte{}
	for _, f := range fx {
		bodies[f.Zip+"!"+f.Entry] = f.Body
	}

	const downloads = 100
	for i := range downloads {
		f := fx[i%len(fx)]
		key := f.Zip + "!" + f.Entry
		if err := o.fetchEntry(downloadKind(i%int(dlKinds)), rows[key], bodies[key], authz); err != nil {
			t.Fatalf("download %d: %v", i, err)
		}
	}

	// Library root: zips byte- and mtime-identical, nothing added, nothing newer.
	for rel, data := range zips {
		got, err := os.ReadFile(filepath.Join(s.root, rel))
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s was modified (err=%v)", rel, err)
		}
	}
	requireTreeUnchanged(t, "the library root", libBefore, snapshotTree(t, s.root))
	requireNoNewerThan(t, s.root, marker)

	// DATA_DIR: only cover JPEGs are new; tmp is empty; no entry bytes anywhere.
	dataAfter := snapshotTree(t, s.data)
	added, removed, changed := treeDiff(dataBefore, dataAfter)
	covers := 0
	for _, p := range added {
		if p == "tmp" { // the spill directory itself; its emptiness is asserted below
			continue
		}
		if !strings.HasPrefix(p, "covers"+string(filepath.Separator)) {
			t.Errorf("new path under DATA_DIR outside covers: %s", p)
			continue
		}
		if e := dataAfter[p]; e.Mode.IsRegular() {
			// Covers are stored exactly as embedded (cover.Store.Put never
			// re-encodes), and the synthetic EPUBs embed a PNG: accept both.
			if !bytes.HasPrefix([]byte(e.Bytes), []byte{0xFF, 0xD8, 0xFF}) &&
				!bytes.HasPrefix([]byte(e.Bytes), []byte("\x89PNG\r\n\x1a\n")) {
				t.Errorf("new file %s under DATA_DIR/covers is not a JPEG or PNG image", p)
			}
			covers++
		}
	}
	// The covers directory exists before the scan (cover.New creates it), so
	// adding cover files bumps its own mtime: that is not a changed path.
	changed = slices.DeleteFunc(changed, func(p string) bool { return p == "covers" })
	if len(removed)+len(changed) > 0 {
		t.Errorf("DATA_DIR paths removed=%v changed=%v", removed, changed)
	}
	if covers == 0 {
		t.Error("no cover JPEG was stored under DATA_DIR/covers for the scanned entries")
	}
	requireEmptyDir(t, filepath.Join(s.data, "tmp"))
	requireNoMarker(t, "DATA_DIR", s.data)
}

// TestNoWriteUnderLibrary (SC-012, NFR-007, FR-039): READ_ONLY_STORAGE=true
// and the library tree chmod -R a-w, while scan, re-extract (ReconcileChanges
// on a replaced zip), stored and deflated download and an OPDS download run.
// Nothing under the library may change, and with the write bits gone any
// write-flag open of a library file fails loudly. The static counterpart is
// internal/archive TestNoWriteFlagOpens.
func TestNoWriteUnderLibrary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permission bits; the chmod lock proves nothing as uid 0")
	}
	s := newServerStorage(t, true, nil, nil, nil, nil).asAdmin()
	specs, fx := auditFixtures(t)
	writeArchiveZips(t, s.root, specs)
	lib := s.createArchiveLibrary("Audit Zips Read Only")

	o := &opdsServer{server: s, gate: s.opdsGate()}
	authz := login("admin")

	if !lockLibrary(t, s.root) {
		t.Fatal("the read-only lock is not enforced for a non-root user")
	}
	before := snapshotTree(t, s.root)

	if task := s.scan(lib); task["status"] != "COMPLETED" {
		t.Fatalf("scan under a read-only library ended %v, want COMPLETED: %v", task["status"], task)
	}
	rows := s.requireEntryRows(fx)

	// One stored and one deflated entry through REST, plus OPDS, full and Range.
	pick := func(zip, entry string) (archiveEntryFixture, archiveEntryRow) {
		for _, f := range fx {
			if f.Zip == zip && f.Entry == entry {
				return f, rows[zip+"!"+entry]
			}
		}
		t.Fatalf("no fixture %s!%s", zip, entry)
		return archiveEntryFixture{}, archiveEntryRow{}
	}
	for _, c := range []struct {
		zip, entry string
		kind       downloadKind
	}{
		{"stored.zip", "alpha.epub", dlRESTFull},
		{"stored.zip", "beta.epub", dlRESTRange},
		{"deflated.zip", "gamma.epub", dlRESTFull},
		{"deflated.zip", "delta.epub", dlRESTRange},
		{"stored.zip", "alpha.epub", dlOPDSFull},
		{"deflated.zip", "gamma.epub", dlOPDSFull},
	} {
		f, row := pick(c.zip, c.entry)
		if err := o.fetchEntry(c.kind, row, f.Body, authz); err != nil {
			t.Errorf("download: %v", err)
		}
	}
	requireTreeUnchanged(t, "the library after scan and downloads", before, snapshotTree(t, s.root))

	// Re-extract: the harness unlocks the tree only to replace stored.zip
	// (the user swapping a file), relocks, then ReconcileChanges re-reads it.
	replaced := archivetest.Build(
		archivetest.Spec{Name: "alpha.epub", Body: fx[0].Body},
		archivetest.Spec{Name: "omega.epub", Body: syntheticEPUB(t, "Audit Omega")},
	)
	dir := s.root
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(dir, "stored.zip")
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
	if _, err := sc.ReconcileChanges(ctx, lb, []scanner.FileChange{{Kind: scanner.ChangeModified, SubPath: "stored.zip"}}); err != nil {
		t.Fatalf("ReconcileChanges on the replaced zip: %v", err)
	}
	var omega bool
	for _, r := range s.archiveEntryRows() {
		if r.Zip == "stored.zip" && r.Entry == "omega.epub" {
			omega = true
		}
	}
	if !omega {
		t.Error("re-extract did not index omega.epub from the replaced stored.zip")
	}
	requireTreeUnchanged(t, "the library after re-extract", before, snapshotTree(t, s.root))
	requireEmptyDir(t, filepath.Join(s.data, "tmp"))
}
