package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type recordedAudit struct {
	mu    sync.Mutex
	calls []map[string]any
	acts  []string
}

func (r *recordedAudit) Record(_ context.Context, action string, attrs map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.acts = append(r.acts, action)
	r.calls = append(r.calls, attrs)
	return nil
}

// treeChecksum hashes every path, mode-independent content and name under root.
func treeChecksum(t *testing.T, root string) string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		rel, _ := filepath.Rel(root, p)
		h.Write([]byte(rel + "\x00"))
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestCleanupPurgesOnlyExpiredAndLeavesLibraryUntouched(t *testing.T) {
	ctx := context.Background()
	pool := postgres.TestPool(t)
	libID := svcLibrary(t, pool)
	books := postgres.NewBookStore(pool)

	lib := t.TempDir()
	for _, n := range []string{"a.epub", "b.epub", "c.epub", "d.epub"} {
		if err := os.WriteFile(filepath.Join(lib, n), []byte("book "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := treeChecksum(t, lib)

	covers, err := cover.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	mk := func(name string, deletedDaysAgo int) int64 {
		id, err := books.InsertBook(ctx, postgres.NewBook{
			LibraryID: libID,
			Files:     []postgres.NewFile{{SubPath: name, FileName: name, FileType: domain.FileTypeEPUB, SizeBytes: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if deletedDaysAgo > 0 {
			if _, err := pool.Exec(ctx,
				`UPDATE books SET deleted = true, deleted_at = now() - make_interval(days => $2) WHERE id = $1`,
				id, deletedDaysAgo); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(covers.Path(id), []byte("img"), 0o644); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := mk("a.epub", 31)
	recent := mk("b.epub", 29)
	live := mk("c.epub", 0)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM books WHERE id = ANY($1)`, []int64{old, recent, live})
	})

	rec := &recordedAudit{}
	w := NewDeletedBooksCleanupWorker(Deps{Pool: pool, Books: books, Covers: covers, Audit: rec})
	job := &river.Job[CleanupArgs]{JobRow: &rivertype.JobRow{}, Args: CleanupArgs{V: 1, RetentionDays: 30}}
	if err := w.Work(ctx, job); err != nil {
		t.Fatalf("work: %v", err)
	}

	exists := func(id int64) bool {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM books WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if exists(old) {
		t.Error("31-day-old deleted book was not purged")
	}
	if !exists(recent) {
		t.Error("29-day-old deleted book was purged")
	}
	if !exists(live) {
		t.Error("non-deleted book was purged")
	}
	if _, err := os.Stat(covers.Path(old)); !os.IsNotExist(err) {
		t.Errorf("purged book's cover still present: %v", err)
	}
	for _, id := range []int64{recent, live} {
		if _, err := os.Stat(covers.Path(id)); err != nil {
			t.Errorf("cover of kept book %d removed: %v", id, err)
		}
	}
	if after := treeChecksum(t, lib); after != before {
		t.Errorf("library tree changed: %s -> %s", before, after)
	}
	if len(rec.calls) != 1 || rec.acts[0] != ActionBooksPurge || rec.calls[0]["count"] != 1 {
		t.Errorf("recorder calls = %v %v, want one BOOKS_PURGE with count 1", rec.acts, rec.calls)
	}

	// Second run purges nothing and records nothing.
	if err := w.Work(ctx, job); err != nil {
		t.Fatalf("second work: %v", err)
	}
	if len(rec.calls) != 1 {
		t.Errorf("recorder called for an empty purge: %v", rec.calls)
	}
}

type fakeSettings struct{ s domain.Settings }

func (f fakeSettings) Load(context.Context) (domain.Settings, error) { return f.s, nil }

func TestCleanupDisabledSettingIsNoop(t *testing.T) {
	ctx := context.Background()
	pool := postgres.TestPool(t)
	libID := svcLibrary(t, pool)
	books := postgres.NewBookStore(pool)
	id, err := books.InsertBook(ctx, postgres.NewBook{LibraryID: libID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM books WHERE id = $1`, id) })
	if _, err := pool.Exec(ctx,
		`UPDATE books SET deleted = true, deleted_at = now() - interval '90 days' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	s := domain.DefaultSettings()
	w := NewDeletedBooksCleanupWorker(Deps{Pool: pool, Books: books, Settings: fakeSettings{s}})
	job := &river.Job[CleanupArgs]{JobRow: &rivertype.JobRow{}, Args: CleanupArgs{V: 1}}
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM books WHERE id = $1`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("disabled cleanup removed the row: n=%d err=%v", n, err)
	}

	s.Jobs.DeletedBooksCleanup.Enabled = true
	w = NewDeletedBooksCleanupWorker(Deps{Pool: pool, Books: books, Settings: fakeSettings{s}})
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM books WHERE id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("enabled cleanup (30d default) kept a 90-day-old row: n=%d err=%v", n, err)
	}
}
