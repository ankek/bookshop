package watcher_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// Mass-disappearance guard tests (T038, NFR-03: tests first). They run
// against real PostgreSQL and a real scanned temp library; the guard is the
// unit under test, store changes are observed in the database.

type fixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	books   *postgres.BookStore
	scanner *scanner.Scanner
	lib     *domain.Library
	libDir  string // absolute library folder
	files   []string
	guard   *watcher.Guard

	mu     sync.Mutex
	health []watcher.Health
}

// newFixture scans a library of n one-file books.
func newFixture(t *testing.T, n int) *fixture {
	t.Helper()
	pool := postgres.TestPool(t)

	base := t.TempDir()
	root := filepath.Join(base, "library")
	imp := filepath.Join(base, "import")
	libDir := filepath.Join(root, "books")
	for _, d := range []string{libDir, imp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := pathx.New(root, imp, false)
	if err != nil {
		t.Fatal(err)
	}

	libs := postgres.NewLibraryStore(pool)
	id, err := libs.Create(context.Background(), postgres.CreateLibraryParams{
		Name:             "Fiction",
		Paths:            []string{"books"},
		OrganizationMode: domain.ModeAutoDetect,
		AllowedFormats:   []domain.FileType{domain.FileTypePDF},
		FormatPriority:   []domain.FileType{domain.FileTypePDF},
		Watch:            true,
	})
	if err != nil {
		t.Fatal(err)
	}
	lib, err := libs.ByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}

	f := &fixture{t: t, pool: pool, books: postgres.NewBookStore(pool), lib: lib, libDir: libDir}
	f.scanner = &scanner.Scanner{
		Paths: resolver, Books: f.books,
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}),
	}
	for i := range n {
		name := fmt.Sprintf("book-%03d.pdf", i)
		if err := os.WriteFile(filepath.Join(libDir, name), []byte("%PDF-1.4 fake "+name), 0o644); err != nil {
			t.Fatal(err)
		}
		f.files = append(f.files, name)
	}
	f.fullScan()
	if got := f.visibleBooks(); got != n {
		t.Fatalf("seed: %d visible books after scan, want %d", got, n)
	}

	f.guard = watcher.NewGuard(func(_ int64, h watcher.Health) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.health = append(f.health, h)
	})
	return f
}

func (f *fixture) fullScan() {
	f.t.Helper()
	if _, err := f.scanner.Scan(context.Background(), f.lib, nil); err != nil {
		f.t.Fatalf("full scan: %v", err)
	}
}

func (f *fixture) visibleBooks() int {
	f.t.Helper()
	var n int
	err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM books WHERE library_id=$1 AND NOT deleted`, f.lib.ID).Scan(&n)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *fixture) missingFiles() int {
	f.t.Helper()
	var n int
	err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM book_files bf JOIN books b ON b.id=bf.book_id
		  WHERE b.library_id=$1 AND bf.missing`, f.lib.ID).Scan(&n)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

// deleteFiles removes the first n seeded files that are still on disk and
// returns the matching Deleted changes (as the debouncer would deliver them).
func (f *fixture) deleteFiles(from, n int) []watcher.Change {
	f.t.Helper()
	var changes []watcher.Change
	for _, name := range f.files[from : from+n] {
		if err := os.Remove(filepath.Join(f.libDir, name)); err != nil {
			f.t.Fatal(err)
		}
		changes = append(changes, watcher.Change{Kind: watcher.ChangeDeleted, Path: "books/" + name})
	}
	return changes
}

func (f *fixture) window(known int, changes []watcher.Change) watcher.Window {
	return watcher.Window{
		LibraryID:  f.lib.ID,
		Roots:      []string{f.libDir},
		KnownFiles: known,
		Changes:    changes,
	}
}

// evaluate runs the guard and, only when it says Apply, reconciles deletions
// the way ReconcileChanges will (vanished file -> missing; book with no
// files -> hidden). It fails the test on any guard error, so a stub shows up
// as "watcher: not implemented".
func (f *fixture) evaluate(w watcher.Window) watcher.Decision {
	f.t.Helper()
	d, err := f.guard.Evaluate(w)
	if err != nil {
		f.t.Fatalf("guard.Evaluate: %v", err)
	}
	if d.Apply {
		f.reconcileDeletions(w.Changes)
	}
	return d
}

