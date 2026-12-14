package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/dedup"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// T022 (promotion half red until T023/T024): hide stability and keeper-loss
// promotion through the scanner and the watcher path (FR-019, FR-028, FR-029;
// SC-003, SC-004; critical R3). Every test is its own top-level Test* with one
// scanner and one temp library tree (never example-docker/library). Fixtures
// are synthetic EPUBs written to t.TempDir().
//
// The scanner never reads or writes the duplicate pointer (FR-029): these tests set the
// hide through SQL, as the API does, and read the pointer back through SQL.

// dupScan is a scanner fixture plus a SQL handle and an event recorder.
//
// T024: promotions are audited with the system actor after commit. The scanner
// has no audit dependency today, so wire the audit recorder HERE (the only
// place a test constructs the scanner for the promotion tests) and keep
// auditRows reading the audit_log table.
type dupScan struct {
	t    *testing.T
	s    *Scanner
	lib  *domain.Library
	root string
	pool *pgxpool.Pool
	ev   *recEvents
	book *postgres.BookStore
	ctx  context.Context
}

func newDupScan(t *testing.T) *dupScan {
	t.Helper()
	s, lib, root, books := newFixture(t)
	url := os.Getenv("TEST_DATABASE_URL")
	pool, err := postgres.Connect(context.Background(), postgres.Options{URL: url, MaxConns: 2, MinConns: 1})
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	t.Cleanup(pool.Close)
	ev := &recEvents{}
	s.Events = ev
	s.Audit = audit.NewStore(pool)
	return &dupScan{t: t, s: s, lib: lib, root: root, pool: pool, ev: ev, book: books, ctx: context.Background()}
}

func (d *dupScan) scan() Result {
	d.t.Helper()
	res, err := d.s.Scan(d.ctx, d.lib, nil)
	if err != nil {
		d.t.Fatalf("scan: %v", err)
	}
	return res
}

