package watcher

// T021 (red): watcher integration for zips (FR-034, FR-035; SC-004). Each
// mechanism is its own top-level Test* with ONE live watcher/server and its
// own library (a second server in one Test* lets its River scan job be stolen
// by the first). The inotify and poll variants run the same lifecycle:
//
//	modify  -> only that archive is rescanned; unchanged entries keep their ids
//	partial -> a truncated copy is UNREADABLE and changes nothing (no settle
//	           delay: the next debounce or poll picks up the finished copy)
//	rename  -> a watched rename is MoveArchive: file ids and book ids are kept
//	delete  -> the zip's present entries go missing, nothing else is touched
//
// Fixtures are synthetic (archivetest.Build over generated EPUBs). The poll
// variant drives the real PollBackend with a fake clock (pollFakeClock): two
// ticks make a change stable (A21), the debouncer then settles in the tightened
// test timings.

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// newZipITEnv is newITEnv with an archive-capable Scanner (Archives store and
// Opener) wired BEFORE the River service starts, so the workers never see a
// half-built scanner.
func newZipITEnv(t *testing.T) *itEnv {
	t.Helper()
	pool := postgres.TestPool(t) // skips when TEST_DATABASE_URL is unset
	ctx := context.Background()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := pathx.New(root, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	e := &itEnv{t: t, pool: pool, root: root, res: res,
		libs: postgres.NewLibraryStore(pool), books: postgres.NewBookStore(pool),
		events: &itEvents{}, health: &itHealth{}, suppress: NewSuppressor()}
	tmp := t.TempDir()
	e.sc = &scanner.Scanner{Paths: res, Books: e.books,
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}), Events: e.events,
		Archives: e.libs,
		Opener:   &archive.Opener{Paths: res, TempDir: tmp, Limits: archive.DefaultLimits()},
		TempDir:  tmp}

	e.lock = NewLibraryLock(pool)
	e.gate = NewEventGate(e.lock)

	var mgrMu sync.Mutex
	var mgrRef *Manager
	onScanOK := func(id int64) {
		mgrMu.Lock()
		m := mgrRef
		mgrMu.Unlock()
		if m != nil {
			_ = m.FullScanSucceeded(id)
		}
	}
	svc, err := jobs.New(jobs.Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool), Scanner: e.sc, Libraries: e.libs, Books: e.books,
		RegisterWorkers: func(w *river.Workers, d jobs.Deps) error {
			return jobs.RegisterWorkersWithLock(w, d, e.lock, jobs.WithScanSucceeded(onScanOK))
		},
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("jobs Start: %v", err)
	}
	e.svc = svc

	mgr, err := e.itManager(itOpts{}, jobs.NewSyncSubmitter(pool, svc.Client()))
	if err != nil {
		t.Fatal(err)
	}
	e.mgr = mgr
	mgrMu.Lock()
	mgrRef = mgr
	mgrMu.Unlock()
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		mgr.Stop()
		_ = svc.Shutdown(sctx)
	})
	return e
}

// zipLibrary creates a watched library over sub with scanArchives on.
func zipLibrary(e *itEnv, name, sub string, mode domain.WatchMode) *domain.Library {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Join(e.root, sub), 0o755); err != nil {
		e.t.Fatal(err)
	}
	on := true
	iv := int32(60)
	id, err := e.libs.Create(context.Background(), postgres.CreateLibraryParams{
		Name: name, Paths: []string{sub}, OrganizationMode: domain.ModeAutoDetect,
		AllowedFormats: []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF, domain.FileTypeCBX},
		FormatPriority: []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF},
		Watch:          true, WatchMode: &mode, PollIntervalSeconds: &iv, ScanArchives: &on,
	})
	if err != nil {
		e.t.Fatalf("create library: %v", err)
	}
	lib, err := e.libs.ByID(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return lib
}

// zipOf builds a synthetic zip of generated EPUBs (name -> title).
func zipOf(entries ...[2]string) []byte {
	specs := make([]archivetest.Spec, 0, len(entries))
	for _, en := range entries {
		specs = append(specs, archivetest.Spec{Name: en[0], Body: itEpub(en[1], "A. Author", 0), Method: archivetest.Deflate})
	}
	return archivetest.Build(specs...)
}