func (f *fixture) reconcileDeletions(changes []watcher.Change) {
	f.t.Helper()
	ctx := context.Background()
	existing, err := f.books.ExistingFiles(ctx, f.lib.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	var ids []int64
	for _, c := range changes {
		if c.Kind != watcher.ChangeDeleted {
			continue
		}
		if ef, ok := existing[domain.FileKey{SubPath: c.Path}]; ok {
			ids = append(ids, ef.FileID)
		}
	}
	if err := f.books.MarkFilesMissing(ctx, ids); err != nil {
		f.t.Fatal(err)
	}
	orphans, err := f.books.BooksWithoutFiles(ctx, f.lib.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, _, err := f.books.SoftDeleteBooks(ctx, orphans); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) lastSinkHealth() (watcher.Health, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.health) == 0 {
		return watcher.Health{}, false
	}
	return f.health[len(f.health)-1], true
}

// requireUntouched asserts the index is exactly as seeded.
func (f *fixture) requireUntouched(total int) {
	f.t.Helper()
	if got := f.visibleBooks(); got != total {
		f.t.Errorf("visible books = %d, want %d (guard must apply nothing)", got, total)
	}
	if got := f.missingFiles(); got != 0 {
		f.t.Errorf("missing files = %d, want 0 (guard must apply nothing)", got)
	}
}

func requireMass(t *testing.T, d watcher.Decision) {
	t.Helper()
	if d.Apply {
		t.Error("Decision.Apply = true, want false (mass disappearance)")
	}
	if d.Reason != watcher.ReasonMassDisappearance {
		t.Errorf("Decision.Reason = %q, want %q", d.Reason, watcher.ReasonMassDisappearance)
	}
	if d.Health.Reachable || d.Health.FallbackReason != watcher.ReasonMassDisappearance {
		t.Errorf("Decision.Health = %+v, want reachable:false MASS_DISAPPEARANCE", d.Health)
	}
}

func TestGuardMassDeleteIsDropped(t *testing.T) {
	f := newFixture(t, 200)
	changes := f.deleteFiles(0, 60) // 30% and 60 >= 50

	d := f.evaluate(f.window(200, changes))

	requireMass(t, d)
	if d.Dropped != 60 {
		t.Errorf("Dropped = %d, want 60", d.Dropped)
	}
	f.requireUntouched(200)
	if h := f.guard.Health(f.lib.ID); h.Reachable || h.FallbackReason != watcher.ReasonMassDisappearance {
		t.Errorf("Health = %+v, want reachable:false MASS_DISAPPEARANCE", h)
	}
	if h, ok := f.lastSinkHealth(); !ok || h.Reachable || h.FallbackReason != watcher.ReasonMassDisappearance {
		t.Errorf("health sink last = %+v (seen=%v), want reachable:false MASS_DISAPPEARANCE", h, ok)
	}
}

func TestGuardRemovedRootIsDropped(t *testing.T) {
	f := newFixture(t, 200)
	if err := os.RemoveAll(f.libDir); err != nil {
		t.Fatal(err)
	}

	// An unmount typically surfaces as a single event (or none); the root
	// check must not depend on the change count.
	d := f.evaluate(f.window(200, []watcher.Change{{Kind: watcher.ChangeDeleted, Path: "books/" + f.files[0]}}))

	requireMass(t, d)
	f.requireUntouched(200)
	if h := f.guard.Health(f.lib.ID); h.Reachable {
		t.Errorf("Health.Reachable = true after root removal, want false")
	}
}

func TestGuardUnreadableRootIsDropped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	f := newFixture(t, 200)
	if err := os.Chmod(f.libDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.libDir, 0o755) })

	d := f.evaluate(f.window(200, nil))

	requireMass(t, d)
	f.requireUntouched(200)
}

func TestGuardSmallDeleteIsApplied(t *testing.T) {
	f := newFixture(t, 200)
	changes := f.deleteFiles(0, 10) // 5%

	d := f.evaluate(f.window(200, changes))

	if !d.Apply || d.Reason != watcher.ReasonNone || d.Dropped != 0 {
		t.Errorf("Decision = %+v, want Apply with no reason and nothing dropped", d)
	}
	if got := f.visibleBooks(); got != 190 {
		t.Errorf("visible books = %d, want 190", got)
	}
	if got := f.missingFiles(); got != 10 {
		t.Errorf("missing files = %d, want 10", got)
	}
	if h := f.guard.Health(f.lib.ID); !h.Reachable || h.FallbackReason != watcher.ReasonNone {
		t.Errorf("Health = %+v, want reachable:true, no reason", h)
	}
}

