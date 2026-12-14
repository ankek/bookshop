package api_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/domain"
)

type syncCall struct {
	ID    int64
	Watch bool
	Mode  domain.WatchMode
	Paths []string
	// ScanArchives is the flag the poll walker admits zips by (T024).
	ScanArchives bool
}

// fakeManager records the calls the library handler makes into the watcher.
type fakeManager struct {
	mu      sync.Mutex
	syncs   []syncCall
	removed []int64
	err     error
}

func (f *fakeManager) Sync(lib domain.Library) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := syncCall{ID: lib.ID, Watch: lib.Watch, Mode: lib.WatchMode, ScanArchives: lib.ScanArchives}
	for _, p := range lib.Paths {
		c.Paths = append(c.Paths, p.Path)
	}
	f.syncs = append(f.syncs, c)
	return f.err
}

func (f *fakeManager) Remove(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
}

func (f *fakeManager) snapshot() ([]syncCall, []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]syncCall(nil), f.syncs...), append([]int64(nil), f.removed...)
}

func TestLibraryHandlersCallWatchManager(t *testing.T) {
	fm := &fakeManager{}
	s := newServerWith(t, func(l *handler.Library) { l.Manager = fm }).asAdmin()
	if err := os.MkdirAll(filepath.Join(s.root, "Inbox"), 0o755); err != nil {
		t.Fatal(err)
	}

	rec := s.expect(s.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": "Watched", "paths": []string{"."}, "organizationMode": "AUTO_DETECT", "watch": true,
	}), http.StatusCreated)
	var created struct {
		ID int64 `json:"id"`
	}
	s.decode(rec, &created)

	syncs, _ := fm.snapshot()
	if len(syncs) != 1 || syncs[0].ID != created.ID || !syncs[0].Watch {
		t.Fatalf("create syncs = %+v", syncs)
	}

	// Path change and mode change both reach the manager with the stored state.
	s.expect(s.do(http.MethodPut, fmt.Sprintf("/api/v1/libraries/%d", created.ID), map[string]any{
		"paths": []string{"Inbox"}, "watchMode": "POLL",
	}), http.StatusOK)
	syncs, _ = fm.snapshot()
	if len(syncs) != 2 {
		t.Fatalf("update syncs = %+v", syncs)
	}
	if got := syncs[1]; got.ID != created.ID || !got.Watch || got.Mode != domain.WatchModePoll ||
		len(got.Paths) != 1 || got.Paths[0] != "Inbox" {
		t.Errorf("update sync = %+v", got)
	}

	// Turning watch off is still a Sync (the manager stops the watch).
	s.expect(s.do(http.MethodPut, fmt.Sprintf("/api/v1/libraries/%d", created.ID), map[string]any{
		"watch": false,
	}), http.StatusOK)
	if syncs, _ = fm.snapshot(); len(syncs) != 3 || syncs[2].Watch {
		t.Errorf("watch=false syncs = %+v", syncs)
	}

	// A rejected update never reaches the manager.
	s.expect(s.do(http.MethodPut, fmt.Sprintf("/api/v1/libraries/%d", created.ID), map[string]any{
		"paths": []string{"does-not-exist"},
	}), http.StatusBadRequest)
	if syncs, _ = fm.snapshot(); len(syncs) != 3 {
		t.Errorf("invalid update reached the manager: %+v", syncs)
	}

	s.expect(s.do(http.MethodDelete, fmt.Sprintf("/api/v1/libraries/%d", created.ID), nil), http.StatusNoContent)
	if _, removed := fm.snapshot(); len(removed) != 1 || removed[0] != created.ID {
		t.Errorf("removed = %v", removed)
	}
}

