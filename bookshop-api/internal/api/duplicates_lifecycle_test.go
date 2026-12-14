package api_test

// T022 (red until T023/T024): keeper loss through the API and the cleanup job,
// and the read-only guarantee across the whole hide, unhide, promotion
// lifecycle (FR-028, FR-038; SC-004; constitution I; critical R3). Every
// top-level test owns exactly one live server (a second fixture in one Test*
// has its River scan job stolen by the first). Fixtures are synthetic rows
// inserted through the store, with real EPUBs on disk only where the test
// deletes files or hashes the tree.
//
// Audit: a promotion is audited with the system actor (R-12, A42): action
// BOOK_DUPLICATE_KEEPER_CHANGE, actor "system", details
// {reason: "KEEPER_LOST", oldKeeperId, newKeeperId, repointed}.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// described is a bare book with a description: completeness +1, so it outranks
// an otherwise identical bare book under FR-015.
func described(title string, authors ...string) dupBook {
	return dupBook{title: title, authors: authors, md: func(m *domain.BookMetadata) {
		m.Description = new("A description")
	}}
}

// onDisk writes a real EPUB at rel under the library root and returns its file
// row, so the book can be deleted with its file or hashed with the tree.
func (d *dupSeed) onDisk(rel, title, author string) postgres.NewFile {
	d.t.Helper()
	writeEPUBWith(d.t, d.s.root, rel, title, author)
	info, err := os.Stat(filepath.Join(d.s.root, rel))
	if err != nil {
		d.t.Fatal(err)
	}
	return postgres.NewFile{SubPath: rel, FileName: filepath.Base(rel), FileType: domain.FileTypeEPUB,
		SizeBytes: info.Size(), ModifiedAt: info.ModTime().UTC()}
}

func (d *dupSeed) deleteBook(id int64, files bool) {
	d.t.Helper()
	path := fmt.Sprintf("/api/v1/books/%d", id)
	if files {
		path += "?deleteFiles=true"
	}
	d.s.expect(d.s.do(http.MethodDelete, path, nil), http.StatusNoContent)
}