// 25% or more of the library but fewer than 50 files is a reorganization, not
// a disappearance (spec edge case).
func TestGuardQuarterBelowFiftyFilesIsNotMass(t *testing.T) {
	f := newFixture(t, 120)
	changes := f.deleteFiles(0, 40) // 33% but only 40 files

	d := f.evaluate(f.window(120, changes))

	if !d.Apply || d.Reason != watcher.ReasonNone {
		t.Errorf("Decision = %+v, want Apply (33%% but < 50 files)", d)
	}
	if got := f.visibleBooks(); got != 80 {
		t.Errorf("visible books = %d, want 80", got)
	}
}

// Fifty files that are under 25% of a large library is not a mass
// disappearance either: both conditions must hold.
func TestGuardFiftyFilesBelowQuarterIsNotMass(t *testing.T) {
	f := newFixture(t, 220)
	changes := f.deleteFiles(0, 50) // 22.7% and 50 files

	d := f.evaluate(f.window(220, changes))

	if !d.Apply {
		t.Errorf("Decision = %+v, want Apply (50 files but < 25%%)", d)
	}
	if got := f.visibleBooks(); got != 170 {
		t.Errorf("visible books = %d, want 170", got)
	}
}

// Boundary: exactly 25% and exactly 50 files triggers (">=" on both).
func TestGuardExactThresholdTriggers(t *testing.T) {
	f := newFixture(t, 200)
	changes := f.deleteFiles(0, 50) // exactly 25%, exactly 50

	d := f.evaluate(f.window(200, changes))

	requireMass(t, d)
	f.requireUntouched(200)
}

// The Guard stays latched, dropping even harmless windows, until a full scan
// succeeds; only then does it apply again.
func TestGuardStaysLatchedUntilFullScanSucceeds(t *testing.T) {
	f := newFixture(t, 200)
	requireMass(t, f.evaluate(f.window(200, f.deleteFiles(0, 60))))

	// A small, ordinary delete is still dropped while latched.
	d := f.evaluate(f.window(200, f.deleteFiles(60, 1)))
	if d.Apply || d.Reason != watcher.ReasonMassDisappearance || d.Dropped != 1 {
		t.Errorf("latched Decision = %+v, want dropped (1) with MASS_DISAPPEARANCE", d)
	}
	f.requireUntouched(200)

	// Even an empty window with a healthy root stays latched: the storage
	// coming back is not proof the missing files are really gone.
	d = f.evaluate(f.window(200, nil))
	if d.Apply {
		t.Errorf("empty window while latched applied: %+v", d)
	}
	if h := f.guard.Health(f.lib.ID); h.Reachable {
		t.Errorf("Health.Reachable = true while latched")
	}

	// A full scan reconciles from disk (61 files are really gone, 139 remain:
	// the scan itself is the authority) and clears the latch.
	f.fullScan()
	if err := f.guard.FullScanSucceeded(f.lib.ID); err != nil {
		t.Fatalf("FullScanSucceeded: %v", err)
	}
	if h := f.guard.Health(f.lib.ID); !h.Reachable || h.FallbackReason != watcher.ReasonNone {
		t.Errorf("Health after scan = %+v, want reachable:true, no reason", h)
	}
	if h, ok := f.lastSinkHealth(); !ok || !h.Reachable {
		t.Errorf("health sink last = %+v (seen=%v), want reachable:true", h, ok)
	}

	// Subsequent small windows apply normally.
	d = f.evaluate(f.window(139, f.deleteFiles(61, 5)))
	if !d.Apply {
		t.Errorf("Decision after unlatch = %+v, want Apply", d)
	}
}

// A different library is unaffected by another library's latch.
func TestGuardLatchIsPerLibrary(t *testing.T) {
	f := newFixture(t, 200)
	requireMass(t, f.evaluate(f.window(200, f.deleteFiles(0, 60))))

	if h := f.guard.Health(f.lib.ID + 1000); !h.Reachable {
		t.Errorf("other library Health = %+v, want reachable:true", h)
	}
}

// ---- zero-present-files rule (Constitution I; A137, review M1) ----

// rawWindow builds a window over a readable root with n Deleted changes and
// the given creations, without touching the database.
func rawWindow(t *testing.T, known, deleted, created int) watcher.Window {
	t.Helper()
	var ch []watcher.Change
	for i := range deleted {
		ch = append(ch, watcher.Change{Kind: watcher.ChangeDeleted, Path: fmt.Sprintf("old-%03d.epub", i)})
	}
	for i := range created {
		ch = append(ch, watcher.Change{Kind: watcher.ChangeCreated, Path: fmt.Sprintf("new-%03d.epub", i)})
	}
	return watcher.Window{LibraryID: 1, Roots: []string{t.TempDir()}, KnownFiles: known, Changes: ch}
}