// Flipping scanArchives reaches the manager with the stored flag, so the poll
// config (and the Manager's rebuild signature) can follow it (FR-034).
func TestLibraryScanArchivesChangeReachesWatchManager(t *testing.T) {
	fm := &fakeManager{}
	s := newServerWith(t, func(l *handler.Library) { l.Manager = fm }).asAdmin()
	rec := s.expect(s.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": "Flag", "paths": []string{"."}, "organizationMode": "AUTO_DETECT", "watch": true,
	}), http.StatusCreated)
	var created struct {
		ID int64 `json:"id"`
	}
	s.decode(rec, &created)
	url := fmt.Sprintf("/api/v1/libraries/%d", created.ID)

	s.expect(s.do(http.MethodPut, url, map[string]any{"scanArchives": true}), http.StatusOK)
	s.expect(s.do(http.MethodPut, url, map[string]any{"scanArchives": false}), http.StatusOK)
	syncs, _ := fm.snapshot()
	if len(syncs) != 3 || syncs[0].ScanArchives || !syncs[1].ScanArchives || syncs[2].ScanArchives {
		t.Fatalf("syncs = %+v, want scanArchives false, true, false", syncs)
	}
}

// A watcher failure after the row is committed must not fail the request.
func TestLibraryCreateSurvivesWatchSyncError(t *testing.T) {
	fm := &fakeManager{err: fmt.Errorf("inotify exploded")}
	s := newServerWith(t, func(l *handler.Library) { l.Manager = fm }).asAdmin()
	id := s.createLibrary("Fiction")
	if id == 0 {
		t.Fatal("no library id")
	}
	if syncs, _ := fm.snapshot(); len(syncs) != 1 {
		t.Errorf("syncs = %+v", syncs)
	}
}

// A failed delete (unknown library) never removes a watch.
func TestLibraryDeleteUnknownDoesNotRemoveWatch(t *testing.T) {
	fm := &fakeManager{}
	s := newServerWith(t, func(l *handler.Library) { l.Manager = fm }).asAdmin()
	s.expect(s.do(http.MethodDelete, "/api/v1/libraries/987654", nil), http.StatusNotFound)
	if _, removed := fm.snapshot(); len(removed) != 0 {
		t.Errorf("removed = %v", removed)
	}
}

type suppressCall struct {
	LibraryID int64
	Paths     []string
	// ExistedDuring reports whether the first path was still on disk when fn began.
	ExistedDuring bool
	// ExistedAfter reports whether it was on disk when fn returned.
	ExistedAfter bool
}

type fakeSuppressor struct {
	root  string
	mu    sync.Mutex
	calls []suppressCall
}

func (f *fakeSuppressor) Suppress(libraryID int64, paths []string, fn func() error) error {
	c := suppressCall{LibraryID: libraryID, Paths: paths}
	_, err := os.Stat(filepath.Join(f.root, paths[0]))
	c.ExistedDuring = err == nil
	ferr := fn()
	_, err = os.Stat(filepath.Join(f.root, paths[0]))
	c.ExistedAfter = err == nil
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	return ferr
}

func TestBookDeleteFilesRunsUnderSuppressor(t *testing.T) {
	var fs *fakeSuppressor
	var rootRef string
	s := newServerOpts(t, nil, []func(*handler.Book){func(b *handler.Book) {
		fs = &fakeSuppressor{}
		b.Suppressor = fs
	}}).asAdmin()
	rootRef = s.root
	fs.root = rootRef

	writeEPUB(t, s.root, "Dune.epub", "Dune")
	writeEPUB(t, s.root, "Emma.epub", "Emma")
	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?sort=title,asc", nil), http.StatusOK))
	content := page["content"].([]any)
	dune := int64(content[0].(map[string]any)["id"].(float64))
	emma := int64(content[1].(map[string]any)["id"].(float64))

	// Soft delete touches no file, so nothing is suppressed.
	s.expect(s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d", dune), nil), http.StatusNoContent)
	if len(fs.calls) != 0 {
		t.Fatalf("soft delete suppressed: %+v", fs.calls)
	}

	s.expect(s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", emma), nil), http.StatusNoContent)
	if len(fs.calls) != 1 {
		t.Fatalf("suppress calls = %+v", fs.calls)
	}
	c := fs.calls[0]
	if c.LibraryID != lib || len(c.Paths) != 1 || c.Paths[0] != "Emma.epub" {
		t.Errorf("suppress call = %+v", c)
	}
	if !c.ExistedDuring || c.ExistedAfter {
		t.Errorf("file must be removed inside the suppressed section: %+v", c)
	}
	if _, err := os.Stat(filepath.Join(s.root, "Emma.epub")); !os.IsNotExist(err) {
		t.Errorf("file still on disk: %v", err)
	}
}
