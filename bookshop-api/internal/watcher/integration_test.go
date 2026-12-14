package watcher

// Watcher integration tests (T052, US3). They run the real stack the way
// cmd/bookshop wires it: PostgreSQL index, scanner, River with the scan and
// LIBRARY_SYNC workers sharing one LibraryLock, an EventGate, a Suppressor and
// a Manager over real inotify on real temp directories.
//
// Requires TEST_DATABASE_URL (scripts/test-db.sh); skipped otherwise. Debounce
// timings are tightened except in the latency test, which uses production
// defaults on purpose.
//
// cmd/bookshop's newWatchManager is unexported (package main), so its
// ManagerConfig wiring is copied here (itManager). The handler package imports
// this package, so the book-delete flow is mirrored (suppress, remove file,
// purge) rather than driven through handler.Book.

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ---------------------------------------------------------------- fixtures

// itEpub builds a valid EPUB with the given title and author. padKB of
// incompressible, stored data makes the file big enough to copy in chunks.
func itEpub(title, author string, padKB int) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string, method uint16) {
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		_, _ = w.Write([]byte(body))
	}
	add("mimetype", "application/epub+zip", zip.Store)
	add("META-INF/container.xml", `<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`, zip.Deflate)
	add("content.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
    <dc:creator>`+author+`</dc:creator>
    <dc:language>en</dc:language>
  </metadata>
  <manifest/>
</package>`, zip.Deflate)
	if padKB > 0 {
		pad := make([]byte, padKB*1024)
		_, _ = rand.New(rand.NewSource(int64(len(title)))).Read(pad)
		add("padding.bin", string(pad), zip.Store)
	}
	_ = zw.Close()
	return buf.Bytes()
}

func itWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- harness

type itEvents struct {
	mu    sync.Mutex
	added map[int64]int
}

func (e *itEvents) BooksAdded(_ context.Context, _ int64, ids ...int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.added == nil {
		e.added = map[int64]int{}
	}
	for _, id := range ids {
		e.added[id]++
	}
}
func (e *itEvents) BooksUpdated(context.Context, int64, ...int64)         {}
func (e *itEvents) BooksRemoved(context.Context, int64, ...int64)         {}
func (e *itEvents) CoverUpdated(context.Context, int64, int64, time.Time) {}

func (e *itEvents) addedCounts() map[int64]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[int64]int{}
	maps.Copy(out, e.added)
	return out
}

type itHealth struct {
	mu  sync.Mutex
	log map[int64][]LibraryHealth
}

func (h *itHealth) sink(id int64, lh LibraryHealth) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.log == nil {
		h.log = map[int64][]LibraryHealth{}
	}
	h.log[id] = append(h.log[id], lh)
}

type itOpts struct {
	readOnly bool
	// prodTiming keeps the production debounce defaults (2 s / 1 s / 2 s).
	prodTiming bool
	// newInotify overrides the inotify factory (ENOSPC injection).
	newInotify func(res *pathx.Resolver, lib domain.Library) FallbackBackend
}

type itEnv struct {
	t        *testing.T
	pool     *pgxpool.Pool
	root     string
	res      *pathx.Resolver
	libs     *postgres.LibraryStore
	books    *postgres.BookStore
	sc       *scanner.Scanner
	events   *itEvents
	svc      *jobs.RiverService
	mgr      *Manager
	lock     *LibraryLock
	gate     *EventGate
	suppress *Suppressor
	health   *itHealth
}

func newITEnv(t *testing.T, o itOpts) *itEnv {
	t.Helper()
	pool := postgres.TestPool(t) // skips when TEST_DATABASE_URL is unset
	ctx := context.Background()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := pathx.New(root, t.TempDir(), o.readOnly)
	if err != nil {
		t.Fatal(err)
	}
	e := &itEnv{t: t, pool: pool, root: root, res: res,
		libs: postgres.NewLibraryStore(pool), books: postgres.NewBookStore(pool),
		events: &itEvents{}, health: &itHealth{}, suppress: NewSuppressor()}
	e.sc = &scanner.Scanner{Paths: res, Books: e.books,
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}), Events: e.events}

	e.lock = NewLibraryLock(pool)
	e.gate = NewEventGate(e.lock)

	// The scan worker clears the Guard latch through the Manager (late-bound:
	// the Manager needs the service's client).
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

	mgr, err := e.itManager(o, jobs.NewSyncSubmitter(pool, svc.Client()))
	if err != nil {
		t.Fatal(err)
	}
	e.mgr = mgr
	mgrMu.Lock()
	mgrRef = mgr
	mgrMu.Unlock()

	// Order mirrors main's shutdown: watcher first, then jobs, then the pool.
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		mgr.Stop()
		_ = svc.Shutdown(sctx)
	})
	return e
}

// itManager is cmd/bookshop.newWatchManager with test timings and the
// injection seams. Locker stays unset (A82).
func (e *itEnv) itManager(o itOpts, submitter *jobs.SyncSubmitter) (*Manager, error) {
	res := e.res
	inotify := NewInotifyFactory(res)
	if o.newInotify != nil {
		inotify = func(lib domain.Library) FallbackBackend { return o.newInotify(res, lib) }
	}
	cfg := ManagerConfig{
		Libraries: func(ctx context.Context) ([]domain.Library, error) {
			libs, err := e.libs.All(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]domain.Library, 0, len(libs))
			for _, l := range libs {
				out = append(out, *l)
			}
			return out, nil
		},
		Roots: func(lib domain.Library) ([]string, error) {
			roots := make([]string, 0, len(lib.Paths))
			for _, p := range lib.Paths {
				abs, err := res.Resolve(pathx.RootLibrary, p.Path)
				if err != nil {
					return nil, err
				}
				roots = append(roots, abs)
			}
			return roots, nil
		},
		KnownFiles: e.libs.KnownFileCount,
		LoadKnown: func(ctx context.Context, id int64, remember func(string, int64, time.Time)) error {
			return e.libs.StreamKnownFiles(ctx, id, remember)
		},
		KnownUnder: e.libs.KnownUnder,
		KnownAmong: e.libs.KnownAmong,
		NewInotify: inotify,
		NewPoll: NewPollFactory(res, func(ctx context.Context, id int64) (PollSnapshot, error) {
			c, err := e.libs.OpenWatchSnapshot(ctx, id)
			if err != nil {
				return nil, err
			}
			return c, nil
		}, nil),
		NewDebouncer: func(domain.Library) *Debouncer {
			dc := DebouncerConfig{Stat: func(sub string) (FileStat, error) {
				abs, err := res.Resolve(pathx.RootLibrary, sub)
				if err != nil {
					return FileStat{}, err
				}
				fi, err := os.Stat(abs)
				if err != nil {
					return FileStat{}, err
				}
				return FileStat{Size: fi.Size(), ModTime: fi.ModTime()}, nil
			}}
			if !o.prodTiming {
				dc.StableFor = 400 * time.Millisecond
				dc.MinCheckGap = 100 * time.Millisecond
				dc.DeleteGrace = 400 * time.Millisecond
			}
			return NewDebouncer(dc)
		},
		Gate:       e.gate,
		Suppressor: e.suppress,
		Apply: func(ctx context.Context, libraryID int64, changes []Change) error {
			sc := make([]jobs.SyncChange, 0, len(changes))
			for _, c := range changes {
				var k string
				switch c.Kind {
				case ChangeCreated:
					k = jobs.SyncCreated
				case ChangeModified:
					k = jobs.SyncModified
				case ChangeDeleted:
					k = jobs.SyncDeleted
				case ChangeRenamed:
					k = jobs.SyncRenamed
				default:
					return fmt.Errorf("unknown change kind %d", c.Kind)
				}
				sc = append(sc, jobs.SyncChange{Kind: k, Path: c.Path, OldPath: c.OldPath})
			}
			return submitter.Submit(ctx, libraryID, sc)
		},
		Sink: e.health.sink,
		OnError: func(id int64, err error) {
			e.t.Logf("manager error (library %d): %v", id, err)
		},
	}
	return NewManager(cfg)
}

// library creates a watched library over sub (a path relative to the content
// root) and returns it. The directory is created.
func (e *itEnv) library(name, sub string) *domain.Library {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Join(e.root, sub), 0o755); err != nil {
		e.t.Fatal(err)
	}
	id, err := e.libs.Create(context.Background(), postgres.CreateLibraryParams{
		Name: name, Paths: []string{sub}, OrganizationMode: domain.ModeBookPerFile,
		AllowedFormats: []domain.FileType{domain.FileTypeEPUB},
		FormatPriority: []domain.FileType{domain.FileTypeEPUB},
		Watch:          true,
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

// scanNow indexes the library's current files (the initial import).
func (e *itEnv) scanNow(lib *domain.Library) {
	e.t.Helper()
	if _, err := e.sc.Scan(context.Background(), lib, nil); err != nil {
		e.t.Fatalf("initial scan: %v", err)
	}
}

// startWatch starts the library's watch and waits for it to be running.
func (e *itEnv) startWatch(lib *domain.Library) {
	e.t.Helper()
	if err := e.mgr.Sync(*lib); err != nil {
		e.t.Fatalf("Sync: %v", err)
	}
	// Give inotify a moment to arm recursive watches and the known-file
	// stream to load before the test starts touching the folder.
	time.Sleep(300 * time.Millisecond)
}

func (e *itEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *itEnv) visibleBooks(libID int64) int {
	return e.count(`SELECT count(*) FROM books WHERE library_id = $1 AND NOT deleted`, libID)
}

func (e *itEnv) hiddenBooks(libID int64) int {
	return e.count(`SELECT count(*) FROM books WHERE library_id = $1 AND deleted`, libID)
}

func (e *itEnv) syncJobs() int {
	return e.count(`SELECT count(*) FROM river_job WHERE kind = $1`, jobs.KindLibrarySync)
}

func (e *itEnv) bookIDByPath(sub string) (int64, bool) {
	var id int64
	err := e.pool.QueryRow(context.Background(),
		`SELECT book_id FROM book_files WHERE file_sub_path = $1`, sub).Scan(&id)
	return id, err == nil
}

func (e *itEnv) titleOf(bookID int64) string {
	var s string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT title FROM book_metadata WHERE book_id = $1`, bookID).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// scanJob queues a full scan through the River worker and waits for the task