// zipPut writes a zip with a distinct, ever-increasing mtime so size-equal
// rewrites are still seen as changes (whole seconds, as the index stores).
func zipPut(t *testing.T, path string, data []byte, mtime time.Time) {
	t.Helper()
	itWrite(t, path, data)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

type zipFileRow struct {
	fileID, bookID int64
	missing        bool
}

// entriesOf returns the entry rows of one zip in a library, by entry name.
func (e *itEnv) entriesOf(libID int64, zipSub string) map[string]zipFileRow {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(),
		`SELECT bf.archive_entry, bf.id, bf.book_id, bf.missing
		   FROM book_files bf JOIN books b ON b.id = bf.book_id
		  WHERE b.library_id = $1 AND bf.file_sub_path = $2 AND bf.archive_entry IS NOT NULL`, libID, zipSub)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]zipFileRow{}
	for rows.Next() {
		var name string
		var r zipFileRow
		if err := rows.Scan(&name, &r.fileID, &r.bookID, &r.missing); err != nil {
			e.t.Fatal(err)
		}
		out[name] = r
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *itEnv) presentEntries(libID int64, zipSub string) int {
	n := 0
	for _, r := range e.entriesOf(libID, zipSub) {
		if !r.missing {
			n++
		}
	}
	return n
}

// archiveRow returns the library_archives status and last_scanned_at of a zip.
func (e *itEnv) archiveRow(libID int64, zipSub string) (status string, scanned time.Time, ok bool) {
	e.t.Helper()
	err := e.pool.QueryRow(context.Background(),
		`SELECT status, last_scanned_at FROM library_archives WHERE library_id = $1 AND sub_path = $2`,
		libID, zipSub).Scan(&status, &scanned)
	return status, scanned, err == nil
}

