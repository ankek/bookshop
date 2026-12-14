package postgres

// T033 (TDD red): the refresh resume ledger (metadata_refresh_items, R-10).
// Run against a real PostgreSQL (TestPool skips without TEST_DATABASE_URL).

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

type riFixture struct {
	pool  *pgxpool.Pool
	store *RefreshLedger
	lib   int64
	books []int64
	task  string
}

// newRIFixture seeds one library with n bare books and a QUEUED refresh task.
func newRIFixture(t *testing.T, n int) *riFixture {
	t.Helper()
	pool := TestPool(t)
	f := &riFixture{pool: pool, store: NewRefreshLedger(pool), lib: insertLibrary(t, pool, "ri"), task: "ri-task"}
	for range n {
		f.books = append(f.books, insertBook(t, pool, f.lib))
	}
	if err := NewTaskStore(pool).Create(context.Background(), f.task, domain.TaskTypeMetadataRefresh, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *riFixture) insert(t *testing.T, user *domain.User, scope RefreshScope) int64 {
	t.Helper()
	var n int64
	err := NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		var err error
		n, err = f.store.InsertRefreshItemsTx(context.Background(), tx.Tx, f.task, user, scope)
		return err
	})
	if err != nil {
		t.Fatalf("InsertRefreshItemsTx: %v", err)
	}
	return n
}