// bookAt returns the book id owning the file at subPath.
func (d *dupScan) bookAt(subPath string) int64 {
	d.t.Helper()
	existing, err := d.book.ExistingFiles(d.ctx, d.lib.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	e, ok := existing[domain.FileKey{SubPath: subPath}]
	if !ok {
		d.t.Fatalf("no file row for %q", subPath)
	}
	return e.BookID
}

func (d *dupScan) exec(sql string, args ...any) {
	d.t.Helper()
	if _, err := d.pool.Exec(d.ctx, sql, args...); err != nil {
		d.t.Fatal(err)
	}
}

// hide marks copies hidden under keeper the way the store's Hide does.
func (d *dupScan) hide(keeper int64, copies ...int64) {
	d.t.Helper()
	d.exec(`UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = ANY($1)`, copies, keeper)
}

// describe gives a book a description (completeness +1) so it outranks a bare
// book of the same format under FR-015.
func (d *dupScan) describe(id int64) {
	d.t.Helper()
	d.exec(`UPDATE book_metadata SET description = 'A description' WHERE book_id = $1`, id)
}

type dupRow struct {
	of      int64 // the pointer, 0 = NULL
	hidden  bool  // duplicate_hidden_at IS NOT NULL
	deleted bool
}

func (d *dupScan) row(id int64) dupRow {
	d.t.Helper()
	var of *int64
	var at *time.Time
	var r dupRow
	if err := d.pool.QueryRow(d.ctx,
		`SELECT duplicate_of, duplicate_hidden_at, deleted FROM books WHERE id = $1`, id).Scan(&of, &at, &r.deleted); err != nil {
		d.t.Fatal(err)
	}
	if of != nil {
		r.of = *of
	}
	r.hidden = at != nil
	return r
}

func (d *dupScan) wantHidden(id, keeper int64, what string) {
	d.t.Helper()
	if r := d.row(id); r.of != keeper || !r.hidden {
		d.t.Errorf("%s: book %d = %+v, want hidden under %d", what, id, r, keeper)
	}
}

func (d *dupScan) wantVisible(id int64, what string) {
	d.t.Helper()
	if r := d.row(id); r.of != 0 || r.hidden || r.deleted {
		d.t.Errorf("%s: book %d = %+v, want visible and not deleted", what, id, r)
	}
}

func (d *dupScan) remove(sub string) {
	d.t.Helper()
	if err := os.Remove(filepath.Join(d.root, sub)); err != nil {
		d.t.Fatal(err)
	}
}

// writeCopies writes a keeper and two copies of one work: three EPUBs with the
// same title and author, so detection groups them (FR-010).
func (d *dupScan) writeCopies() (keeper, c1, c2 int64) {
	d.t.Helper()
	writeEPUB(d.t, d.root, "shelf/dune-keeper.epub", "Dune")
	writeEPUB(d.t, d.root, "shelf/dune-copy-one.epub", "Dune")
	writeEPUB(d.t, d.root, "shelf/dune-copy-two.epub", "Dune")
	if res := d.scan(); res.BooksCreated != 3 {
		d.t.Fatalf("scan created %d books, want 3", res.BooksCreated)
	}
	return d.bookAt("shelf/dune-keeper.epub"), d.bookAt("shelf/dune-copy-one.epub"), d.bookAt("shelf/dune-copy-two.epub")
}

// systemAuditRows returns the details of audit rows with the given action whose
// actor is the system actor (jobs.SystemActor = "system").
func (d *dupScan) systemAuditRows(action string) []map[string]any {
	d.t.Helper()
	rows, err := d.pool.Query(d.ctx,
		`SELECT details FROM audit_log WHERE action = $1 AND actor = 'system' ORDER BY id`, action)
	if err != nil {
		d.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			d.t.Fatal(err)
		}
		m := map[string]any{}
		if err := json.Unmarshal(raw, &m); err != nil {
			d.t.Fatal(err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		d.t.Fatal(err)
	}
	return out
}

// TestHideSurvivesFullRescan (US3 AC1, FR-029, SC-003): rescans leave every
// hide untouched, whether nothing changed, a hidden copy's file changed, or a
// file was attached to a hidden copy.
func TestHideSurvivesFullRescan(t *testing.T) {
	d := newDupScan(t)
	keeper, c1, c2 := d.writeCopies()
	d.hide(keeper, c1, c2)

	check := func(what string) {
		t.Helper()
		d.wantVisible(keeper, what)
		d.wantHidden(c1, keeper, what)
		d.wantHidden(c2, keeper, what)
	}

	d.scan()
	check("unchanged rescan")

	// A changed file on a hidden copy goes through the refresh path.
	writeEPUB(t, d.root, "shelf/dune-copy-one.epub", "Dune")
	later := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(filepath.Join(d.root, "shelf/dune-copy-one.epub"), later, later); err != nil {
		t.Fatal(err)
	}
	d.scan()
	check("rescan after a hidden copy's file changed")

	// A new file next to a hidden copy attaches to it.
	writeFile(t, d.root, "shelf/dune-copy-two.pdf", "%PDF-1.4 fake")
	d.scan()
	check("rescan after a file was attached to a hidden copy")
}

// TestHideSurvivesWatcherRename (US3 AC2, FR-029): a watcher-observed rename of
// a hidden copy's file keeps the same book and keeps it hidden.
func TestHideSurvivesWatcherRename(t *testing.T) {
	d := newDupScan(t)
	keeper, c1, c2 := d.writeCopies()
	d.hide(keeper, c1, c2)

	oldSub, newSub := "shelf/dune-copy-one.epub", "shelf/renamed/dune-copy-one-renamed.epub"
	if err := os.MkdirAll(filepath.Join(d.root, "shelf/renamed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(d.root, oldSub), filepath.Join(d.root, newSub)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.s.ReconcileChanges(d.ctx, d.lib, []FileChange{
		{Kind: ChangeRenamed, OldSubPath: oldSub, SubPath: newSub},
	}); err != nil {
		t.Fatalf("ReconcileChanges: %v", err)
	}

	if got := d.bookAt(newSub); got != c1 {
		t.Fatalf("renamed file belongs to book %d, want the same book %d", got, c1)
	}
	d.wantVisible(keeper, "after the rename")
	d.wantHidden(c1, keeper, "after the rename")
	d.wantHidden(c2, keeper, "after the rename")

	// A full scan afterwards agrees.
	d.scan()
	d.wantHidden(c1, keeper, "after a rescan following the rename")
}

// TestHideSurvivesRemoveAndRestoreOfCopy (US3 AC2, FR-029): a hidden copy whose
// file vanishes is soft-deleted and keeps its pointer; when the file returns it
// is restored, still hidden under the same keeper. Both the scan and the watcher
// paths are exercised.
func TestHideSurvivesRemoveAndRestoreOfCopy(t *testing.T) {
	d := newDupScan(t)
	keeper, c1, c2 := d.writeCopies()
	d.hide(keeper, c1, c2)
	sub := "shelf/dune-copy-one.epub"

	d.remove(sub)
	d.scan()
	if r := d.row(c1); !r.deleted || r.of != keeper {
		t.Fatalf("after removal c1 = %+v, want soft-deleted and still pointing at %d", r, keeper)
	}
	d.wantVisible(keeper, "keeper while a copy is gone")

	writeEPUB(t, d.root, sub, "Dune")
	d.scan()
	if r := d.row(c1); r.deleted || r.of != keeper || !r.hidden {
		t.Fatalf("after restore c1 = %+v, want restored and hidden under %d", r, keeper)
	}

	// Watcher path: delete event, then create event.
	d.remove(sub)
	if _, err := d.s.ReconcileChanges(d.ctx, d.lib, []FileChange{{Kind: ChangeDeleted, SubPath: sub}}); err != nil {
		t.Fatal(err)
	}
	if r := d.row(c1); !r.deleted || r.of != keeper {
		t.Fatalf("after watcher delete c1 = %+v, want soft-deleted and still pointing at %d", r, keeper)
	}
	writeEPUB(t, d.root, sub, "Dune")
	if _, err := d.s.ReconcileChanges(d.ctx, d.lib, []FileChange{{Kind: ChangeCreated, SubPath: sub}}); err != nil {
		t.Fatal(err)
	}
	if r := d.row(c1); r.deleted || r.of != keeper || !r.hidden {
		t.Fatalf("after watcher restore c1 = %+v, want restored and hidden under %d", r, keeper)
	}
	d.wantHidden(c2, keeper, "untouched sibling")
}

// TestHideSurvivesNewScannedMatch (US3 AC7, FR-019, FR-016): a newly scanned
// book matching a hidden group stays visible, and the group is re-listed as a
// candidate with the existing keeper pre-selected.
func TestHideSurvivesNewScannedMatch(t *testing.T) {
	d := newDupScan(t)
	keeper, c1, c2 := d.writeCopies()
	d.hide(keeper, c1, c2)

	writeEPUB(t, d.root, "shelf/dune-newcomer.epub", "Dune")
	d.scan()
	newcomer := d.bookAt("shelf/dune-newcomer.epub")

	d.wantVisible(newcomer, "new book matching a hidden group")
	d.wantHidden(c1, keeper, "existing hide")
	d.wantHidden(c2, keeper, "existing hide")

	cl := d.clusterOf(newcomer)
	if cl == nil {
		t.Fatalf("no candidate group contains the new book %d (FR-019)", newcomer)
	}
	for _, id := range []int64{keeper, c1, c2} {
		if !clusterHas(cl, id) {
			t.Errorf("group members = %v, want them to include %d", memberIDs(cl), id)
		}
	}
	if cl.SuggestedKeeperID != keeper {
		t.Errorf("suggested keeper = %d, want the existing keeper %d pre-selected (FR-016)", cl.SuggestedKeeperID, keeper)
	}
}

// clusterOf returns the detection cluster containing id, nil when none does.
func (d *dupScan) clusterOf(id int64) *dedup.Cluster {
	d.t.Helper()
	rows, _, err := d.book.DuplicateRows(d.ctx, d.lib.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	dismissed, err := d.book.Dismissals(d.ctx, d.lib.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	clusters := dedup.Group(rows, dismissed)
	for i := range clusters {
		if clusterHas(&clusters[i], id) {
			return &clusters[i]
		}
	}
	return nil
}

func clusterHas(c *dedup.Cluster, id int64) bool {
	for _, m := range c.Members {
		if m.ID == id {
			return true
		}
	}
	return false
}

func memberIDs(c *dedup.Cluster) []int64 {
	ids := make([]int64, 0, len(c.Members))
	for _, m := range c.Members {
		ids = append(ids, m.ID)
	}
	slices.Sort(ids)
	return ids
}

// keeperGone sets up the shared promotion world: keeper plus two copies, the
// second copy the better one by FR-015 (more complete metadata, same format),
// all hidden under the keeper, then the keeper's file vanishes and a scan runs.
func (d *dupScan) keeperGone() (keeper, c1, best int64) {
	d.t.Helper()
	keeper, c1, best = d.writeCopies()
	d.describe(best)
	d.hide(keeper, c1, best)

	// Only the events of the keeper-loss scan count; drop the initial adds.
	d.ev.mu.Lock()
	d.ev.added, d.ev.updated, d.ev.removed = nil, nil, nil
	d.ev.mu.Unlock()

	d.remove("shelf/dune-keeper.epub")
	d.scan()
	return keeper, c1, best
}

// TestKeeperFileVanishesPromotes (US3 AC3, FR-028, SC-004): the scanner
// soft-deletes a keeper whose file vanished; in the same transaction the best
// hidden copy by FR-015 becomes the keeper and the other copy is re-pointed;
// the promoted book is pushed as book-add and the promotion is audited with the
// system actor (BOOK_DUPLICATE_KEEPER_CHANGE, details reason KEEPER_LOST).
func TestKeeperFileVanishesPromotes(t *testing.T) {
	d := newDupScan(t)
	keeper, c1, best := d.keeperGone()

	if r := d.row(keeper); !r.deleted || r.of != 0 {
		t.Errorf("lost keeper = %+v, want soft-deleted with no pointer", r)
	}
	d.wantVisible(best, "promoted copy (best by FR-015)")
	d.wantHidden(c1, best, "other copy re-pointed to the promoted keeper")

	if got := flat(d.ev.added); !slices.Contains(got, best) {
		t.Errorf("book-add ids = %v, want the promoted book %d announced as book-add", got, best)
	}
	if got := flat(d.ev.removed); !slices.Contains(got, keeper) {
		t.Errorf("books-remove ids = %v, want the lost keeper %d", got, keeper)
	}

	rows := d.systemAuditRows("BOOK_DUPLICATE_KEEPER_CHANGE")
	if len(rows) != 1 {
		t.Fatalf("system BOOK_DUPLICATE_KEEPER_CHANGE rows = %d, want exactly 1: %v", len(rows), rows)
	}
	det := rows[0]
	if det["reason"] != "KEEPER_LOST" || det["oldKeeperId"] != float64(keeper) || det["newKeeperId"] != float64(best) {
		t.Errorf("audit details = %v, want reason KEEPER_LOST oldKeeperId %d newKeeperId %d", det, keeper, best)
	}
	if rep, _ := det["repointed"].([]any); len(rep) != 1 || rep[0] != float64(c1) {
		t.Errorf("audit repointed = %v, want [%d]", det["repointed"], c1)
	}
}

// TestRestoredFormerKeeperVisibleAndRelisted (US3 AC6, AC7, FR-029, FR-019): the
// former keeper's file reappears; the scanner restores it as a normal visible
// book (nothing points at it any more), the promoted keeper stays visible, and
// the group is re-listed as a candidate with the promoted keeper pre-selected.
func TestRestoredFormerKeeperVisibleAndRelisted(t *testing.T) {
	d := newDupScan(t)
	keeper, c1, best := d.keeperGone()
	d.wantVisible(best, "promoted copy before the restore")

	writeEPUB(t, d.root, "shelf/dune-keeper.epub", "Dune")
	d.scan()

	d.wantVisible(keeper, "restored former keeper")
	d.wantVisible(best, "promoted keeper after the restore")
	d.wantHidden(c1, best, "copy under the promoted keeper")

	cl := d.clusterOf(keeper)
	if cl == nil {
		t.Fatalf("no candidate group contains the restored keeper %d (FR-019)", keeper)
	}
	for _, id := range []int64{best, c1} {
		if !clusterHas(cl, id) {
			t.Errorf("group members = %v, want them to include %d", memberIDs(cl), id)
		}
	}
	if cl.SuggestedKeeperID != best {
		t.Errorf("suggested keeper = %d, want the promoted keeper %d pre-selected (FR-016)", cl.SuggestedKeeperID, best)
	}
}