// to finish; it returns the final task status.
func (e *itEnv) scanJob(libID int64) domain.TaskStatus {
	e.t.Helper()
	task, err := e.svc.Submit(context.Background(), domain.TaskTypeLibraryScan, &libID,
		jobs.ScanArgs{V: 1, LibraryID: libID})
	if err != nil {
		e.t.Fatalf("submit scan: %v", err)
	}
	var st domain.TaskStatus
	itEventually(e.t, 30*time.Second, "scan task to finish", func() bool {
		if err := e.pool.QueryRow(context.Background(),
			`SELECT status FROM tasks WHERE id = $1`, task.ID).Scan(&st); err != nil {
			return false
		}
		return st == domain.TaskCompleted || st == domain.TaskFailed || st == domain.TaskCancelled
	})
	return st
}

func itEventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", d, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ---------------------------------------------------------------- scenarios

// SC-3: a vanished root or a removed subtree hides no books, applies nothing,
// and a later successful full scan clears reachable:false.
func TestIntegrationUnmountHidesNoBooks(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("NAS", "nas")
	const n = MassMinFiles + 10
	for i := range n {
		itWrite(t, filepath.Join(e.root, "nas", "shelf", fmt.Sprintf("book-%03d.epub", i)),
			itEpub(fmt.Sprintf("Shelf Book %03d", i), "A. Author", 0))
	}
	e.scanNow(lib)
	if got := e.visibleBooks(lib.ID); got != n {
		t.Fatalf("seed: %d visible books, want %d", got, n)
	}
	e.startWatch(lib)
	jobsBefore := e.syncJobs()

	t.Run("whole root vanishes", func(t *testing.T) {
		off := filepath.Join(e.root, "nas.off")
		if err := os.Rename(filepath.Join(e.root, "nas"), off); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond) // > grace + ticks + apply
		if got := e.hiddenBooks(lib.ID); got != 0 {
			t.Fatalf("%d books hidden after the root vanished, want 0", got)
		}
		if got := e.syncJobs(); got != jobsBefore {
			t.Fatalf("%d sync jobs queued for a vanished root", got-jobsBefore)
		}
		if err := os.Rename(off, filepath.Join(e.root, "nas")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("mass disappearance latches until a full scan", func(t *testing.T) {
		shelf := filepath.Join(e.root, "nas", "shelf")
		gone := filepath.Join(e.root, "shelf.unmounted")
		if err := os.Rename(shelf, gone); err != nil {
			t.Fatal(err)
		}
		itEventually(t, 10*time.Second, "Guard to latch", func() bool { return !e.mgr.Health(lib.ID).Reachable })
		if h := e.mgr.Health(lib.ID); h.FallbackReason != ReasonMassDisappearance {
			t.Fatalf("health = %+v, want reason %s", h, ReasonMassDisappearance)
		}
		if got := e.hiddenBooks(lib.ID); got != 0 {
			t.Fatalf("%d books hidden by the vanished shelf (SC-3), want 0", got)
		}
		if got := e.syncJobs(); got != jobsBefore {
			t.Fatalf("%d sync jobs queued while latched", got-jobsBefore)
		}

		// A scan while the shelf is still gone must refuse (unmounted-NAS
		// guard), hide nothing, and leave the latch in place.
		if st := e.scanJob(lib.ID); st != domain.TaskFailed {
			t.Fatalf("scan with files gone ended %s, want FAILED", st)
		}
		if e.mgr.Health(lib.ID).Reachable {
			t.Fatal("a failed scan cleared the latch")
		}
		if got := e.hiddenBooks(lib.ID); got != 0 {
			t.Fatalf("%d books hidden by the refused scan, want 0", got)
		}

		// The mount returns; a later full scan succeeds and clears it.
		if err := os.Rename(gone, shelf); err != nil {
			t.Fatal(err)
		}
		if st := e.scanJob(lib.ID); st != domain.TaskCompleted {
			t.Fatalf("scan after restore ended %s, want COMPLETED", st)
		}
		itEventually(t, 5*time.Second, "latch to clear", func() bool { return e.mgr.Health(lib.ID).Reachable })
		if got := e.visibleBooks(lib.ID); got != n {
			t.Fatalf("%d visible books after recovery, want %d", got, n)
		}
	})
}

// Constitution I (A137): a library under MassMinFiles that loses every file
// while its root stays readable must latch, not hide every book.
func TestIntegrationSmallLibraryEmptiedLatches(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("Small", "small")
	const n = 10
	var files []string
	for i := range n {
		f := filepath.Join(e.root, "small", fmt.Sprintf("book-%02d.epub", i))
		itWrite(t, f, itEpub(fmt.Sprintf("Small Book %02d", i), "A. Author", 0))
		files = append(files, f)
	}
	e.scanNow(lib)
	if got := e.visibleBooks(lib.ID); got != n {
		t.Fatalf("seed: %d visible books, want %d", got, n)
	}
	e.startWatch(lib)
	jobsBefore := e.syncJobs()

	for _, f := range files { // root "small" stays readable
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	itEventually(t, 10*time.Second, "Guard to latch", func() bool { return !e.mgr.Health(lib.ID).Reachable })
	if h := e.mgr.Health(lib.ID); h.FallbackReason != ReasonMassDisappearance {
		t.Fatalf("health = %+v, want reason %s", h, ReasonMassDisappearance)
	}
	if got := e.hiddenBooks(lib.ID); got != 0 {
		t.Fatalf("%d books hidden after the library was emptied, want 0", got)
	}
	if got := e.syncJobs(); got != jobsBefore {
		t.Fatalf("%d sync jobs queued while latched", got-jobsBefore)
	}

	// A full scan that finds zero files where books exist fails loudly, hides
	// nothing and leaves the latch.
	if st := e.scanJob(lib.ID); st != domain.TaskFailed {
		t.Fatalf("scan of an emptied library ended %s, want FAILED", st)
	}
	if e.mgr.Health(lib.ID).Reachable {
		t.Fatal("a failed scan cleared the latch")
	}
	if got := e.hiddenBooks(lib.ID); got != 0 {
		t.Fatalf("%d books hidden by the refused scan, want 0", got)
	}

	// The files return; a later full scan succeeds and clears the latch.
	for i, f := range files {
		itWrite(t, f, itEpub(fmt.Sprintf("Small Book %02d", i), "A. Author", 0))
	}
	if st := e.scanJob(lib.ID); st != domain.TaskCompleted {
		t.Fatalf("scan after restore ended %s, want COMPLETED", st)
	}
	itEventually(t, 5*time.Second, "latch to clear", func() bool { return e.mgr.Health(lib.ID).Reachable })
	if got := e.visibleBooks(lib.ID); got != n {
		t.Fatalf("%d visible books after recovery, want %d", got, n)
	}
}

// FR-W-06: a file still being copied is applied once, with its final metadata.
func TestIntegrationCopyInProgressYieldsOneBook(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("Copy", "copy")
	e.scanNow(lib)
	e.startWatch(lib)

	data := itEpub("Final Title", "Final Author", 600)
	dst := filepath.Join(e.root, "copy", "incoming.epub")
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	const chunks = 12
	step := len(data)/chunks + 1
	for off := 0; off < len(data); off += step {
		end := min(off+step, len(data))
		if _, err := f.Write(data[off:end]); err != nil {
			t.Fatal(err)
		}
		_ = f.Sync()
		time.Sleep(120 * time.Millisecond) // < StableFor: never looks settled
		if got := e.visibleBooks(lib.ID); got != 0 {
			t.Fatalf("a half-copied file produced %d books", got)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	itEventually(t, 15*time.Second, "the copied book", func() bool { return e.visibleBooks(lib.ID) == 1 })
	time.Sleep(1500 * time.Millisecond) // a second apply would surface here
	if got := e.count(`SELECT count(*) FROM books WHERE library_id = $1`, lib.ID); got != 1 {
		t.Fatalf("%d book rows, want exactly 1", got)
	}
	id, ok := e.bookIDByPath("copy/incoming.epub")
	if !ok {
		t.Fatal("no book_files row for the copied file")
	}
	if title := e.titleOf(id); title != "Final Title" {
		t.Fatalf("title = %q, want the final metadata %q", title, "Final Title")
	}
	var size int64
	if err := e.pool.QueryRow(context.Background(),
		`SELECT size_bytes FROM book_files WHERE book_id = $1`, id).Scan(&size); err != nil {
		t.Fatal(err)
	}
	if size != int64(len(data)) {
		t.Fatalf("indexed size = %d, want the final %d", size, len(data))
	}
	if c := e.events.addedCounts()[id]; c != 1 {
		t.Fatalf("book announced %d times, want 1", c)
	}
}

// FR-W-06 / A74: moving a file keeps the book id (and its metadata).
func TestIntegrationRenameKeepsBookID(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("Rename", "ren")
	itWrite(t, filepath.Join(e.root, "ren", "inbox", "Moby.epub"), itEpub("Moby", "H. Melville", 5))
	e.scanNow(lib)
	id, ok := e.bookIDByPath("ren/inbox/Moby.epub")
	if !ok {
		t.Fatal("seed book not indexed")
	}
	e.startWatch(lib)

	if err := os.MkdirAll(filepath.Join(e.root, "ren", "shelf"), 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // let the new dir be watched
	if err := os.Rename(filepath.Join(e.root, "ren", "inbox", "Moby.epub"),
		filepath.Join(e.root, "ren", "shelf", "Moby.epub")); err != nil {
		t.Fatal(err)
	}

	itEventually(t, 15*time.Second, "the moved file to be indexed", func() bool {
		got, ok := e.bookIDByPath("ren/shelf/Moby.epub")
		return ok && got == id
	})
	if got := e.visibleBooks(lib.ID); got != 1 {
		t.Fatalf("%d visible books after the move, want 1", got)
	}
	if got := e.count(`SELECT count(*) FROM books WHERE library_id = $1`, lib.ID); got != 1 {
		t.Fatalf("%d book rows after the move, want 1 (no duplicate)", got)
	}
	if title := e.titleOf(id); title != "Moby" {
		t.Fatalf("title = %q after the move", title)
	}
}

// A rename to a different file name must not duplicate or lose the book, and
// keeps its identity (book id): the debouncer pairs the deletion with the
// creation on a unique (size, mtime) match (T124, A100).
func TestIntegrationRenameNewNameNoDuplicateNoLoss(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("Rename2", "ren2")
	itWrite(t, filepath.Join(e.root, "ren2", "old-name.epub"), itEpub("Same Book", "A. Author", 5))
	e.scanNow(lib)
	id, ok := e.bookIDByPath("ren2/old-name.epub")
	if !ok {
		t.Fatal("seed book not indexed")
	}
	e.startWatch(lib)

	if err := os.Rename(filepath.Join(e.root, "ren2", "old-name.epub"),
		filepath.Join(e.root, "ren2", "new-name.epub")); err != nil {
		t.Fatal(err)
	}
	itEventually(t, 15*time.Second, "the renamed file to be indexed", func() bool {
		_, ok := e.bookIDByPath("ren2/new-name.epub")
		return ok && e.visibleBooks(lib.ID) == 1
	})
	time.Sleep(1 * time.Second) // a duplicate would surface here
	if got := e.visibleBooks(lib.ID); got != 1 {
		t.Fatalf("%d visible books after the rename, want exactly 1", got)
	}
	newID, _ := e.bookIDByPath("ren2/new-name.epub")
	if title := e.titleOf(newID); title != "Same Book" {
		t.Fatalf("title = %q after the rename", title)
	}

	t.Run("keeps book id", func(t *testing.T) {
		if newID != id {
			t.Fatalf("rename to a new file name changed the book id %d -> %d (want it kept)", id, newID)
		}
	})
}

// A new nested subdirectory, and files dropped into it at once, are picked up.
func TestIntegrationNestedNewSubdirectoryPickedUp(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("Nested", "nest")
	e.scanNow(lib)
	e.startWatch(lib)

	deep := filepath.Join(e.root, "nest", "a", "b", "c")
	itWrite(t, filepath.Join(deep, "first.epub"), itEpub("Deep First", "A. Author", 0))
	itEventually(t, 15*time.Second, "the first nested book", func() bool { return e.visibleBooks(lib.ID) == 1 })

	// A later file in the (now watched) nested directory.
	itWrite(t, filepath.Join(deep, "second.epub"), itEpub("Deep Second", "A. Author", 0))
	itEventually(t, 15*time.Second, "the second nested book", func() bool { return e.visibleBooks(lib.ID) == 2 })
	if _, ok := e.bookIDByPath("nest/a/b/c/second.epub"); !ok {
		t.Fatal("second nested file not indexed under its sub-path")
	}
}

// FR-W-*: ENOSPC puts one library on POLL/INOTIFY_LIMIT; another stays on
// inotify and keeps working.
func TestIntegrationENOSPCFallsBackPerLibrary(t *testing.T) {
	var starved int64
	var mu sync.Mutex
	e := newITEnv(t, itOpts{newInotify: func(res *pathx.Resolver, lib domain.Library) FallbackBackend {
		mu.Lock()
		id := starved
		mu.Unlock()
		if lib.ID == id {
			fk := newFakeInotify()
			fk.addErr = &os.PathError{Op: "add", Path: "x", Err: syscall.ENOSPC}
			return newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })
		}
		return NewInotifyBackend(res)
	}})
	libA := e.library("Starved", "enospc-a")
	libB := e.library("Healthy", "enospc-b")
	mu.Lock()
	starved = libA.ID
	mu.Unlock()
	e.scanNow(libA)
	e.scanNow(libB)
	e.startWatch(libA)
	e.startWatch(libB)

	a, b := e.mgr.Health(libA.ID), e.mgr.Health(libB.ID)
	if a.Mechanism != MechanismPoll || a.FallbackReason != ReasonInotifyLimit || !a.Enabled {
		t.Fatalf("starved library health = %+v, want POLL / INOTIFY_LIMIT", a)
	}
	if b.Mechanism != MechanismInotify || b.FallbackReason != ReasonNone {
		t.Fatalf("healthy library health = %+v, want INOTIFY with no fallback", b)
	}
	e.health.mu.Lock()
	sawA := false
	for _, h := range e.health.log[libA.ID] {
		if h.Mechanism == MechanismPoll && h.FallbackReason == ReasonInotifyLimit {
			sawA = true
		}
	}
	e.health.mu.Unlock()
	if !sawA {
		t.Fatal("the POLL/INOTIFY_LIMIT transition was never pushed to the health sink")
	}

	itWrite(t, filepath.Join(e.root, "enospc-b", "still-live.epub"), itEpub("Still Live", "A. Author", 0))
	itEventually(t, 15*time.Second, "the healthy library to index its new file",
		func() bool { return e.visibleBooks(libB.ID) == 1 })
	if got := e.visibleBooks(libA.ID); got != 0 {
		t.Fatalf("starved library has %d books, want 0", got)
	}
}

// A run-time inotify failure also falls back, per library.
func TestIntegrationRuntimeInotifyFailureFallsBackToPoll(t *testing.T) {
	var mu sync.Mutex
	var fks = map[int64]*fakeInotify{}
	e := newITEnv(t, itOpts{newInotify: func(res *pathx.Resolver, lib domain.Library) FallbackBackend {
		if lib.Name != "Dying" {
			return NewInotifyBackend(res)
		}
		fk := newFakeInotify()
		mu.Lock()
		fks[lib.ID] = fk
		mu.Unlock()
		return newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })
	}})
	dying := e.library("Dying", "rt-a")
	other := e.library("Other", "rt-b")
	e.scanNow(dying)
	e.scanNow(other)
	e.startWatch(dying)
	e.startWatch(other)
	if h := e.mgr.Health(dying.ID); h.Mechanism != MechanismInotify {
		t.Fatalf("before failure: %+v", h)
	}

	mu.Lock()
	fk := fks[dying.ID]
	mu.Unlock()
	fk.errs <- &os.PathError{Op: "read", Path: "x", Err: syscall.ENOSPC}

	itEventually(t, 10*time.Second, "POLL/INOTIFY_LIMIT after the runtime error", func() bool {
		h := e.mgr.Health(dying.ID)
		return h.Mechanism == MechanismPoll && h.FallbackReason == ReasonInotifyLimit
	})
	if h := e.mgr.Health(other.ID); h.Mechanism != MechanismInotify || h.FallbackReason != ReasonNone {
		t.Fatalf("other library = %+v, want untouched INOTIFY", h)
	}
}

// Events that arrive around a running scan must not apply anything twice.
func TestIntegrationEventsDuringScanNoDoubleApply(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("Busy", "busy")
	const n = 40
	paths := make([]string, n)
	for i := range paths {
		paths[i] = filepath.Join(e.root, "busy", fmt.Sprintf("b%03d.epub", i))
		itWrite(t, paths[i], itEpub(fmt.Sprintf("Busy %03d", i), "A. Author", 20))
	}
	e.startWatch(lib) // watching an empty index: every file is news to both paths

	// Queue the full scan, then keep touching the same files while it runs
	// and for a while after: some events beat the lock, some arrive under it.
	scanDone := make(chan domain.TaskStatus, 1)
	go func() { scanDone <- e.scanJob(lib.ID) }()
	stop := time.After(2500 * time.Millisecond)
loop:
	for i := 0; ; i++ {
		select {
		case <-stop:
			break loop
		default:
		}
		p := paths[i%n]
		now := time.Now()
		_ = os.Chtimes(p, now, now)
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		if err == nil {
			_, _ = f.WriteAt([]byte("PK"), 0) // same bytes: a Write event without a change
			_ = f.Close()
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := <-scanDone; st != domain.TaskCompleted {
		t.Fatalf("scan ended %s", st)
	}
	time.Sleep(2500 * time.Millisecond) // let any queued sync jobs drain
	itEventually(t, 20*time.Second, "all sync jobs to finish", func() bool {
		return e.count(`SELECT count(*) FROM river_job WHERE kind = $1 AND state NOT IN ('completed','discarded','cancelled')`,
			jobs.KindLibrarySync) == 0
	})

	if got := e.count(`SELECT count(*) FROM books WHERE library_id = $1`, lib.ID); got != n {
		t.Fatalf("%d book rows, want %d (a double apply duplicates books)", got, n)
	}
	if got := e.count(`SELECT count(*) FROM book_files bf JOIN books b ON b.id = bf.book_id WHERE b.library_id = $1`, lib.ID); got != n {
		t.Fatalf("%d book_files rows, want %d", got, n)
	}
	if got := e.count(`SELECT count(DISTINCT file_sub_path) FROM book_files`); got != n {
		t.Fatalf("%d distinct paths, want %d", got, n)
	}
	for id, c := range e.events.addedCounts() {
		if c != 1 {
			t.Fatalf("book %d announced %d times, want exactly 1", id, c)
		}
	}
	if got := e.visibleBooks(lib.ID); got != n {
		t.Fatalf("%d visible books, want %d", got, n)
	}
}

// A82/A83: deleting a book's file through the app (suppressed) causes no
// watcher reconcile; an external deletion does (control).
func TestIntegrationDeleteFilesCausesNoWatcherReconcile(t *testing.T) {
	e := newITEnv(t, itOpts{})
	lib := e.library("Del", "del")
	itWrite(t, filepath.Join(e.root, "del", "app-deleted.epub"), itEpub("App Deleted", "A. Author", 5))
	itWrite(t, filepath.Join(e.root, "del", "ext-deleted.epub"), itEpub("Ext Deleted", "A. Author", 5))
	itWrite(t, filepath.Join(e.root, "del", "keeper.epub"), itEpub("Keeper", "A. Author", 5))
	e.scanNow(lib)
	e.startWatch(lib)
	jobsBefore := e.syncJobs()

	// The sequence handler.Book.Delete(deleteFiles=true) runs: remove the
	// files under the suppressor, then purge the row.
	id, ok := e.bookIDByPath("del/app-deleted.epub")
	if !ok {
		t.Fatal("seed not indexed")
	}
	err := e.suppress.Suppress(lib.ID, []string{"del/app-deleted.epub"}, func() error {
		return e.res.Remove(pathx.RootLibrary, "del/app-deleted.epub")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.books.PurgeBook(context.Background(), id); err != nil {
		t.Fatal(err)
	}

	time.Sleep(3 * time.Second) // > drain + debounce grace + ticks
	if got := e.syncJobs(); got != jobsBefore {
		t.Fatalf("deleteFiles queued %d LIBRARY_SYNC jobs, want 0", got-jobsBefore)
	}
	if got := e.visibleBooks(lib.ID); got != 2 {
		t.Fatalf("%d visible books, want 2 (keeper + ext-deleted)", got)
	}

	// Control: an external deletion DOES reach the sync worker, so the job
	// counter above is able to detect a reconcile.
	if err := os.Remove(filepath.Join(e.root, "del", "ext-deleted.epub")); err != nil {
		t.Fatal(err)
	}
	itEventually(t, 15*time.Second, "the external deletion to be reconciled", func() bool {
		return e.syncJobs() == jobsBefore+1 && e.visibleBooks(lib.ID) == 1
	})
}

// Watching only reads, so it works under READ_ONLY_STORAGE=true.
func TestIntegrationWorksWithReadOnlyStorage(t *testing.T) {
	e := newITEnv(t, itOpts{readOnly: true})
	if !e.res.ReadOnly() {
		t.Fatal("resolver is not read-only")
	}
	lib := e.library("RO", "ro")
	itWrite(t, filepath.Join(e.root, "ro", "pre.epub"), itEpub("Pre Existing", "A. Author", 0))
	e.scanNow(lib)
	e.startWatch(lib)
	if h := e.mgr.Health(lib.ID); !h.Enabled || h.Mechanism != MechanismInotify || !h.Reachable {
		t.Fatalf("health under read-only storage = %+v", h)
	}

	itWrite(t, filepath.Join(e.root, "ro", "added.epub"), itEpub("Added Later", "A. Author", 0))
	itEventually(t, 15*time.Second, "the added book", func() bool { return e.visibleBooks(lib.ID) == 2 })

	if err := os.Remove(filepath.Join(e.root, "ro", "pre.epub")); err != nil {
		t.Fatal(err)
	}
	itEventually(t, 15*time.Second, "the deletion", func() bool { return e.visibleBooks(lib.ID) == 1 })
	if got := e.hiddenBooks(lib.ID); got != 1 {
		t.Fatalf("%d hidden books, want 1", got)
	}
}

// Watch latency (NFR-04): a file dropped into a watched library is searchable
// within 10 s, with the production debounce defaults.
func TestIntegrationWatchLatencyWithin10s(t *testing.T) {
	e := newITEnv(t, itOpts{prodTiming: true})
	lib := e.library("Latency", "lat")
	e.scanNow(lib)
	e.startWatch(lib)

	for i := range 2 {
		start := time.Now()
		itWrite(t, filepath.Join(e.root, "lat", fmt.Sprintf("late-%d.epub", i)),
			itEpub(fmt.Sprintf("Latency %d", i), "A. Author", 10))
		want := i + 1
		itEventually(t, 10*time.Second, "the book within the 10 s budget",
			func() bool { return e.visibleBooks(lib.ID) == want })
		lat := time.Since(start)
		t.Logf("file %d visible after %s", i, lat.Round(10*time.Millisecond))
		if lat > 10*time.Second {
			t.Fatalf("latency %s exceeds 10 s", lat)
		}
	}
}

// A running LIBRARY_SYNC job holds the library lock quietly: it still excludes
// scans, but the event gate keeps admitting events (the job applies a fixed
// change set and does not see them) and the debouncer's unsettled files are
// not wiped. Regression for the lost "created" half of a rename-to-new-name.
func TestIntegrationSyncLockIsQuiet(t *testing.T) {
	pool := postgres.TestPool(t)
	lock := NewLibraryLock(pool)
	gate := NewEventGate(lock)
	deb := NewDebouncer(DebouncerConfig{Stat: func(string) (FileStat, error) { return FileStat{Size: 1}, nil }})
	gate.Register(7, deb)
	deb.Add(Change{Kind: ChangeCreated, Path: "pending.epub"}, time.Now())

	release, ok, err := lock.TryLockQuiet(context.Background(), 7)
	if err != nil || !ok {
		t.Fatalf("TryLockQuiet = %v, %v", ok, err)
	}
	if !gate.Admit(7) || lock.IsLocked(7) {
		t.Fatal("a quiet sync lock must not gate events")
	}
	if deb.Pending() != 1 {
		t.Fatalf("debouncer pending = %d, the quiet lock wiped unsettled files", deb.Pending())
	}
	if _, ok, _ := lock.TryLock(context.Background(), 7); ok {
		t.Fatal("a scan took the library while a sync job held it")
	}
	if _, ok, _ := lock.TryLockQuiet(context.Background(), 7); ok {
		t.Fatal("two sync jobs held the library at once")
	}
	release()
	if deb.Pending() != 1 || !gate.Admit(7) {
		t.Fatal("releasing the quiet lock must not reset pending events either")
	}

	// A scan lock still gates and resets, as before.
	rel2, ok, err := lock.TryLock(context.Background(), 7)
	if err != nil || !ok {
		t.Fatalf("TryLock after release = %v, %v", ok, err)
	}
	defer rel2()
	if gate.Admit(7) || deb.Pending() != 0 {
		t.Fatal("a scan lock must gate events and clear pending")
	}
}