// zipLifecycle runs the shared scenario. poll selects the mechanism.
func zipLifecycle(t *testing.T, poll bool) {
	e := newZipITEnv(t)
	mode, name, sub := domain.WatchModeAuto, "ZipInotify", "zlin"
	var clock *pollFakeClock
	if poll {
		mode, name, sub = domain.WatchModePoll, "ZipPoll", "zlpo"
		clock = newPollFakeClock()
		base := NewPollFactory(e.res, func(ctx context.Context, id int64) (PollSnapshot, error) {
			c, err := e.libs.OpenWatchSnapshot(ctx, id)
			if err != nil {
				return nil, err
			}
			return c, nil
		}, func(err error) { t.Logf("poll error: %v", err) })
		e.mgr.cfg.NewPoll = func(l domain.Library, iv time.Duration) (Backend, error) {
			be, err := base(l, iv)
			if err != nil {
				return nil, err
			}
			be.(*PollBackend).cfg.Clock = clock // set before Start: no race
			return be, nil
		}
	}
	lib := zipLibrary(e, name, sub, mode)

	shelf := sub + "/box/shelf.zip"
	renamed := sub + "/box/shelf-renamed.zip"
	other := sub + "/box/other.zip"
	fresh := sub + "/box/fresh.zip"
	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	zipPut(t, filepath.Join(e.root, shelf), zipOf([2]string{"A.epub", "Alpha"}, [2]string{"B.epub", "Bravo"}), base)
	zipPut(t, filepath.Join(e.root, other), zipOf([2]string{"C.epub", "Charlie"}, [2]string{"D.epub", "Delta"}), base)
	itWrite(t, filepath.Join(e.root, sub, "loose", "L.epub"), itEpub("Loose Lima", "A. Author", 0))
	e.scanNow(lib)

	seed := e.entriesOf(lib.ID, shelf)
	if len(seed) != 2 || e.presentEntries(lib.ID, other) != 2 {
		t.Fatalf("seed scan: shelf entries %d, other entries %d; want 2 and 2 (T016)", len(seed), e.presentEntries(lib.ID, other))
	}
	_, otherScanned, ok := e.archiveRow(lib.ID, other)
	if !ok {
		t.Fatal("seed scan wrote no library_archives row for other.zip")
	}
	otherSeed := e.entriesOf(lib.ID, other)
	books0 := e.visibleBooks(lib.ID)
	if books0 != 5 {
		t.Fatalf("seed scan: %d visible books, want 5 (4 entries + 1 loose)", books0)
	}

	e.startWatch(lib)
	// changed lets a step make a change visible to the mechanism under test:
	// inotify reports it by itself, poll needs two ticks to call it stable
	// (A21; the first tick also finishes priming).
	changed := func() {
		if poll {
			clock.tick(t)
			clock.tick(t)
		}
	}
	if poll {
		clock.tick(t) // priming poll finished, index and disk agree
	}

	// Only that archive is rescanned, and the rest of the library is untouched.
	untouched := func(what string) {
		t.Helper()
		if _, got, ok := e.archiveRow(lib.ID, other); !ok || !got.Equal(otherScanned) {
			t.Fatalf("%s: other.zip was rescanned or lost (last_scanned_at %v -> %v)", what, otherScanned, got)
		}
		for en, r := range otherSeed {
			if cur := e.entriesOf(lib.ID, other)[en]; cur != r {
				t.Fatalf("%s: other.zip entry %s changed %+v -> %+v", what, en, r, cur)
			}
		}
		if h := e.mgr.Health(lib.ID); !h.Reachable || h.FallbackReason == ReasonMassDisappearance {
			t.Fatalf("%s: library health %+v, want reachable", what, h)
		}
	}

	// --- modify: B changes, E is added; A is unchanged.
	zipPut(t, filepath.Join(e.root, shelf),
		zipOf([2]string{"A.epub", "Alpha"}, [2]string{"B.epub", "Bravo Revised"}, [2]string{"E.epub", "Echo"}), base.Add(10*time.Second))
	changed()
	itEventually(t, 15*time.Second, "the modified zip to gain its new entry", func() bool {
		return e.presentEntries(lib.ID, shelf) == 3
	})
	mod := e.entriesOf(lib.ID, shelf)
	for _, en := range []string{"A.epub", "B.epub"} {
		if mod[en].fileID != seed[en].fileID || mod[en].bookID != seed[en].bookID {
			t.Fatalf("modify: entry %s changed identity %+v -> %+v", en, seed[en], mod[en])
		}
	}
	untouched("after modify")

	// --- partial copy: unreadable, changes nothing, then the finished copy.
	full := zipOf([2]string{"F.epub", "Foxtrot"}, [2]string{"G.epub", "Golf"})
	zipPut(t, filepath.Join(e.root, fresh), full[:len(full)/2], base.Add(20*time.Second))
	changed()
	itEventually(t, 15*time.Second, "the truncated zip to be recorded UNREADABLE", func() bool {
		st, _, ok := e.archiveRow(lib.ID, fresh)
		return ok && st == "UNREADABLE"
	})
	if n := len(e.entriesOf(lib.ID, fresh)); n != 0 {
		t.Fatalf("partial copy produced %d entry rows, want 0", n)
	}
	if got := e.visibleBooks(lib.ID); got != books0+1 {
		t.Fatalf("partial copy: %d visible books, want %d (the 3rd entry of shelf.zip only)", got, books0+1)
	}
	untouched("after the partial copy")

	zipPut(t, filepath.Join(e.root, fresh), full, base.Add(30*time.Second))
	changed()
	itEventually(t, 15*time.Second, "the finished copy to be indexed", func() bool {
		st, _, ok := e.archiveRow(lib.ID, fresh)
		return ok && st == "OK" && e.presentEntries(lib.ID, fresh) == 2
	})
	untouched("after the finished copy")

	// --- watched rename: MoveArchive keeps file ids and book ids.
	books1 := e.visibleBooks(lib.ID)
	before := e.entriesOf(lib.ID, shelf)
	if err := os.Rename(filepath.Join(e.root, shelf), filepath.Join(e.root, renamed)); err != nil {
		t.Fatal(err)
	}
	changed()
	itEventually(t, 15*time.Second, "the renamed zip's entries to move", func() bool {
		return len(e.entriesOf(lib.ID, renamed)) == 3 && len(e.entriesOf(lib.ID, shelf)) == 0
	})
	after := e.entriesOf(lib.ID, renamed)
	for en, r := range before {
		if got := after[en]; got.fileID != r.fileID || got.bookID != r.bookID || got.missing {
			t.Fatalf("rename: entry %s %+v -> %+v, want ids kept and present (SC-004, FR-035)", en, r, got)
		}
	}
	if _, _, ok := e.archiveRow(lib.ID, shelf); ok {
		t.Fatal("rename: the old library_archives row is still there")
	}
	if st, _, ok := e.archiveRow(lib.ID, renamed); !ok || st != "OK" {
		t.Fatalf("rename: new archive row ok=%v status=%q", ok, st)
	}
	if got := e.visibleBooks(lib.ID); got != books1 {
		t.Fatalf("rename: %d visible books, want %d (no duplicate, no loss)", got, books1)
	}
	untouched("after the rename")

	// --- delete: its present entries go missing; the guard does not latch.
	if err := os.Remove(filepath.Join(e.root, renamed)); err != nil {
		t.Fatal(err)
	}
	changed()
	// The scanner marks the entries missing in apply and deletes the archive
	// row in a later write of the same sync, so wait for both: checking the row
	// right after the entries flip races that second write.
	itEventually(t, 15*time.Second, "the deleted zip's entries to go missing and its archive row to be deleted", func() bool {
		_, _, rowLeft := e.archiveRow(lib.ID, renamed)
		return len(e.entriesOf(lib.ID, renamed)) > 0 && e.presentEntries(lib.ID, renamed) == 0 && !rowLeft
	})
	if got := e.presentEntries(lib.ID, fresh); got != 2 {
		t.Fatalf("delete: fresh.zip has %d present entries, want 2", got)
	}
	untouched("after the delete")
}

func TestWatcherZipLifecycleInotify(t *testing.T) { zipLifecycle(t, false) }

func TestWatcherZipLifecyclePoll(t *testing.T) { zipLifecycle(t, true) }