func (f *riFixture) outcomes(t *testing.T) map[int64]domain.RefreshOutcome {
	t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT book_id, outcome FROM metadata_refresh_items WHERE task_id = $1`, f.task)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]domain.RefreshOutcome{}
	for rows.Next() {
		var id int64
		var o string
		if err := rows.Scan(&id, &o); err != nil {
			t.Fatal(err)
		}
		out[id] = domain.RefreshOutcome(o)
	}
	return out
}

func TestRefreshItemsInsertLibraryScopeSkipsDeletedAndInvisible(t *testing.T) {
	f := newRIFixture(t, 4)
	other := insertLibrary(t, f.pool, "other")
	insertBook(t, f.pool, other)
	if _, err := f.pool.Exec(context.Background(), `UPDATE books SET deleted = true WHERE id = $1`, f.books[3]); err != nil {
		t.Fatal(err)
	}

	if n := f.insert(t, admin(), RefreshScope{LibraryID: &f.lib}); n != 3 {
		t.Fatalf("inserted = %d, want 3 (one deleted book excluded, other library excluded)", n)
	}
	got := f.outcomes(t)
	for _, id := range f.books[:3] {
		if got[id] != domain.RefreshPending {
			t.Errorf("book %d outcome = %q, want PENDING", id, got[id])
		}
	}
	if _, ok := got[f.books[3]]; ok {
		t.Error("a soft-deleted book got a ledger row")
	}
}

func TestRefreshItemsInsertBookIDsDropsInvisibleAndIsIdempotent(t *testing.T) {
	f := newRIFixture(t, 3)
	other := insertLibrary(t, f.pool, "other")
	hidden := insertBook(t, f.pool, other)

	user := reader(f.lib)
	n := f.insert(t, user, RefreshScope{BookIDs: []int64{f.books[0], f.books[1], hidden}})
	if n != 2 {
		t.Fatalf("inserted = %d, want 2 (the invisible id is dropped, not an error)", n)
	}
	if got := f.outcomes(t); len(got) != 2 {
		t.Errorf("ledger rows = %d, want 2", len(got))
	}
	// A repeated insert (auto-enrich append) never duplicates or resets rows.
	if n := f.insert(t, user, RefreshScope{BookIDs: []int64{f.books[0], f.books[2]}}); n != 1 {
		t.Errorf("second insert = %d, want 1 (only the new book)", n)
	}
	// The nil user is the system actor: it sees every library.
	if n := f.insert(t, nil, RefreshScope{BookIDs: []int64{hidden}}); n != 1 {
		t.Errorf("system insert = %d, want 1", n)
	}
}

func TestRefreshItemsPendingBatchOrderedByBookID(t *testing.T) {
	f := newRIFixture(t, 60)
	f.insert(t, admin(), RefreshScope{LibraryID: &f.lib})

	batch, err := f.store.PendingRefreshItems(context.Background(), f.task, 50)
	if err != nil {
		t.Fatalf("PendingRefreshItems: %v", err)
	}
	if len(batch) != 50 {
		t.Fatalf("batch = %d, want 50", len(batch))
	}
	if !slices.IsSorted(batch) || batch[0] != f.books[0] {
		t.Errorf("batch not ascending from the first book: %v", batch[:3])
	}

	// Finished items leave the pending set; the next pull continues after them.
	for _, id := range batch {
		if err := f.finish(t, id, domain.RefreshApplied); err != nil {
			t.Fatal(err)
		}
	}
	rest, err := f.store.PendingRefreshItems(context.Background(), f.task, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rest, f.books[50:]) {
		t.Errorf("rest = %v, want the last 10 books", rest)
	}
}

func (f *riFixture) finish(t *testing.T, bookID int64, o domain.RefreshOutcome) error {
	t.Helper()
	return NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		return f.store.FinishRefreshItemTx(context.Background(), tx.Tx, f.task, bookID, o)
	})
}

func TestRefreshItemsFinishSetsOutcomeAndFinishedAt(t *testing.T) {
	f := newRIFixture(t, 2)
	f.insert(t, admin(), RefreshScope{LibraryID: &f.lib})

	if err := f.finish(t, f.books[0], domain.RefreshProposed); err != nil {
		t.Fatalf("FinishRefreshItemTx: %v", err)
	}
	items, err := f.store.RefreshItems(context.Background(), f.task)
	if err != nil {
		t.Fatalf("RefreshItems: %v", err)
	}
	if len(items) != 2 || items[0].BookID != f.books[0] || items[1].BookID != f.books[1] {
		t.Fatalf("items = %+v, want both books ordered by id", items)
	}
	if items[0].Outcome != domain.RefreshProposed || items[0].FinishedAt == nil {
		t.Errorf("finished item = %+v, want PROPOSED with finished_at", items[0])
	}
	if items[1].Outcome != domain.RefreshPending || items[1].FinishedAt != nil {
		t.Errorf("untouched item = %+v, want PENDING without finished_at", items[1])
	}
}

func TestRefreshItemsFinishIsAtomicWithTheCallersTransaction(t *testing.T) {
	f := newRIFixture(t, 1)
	f.insert(t, admin(), RefreshScope{LibraryID: &f.lib})

	boom := errors.New("rollback")
	err := NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		if err := f.store.FinishRefreshItemTx(context.Background(), tx.Tx, f.task, f.books[0], domain.RefreshApplied); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the rollback sentinel", err)
	}
	if got := f.outcomes(t)[f.books[0]]; got != domain.RefreshPending {
		t.Errorf("outcome = %q after rollback, want PENDING (the redo is the one in-flight item)", got)
	}
}

func TestRefreshItemsFinishOnlyMovesPendingRows(t *testing.T) {
	f := newRIFixture(t, 1)
	f.insert(t, admin(), RefreshScope{LibraryID: &f.lib})
	if err := f.finish(t, f.books[0], domain.RefreshApplied); err != nil {
		t.Fatal(err)
	}
	// A second finish (a duplicate delivery after a crash) must not rewrite history.
	err := f.finish(t, f.books[0], domain.RefreshNoMatch)
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("finish of a terminal row = %v, want ErrNotFound", err)
	}
	if got := f.outcomes(t)[f.books[0]]; got != domain.RefreshApplied {
		t.Errorf("outcome = %q, want APPLIED unchanged", got)
	}
	if err := f.finish(t, 999999, domain.RefreshApplied); !errors.Is(err, ErrNotFound) {
		t.Errorf("finish of an absent row = %v, want ErrNotFound", err)
	}
}

func TestRefreshItemsFinishPendingAndStandaloneFinish(t *testing.T) {
	f := newRIFixture(t, 4)
	f.insert(t, admin(), RefreshScope{LibraryID: &f.lib})
	if err := f.store.FinishRefreshItem(context.Background(), f.task, f.books[0], domain.RefreshFailed); err != nil {
		t.Fatalf("FinishRefreshItem: %v", err)
	}
	if err := f.finish(t, f.books[1], domain.RefreshApplied); err != nil {
		t.Fatal(err)
	}

	n, err := f.store.FinishPendingRefreshItems(context.Background(), f.task, domain.RefreshProviderUnavailable)
	if err != nil {
		t.Fatalf("FinishPendingRefreshItems: %v", err)
	}
	if n != 2 {
		t.Errorf("finished = %d, want 2 (only the PENDING rows)", n)
	}
	got := f.outcomes(t)
	want := map[int64]domain.RefreshOutcome{
		f.books[0]: domain.RefreshFailed, f.books[1]: domain.RefreshApplied,
		f.books[2]: domain.RefreshProviderUnavailable, f.books[3]: domain.RefreshProviderUnavailable,
	}
	for id, o := range want {
		if got[id] != o {
			t.Errorf("book %d = %q, want %q", id, got[id], o)
		}
	}
}

func TestRefreshItemsCascadeWithTask(t *testing.T) {
	f := newRIFixture(t, 2)
	f.insert(t, admin(), RefreshScope{LibraryID: &f.lib})
	if _, err := f.pool.Exec(context.Background(), `DELETE FROM tasks WHERE id = $1`, f.task); err != nil {
		t.Fatal(err)
	}
	if got := f.outcomes(t); len(got) != 0 {
		t.Errorf("ledger rows after task delete = %d, want 0", len(got))
	}
}