func (d *dupSeed) rowExists(id int64) bool {
	d.t.Helper()
	var n int
	if err := d.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM books WHERE id = $1`, id).Scan(&n); err != nil {
		d.t.Fatal(err)
	}
	return n == 1
}

func (d *dupSeed) isDeleted(id int64) bool {
	d.t.Helper()
	var del bool
	if err := d.s.pool.QueryRow(context.Background(), `SELECT deleted FROM books WHERE id = $1`, id).Scan(&del); err != nil {
		d.t.Fatal(err)
	}
	return del
}

// promotionRows returns the BOOK_DUPLICATE_KEEPER_CHANGE rows written by the
// system actor.
func (d *dupSeed) promotionRows() []auditlog.Entry {
	d.t.Helper()
	var out []auditlog.Entry
	for _, e := range d.s.auditRows(auditlog.ActionBookDuplicateKeeperChange) {
		if e.Actor == "system" {
			out = append(out, e)
		}
	}
	return out
}

func (d *dupSeed) requirePromotionRow(old, promoted int64, repointed ...int64) {
	d.t.Helper()
	for _, e := range d.promotionRows() {
		if e.Details["oldKeeperId"] != float64(old) {
			continue
		}
		if e.Details["reason"] != "KEEPER_LOST" || e.Details["newKeeperId"] != float64(promoted) {
			d.t.Errorf("promotion row for old keeper %d = %v, want reason KEEPER_LOST newKeeperId %d", old, e.Details, promoted)
		}
		if got := intIDs(d.t, e.Details["repointed"]); !slices.Equal(got, sortedIDs(repointed...)) {
			d.t.Errorf("promotion row repointed = %v, want %v", got, sortedIDs(repointed...))
		}
		return
	}
	d.t.Errorf("no system BOOK_DUPLICATE_KEEPER_CHANGE row for old keeper %d (rows: %+v)", old, d.promotionRows())
}

// listedIDs returns the ids on the first page of the ordinary book list.
func (d *dupSeed) listedIDs() []int64 {
	d.t.Helper()
	var page struct {
		Content []struct {
			ID int64 `json:"id"`
		} `json:"content"`
	}
	d.s.decode(d.s.expect(d.s.do(http.MethodGet, "/api/v1/books?size=100", nil), http.StatusOK), &page)
	ids := make([]int64, 0, len(page.Content))
	for _, b := range page.Content {
		ids = append(ids, b.ID)
	}
	return ids
}

// TestUserDeleteKeeperPromotes (US3 AC4, FR-028, SC-004): DELETE /books/{id} on
// a keeper promotes the best hidden copy before the row goes, for the default
// soft delete and for deleteFiles=true (where the FK's SET NULL would otherwise
// make every copy reappear). The promoted book is pushed as book-add and the
// promotion is audited with the system actor.
func TestUserDeleteKeeperPromotes(t *testing.T) {
	d := newDupSeed(t)

	// Soft delete.
	keeper := d.add(dupBook{title: "Soft Keeper", authors: dupAuthors("Del Author")})
	other := d.add(dupBook{title: "Soft Keeper", authors: dupAuthors("Del Author")})
	best := d.add(described("Soft Keeper", "Del Author"))
	d.hide(keeper, other, best)
	sock := dialDupSocket(t, d.s)

	d.deleteBook(keeper, false)

	if !d.isDeleted(keeper) {
		t.Errorf("keeper %d is not soft-deleted", keeper)
	}
	d.requireVisible(best)
	d.requireHiddenUnder(best, other)
	ids := d.listedIDs()
	if !slices.Contains(ids, best) || slices.Contains(ids, other) {
		t.Errorf("book list = %v, want the promoted %d listed and the other copy %d not", ids, best, other)
	}
	if n := d.hiddenCopyCount(best); n != 1 {
		t.Errorf("promoted keeper hiddenCopyCount = %v, want 1", n)
	}
	sock.awaitBook("book-add", best)
	d.requirePromotionRow(keeper, best, other)

	// Hard delete (deleteFiles=true): the row is removed, promotion comes first.
	hk := d.add(dupBook{title: "Hard Keeper", authors: dupAuthors("Del Author"),
		files: []postgres.NewFile{d.onDisk("lifecycle/hard-keeper.epub", "Hard Keeper", "Del Author")}})
	h1 := d.add(dupBook{title: "Hard Keeper", authors: dupAuthors("Del Author")})
	h2 := d.add(described("Hard Keeper", "Del Author"))
	d.hide(hk, h1, h2)

	d.deleteBook(hk, true)

	if d.rowExists(hk) {
		t.Errorf("keeper %d still has a row after deleteFiles=true", hk)
	}
	d.requireVisible(h2)
	d.requireHiddenUnder(h2, h1) // the FK alone would leave BOTH visible
	sock.awaitBook("book-add", h2)
	d.requirePromotionRow(hk, h2, h1)
	if n := len(d.promotionRows()); n != 2 {
		t.Errorf("system promotion rows = %d, want 2 (one per deleted keeper)", n)
	}
}

// TestPurgeKeeperPromotesFirst (US3 AC4, AC5, FR-028, SC-004): BOOKS_PURGE
// hard-deletes a long-soft-deleted keeper that still has live hidden copies
// (the state after a copy was restored under a soft-deleted keeper, A16): the
// best live copy is promoted before the DELETE, the other is re-pointed, and the
// promotion is audited with the system actor. A purged keeper whose copies are
// all deleted promotes nobody.
func TestPurgeKeeperPromotesFirst(t *testing.T) {
	d := newDupSeed(t)

	keeper := d.add(dupBook{title: "Purge Keeper", authors: dupAuthors("Purge Author")})
	other := d.add(dupBook{title: "Purge Keeper", authors: dupAuthors("Purge Author")})
	best := d.add(described("Purge Keeper", "Purge Author"))
	d.hide(keeper, other, best)

	lone := d.add(dupBook{title: "Purge Lone", authors: dupAuthors("Purge Author")})
	gone := d.add(dupBook{title: "Purge Lone", authors: dupAuthors("Purge Author")})
	d.hide(lone, gone)

	// Both keepers were soft-deleted long ago; "gone" was deleted with its keeper.
	d.exec(`UPDATE books SET deleted = true, deleted_at = now() - interval '31 days' WHERE id = ANY($1)`,
		[]int64{keeper, lone, gone})

	covers, err := cover.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := jobs.NewDeletedBooksCleanupWorker(jobs.Deps{
		Pool: d.s.pool, Tasks: postgres.NewTaskStore(d.s.pool), Books: postgres.NewBookStore(d.s.pool),
		Covers: covers, Audit: jobs.NewAuditRecorder(d.s.audit),
	})
	job := &river.Job[jobs.CleanupArgs]{JobRow: &rivertype.JobRow{}, Args: jobs.CleanupArgs{V: 1, RetentionDays: 30}}
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatalf("cleanup worker: %v", err)
	}

	for _, id := range []int64{keeper, lone, gone} {
		if d.rowExists(id) {
			t.Errorf("book %d survived the purge", id)
		}
	}
	d.requireVisible(best)
	d.requireHiddenUnder(best, other) // the FK alone would leave BOTH visible
	d.requirePromotionRow(keeper, best, other)
	if n := len(d.promotionRows()); n != 1 {
		t.Errorf("system promotion rows = %d, want 1 (the all-deleted group promotes nobody)", n)
	}
	if n := len(d.s.auditRows(auditlog.ActionBooksPurge)); n != 1 {
		t.Errorf("BOOKS_PURGE rows = %d, want 1", n)
	}
}

// TestNoLibraryFileChanged (constitution I, NFR-002; FR-024..FR-028): the
// library tree (paths, sizes, mtimes, bytes) is identical after a hide, an
// unhide, a re-hide and a keeper loss with promotion. Promotion only moves
// database rows.
func TestNoLibraryFileChanged(t *testing.T) {
	d := newDupSeed(t)
	keeper := d.add(dupBook{title: "Tree Keeper", authors: dupAuthors("Tree Author"),
		files: []postgres.NewFile{d.onDisk("tree/keeper.epub", "Tree Keeper", "Tree Author")}})
	c1 := d.add(dupBook{title: "Tree Keeper", authors: dupAuthors("Tree Author"),
		files: []postgres.NewFile{d.onDisk("tree/copy-one.epub", "Tree Keeper", "Tree Author")}})
	c2 := d.add(dupBook{title: "Tree Keeper", authors: dupAuthors("Tree Author"),
		md:    func(m *domain.BookMetadata) { m.Description = new("A description") },
		files: []postgres.NewFile{d.onDisk("tree/copy-two.epub", "Tree Keeper", "Tree Author")}})

	before := snapshotTree(t, d.s.root)
	if len(before) < 4 {
		t.Fatalf("fixture tree has %d entries, want the three EPUBs and their directory", len(before))
	}

	d.postOK("hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{c1, c2}}))
	requireTreeUnchanged(t, "the library tree after hide", before, snapshotTree(t, d.s.root))

	d.postOK("unhide", d.idsReq(c1, c2))
	requireTreeUnchanged(t, "the library tree after unhide", before, snapshotTree(t, d.s.root))

	d.postOK("hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{c1, c2}}))
	d.deleteBook(keeper, false) // keeper loss: c2 (more complete) is promoted
	requireTreeUnchanged(t, "the library tree after promotion", before, snapshotTree(t, d.s.root))

	if !d.isDeleted(keeper) {
		t.Errorf("keeper %d is not soft-deleted", keeper)
	}
	d.requireVisible(c2)
	d.requireHiddenUnder(c2, c1)

	// Give any late writer a moment, then check again.
	time.Sleep(100 * time.Millisecond)
	requireTreeUnchanged(t, "the library tree after promotion settled", before, snapshotTree(t, d.s.root))
}