func TestGuardZeroFilesRule(t *testing.T) {
	cases := []struct {
		name                    string
		known, deleted, created int
		wantLatch               bool
	}{
		{"10 known, 10 deleted latches", 10, 10, 0, true},
		{"10 known, 9 deleted applies", 10, 9, 0, false},
		{"1 known, 1 deleted latches", 1, 1, 0, true},
		{"0 known, 0 deleted applies", 0, 0, 0, false},
		{"0 known, some deleted applies (empty library)", 0, 3, 0, false},
		{"60 known, 60 deleted latches (both rules)", 60, 60, 0, true},
		{"10 known, 10 deleted plus creations still latches", 10, 10, 5, true},
		{"10 known, 9 deleted plus creations applies", 10, 9, 5, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := watcher.NewGuard(nil)
			d, err := g.Evaluate(rawWindow(t, tc.known, tc.deleted, tc.created))
			if err != nil {
				t.Fatal(err)
			}
			if d.Apply == tc.wantLatch {
				t.Fatalf("Apply = %v, want %v", d.Apply, !tc.wantLatch)
			}
			if tc.wantLatch {
				requireMass(t, d)
				if g.Health(1).Reachable {
					t.Error("guard not latched")
				}
			} else if !g.Health(1).Reachable {
				t.Error("guard latched unexpectedly")
			}
		})
	}
}

// Only deletions of indexed files count (A142): a probe or temp file that
// came and went is marked Unindexed by the Manager and must not trip either
// rule, least of all the zero-files rule on a library of one or two books.
func TestGuardUnindexedDeletesAreNotCounted(t *testing.T) {
	created := watcher.Change{Kind: watcher.ChangeCreated, Path: "dropped.epub"}
	stray := watcher.Change{Kind: watcher.ChangeDeleted, Path: ".bookshop-write-check-1", Unindexed: true}
	indexed := func(p string) watcher.Change { return watcher.Change{Kind: watcher.ChangeDeleted, Path: p} }
	cases := []struct {
		name      string
		known     int
		changes   []watcher.Change
		wantLatch bool
	}{
		{"1 known, drop plus stray delete applies", 1, []watcher.Change{created, stray}, false},
		{"2 known, drop plus two stray deletes applies", 2, []watcher.Change{created, stray, {Kind: watcher.ChangeDeleted, Path: ".tmp-2", Unindexed: true}}, false},
		{"1 known, stray delete alone applies", 1, []watcher.Change{stray}, false},
		{"1 known, indexed file deleted latches", 1, []watcher.Change{indexed("a.epub")}, true},
		{"1 known, indexed deleted plus stray latches", 1, []watcher.Change{indexed("a.epub"), stray}, true},
		{"2 known, one indexed deleted plus stray applies", 2, []watcher.Change{indexed("a.epub"), stray}, false},
		{"2 known, both indexed deleted plus stray latches", 2, []watcher.Change{indexed("a.epub"), indexed("b.epub"), stray}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := watcher.NewGuard(nil)
			d, err := g.Evaluate(watcher.Window{LibraryID: 1, Roots: []string{t.TempDir()}, KnownFiles: tc.known, Changes: tc.changes})
			if err != nil {
				t.Fatal(err)
			}
			if d.Apply == tc.wantLatch {
				t.Fatalf("Apply = %v, want %v", d.Apply, !tc.wantLatch)
			}
			if tc.wantLatch {
				requireMass(t, d)
			} else if !g.Health(1).Reachable {
				t.Error("guard latched unexpectedly")
			}
		})
	}
}

// Unindexed deletions do not count toward the 25% rule either.
func TestGuardUnindexedDeletesDoNotReachMassRule(t *testing.T) {
	w := rawWindow(t, 200, 60, 0)
	for i := range w.Changes {
		w.Changes[i].Unindexed = true
	}
	d, err := watcher.NewGuard(nil).Evaluate(w)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Apply {
		t.Fatalf("60 unindexed deletes of 200 known must apply, got %+v", d)
	}
}

// A directory deletion expanded (A75) to every known file leaves zero files.
func TestGuardExpandedDirectoryDeletionLatches(t *testing.T) {
	g := watcher.NewGuard(nil)
	w := rawWindow(t, 7, 0, 0)
	for i := range 7 { // what Manager.expandDeletes emits for "Shelf"
		w.Changes = append(w.Changes, watcher.Change{Kind: watcher.ChangeDeleted, Path: fmt.Sprintf("Shelf/b%d.epub", i)})
	}
	d, err := g.Evaluate(w)
	if err != nil {
		t.Fatal(err)
	}
	requireMass(t, d)
}
