package postgres

// T033 (TDD red): metadata_proposals store (FR-026, FR-027): one pending row
// per book, supersede, expiry, visibility, filters and ordering.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

type ppFixture struct {
	pool  *pgxpool.Pool
	store *ProposalStore
	lib   int64
	now   time.Time
}

func newPPFixture(t *testing.T) *ppFixture {
	t.Helper()
	pool := TestPool(t)
	return &ppFixture{pool: pool, store: NewProposalStore(pool), lib: insertLibrary(t, pool, "pp"), now: time.Now().UTC()}
}

// bookTitled inserts a bare book with a title row so ProposalRow.Title is real.
func (f *ppFixture) bookTitled(t *testing.T, lib int64, title string) int64 {
	t.Helper()
	id := insertBook(t, f.pool, lib)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO book_metadata (book_id, title) VALUES ($1, $2)
		 ON CONFLICT (book_id) DO UPDATE SET title = EXCLUDED.title`, id, title); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *ppFixture) proposal(bookID int64, score int16, ttl time.Duration) domain.Proposal {
	return domain.Proposal{
		BookID: bookID, Provider: "openlibrary", ExternalID: "OL1M", MatchScore: score,
		Fields: []domain.ProposalField{{
			Field: "description", Current: json.RawMessage(`null`), Proposed: json.RawMessage(`"A fox."`),
			CurrentSource: "EMBEDDED", BaseHash: "h1",
		}},
		ExpiresAt: f.now.Add(ttl),
	}
}

func (f *ppFixture) upsert(t *testing.T, p domain.Proposal) int64 {
	t.Helper()
	var id int64
	err := NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		var err error
		id, err = f.store.UpsertProposalTx(context.Background(), tx.Tx, p)
		return err
	})
	if err != nil {
		t.Fatalf("UpsertProposalTx: %v", err)
	}
	return id
}

func (f *ppFixture) count(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM metadata_proposals`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *ppFixture) task(t *testing.T, id string) {
	t.Helper()
	ts := NewTaskStore(f.pool)
	if err := ts.Create(context.Background(), id, domain.TaskTypeMetadataRefresh, nil); err != nil {
		t.Fatal(err)
	}
	if err := ts.Finish(context.Background(), id, domain.TaskCompleted, nil); err != nil {
		t.Fatal(err)
	}
}

func TestProposalsUpsertRoundTripsAllFields(t *testing.T) {
	f := newPPFixture(t)
	book := f.bookTitled(t, f.lib, "Fox")
	f.task(t, "run-1")
	task := "run-1"
	cover := "https://covers.openlibrary.org/b/id/1-L.jpg"

	p := f.proposal(book, 87, 30*24*time.Hour)
	p.TaskID, p.CoverURL = &task, &cover
	id := f.upsert(t, p)

	got, err := f.store.ProposalByID(context.Background(), f.pool, admin(), id, f.now)
	if err != nil {
		t.Fatalf("ProposalByID: %v", err)
	}
	if got.ID != id || got.BookID != book || got.LibraryID != f.lib || got.Title != "Fox" ||
		got.Provider != "openlibrary" || got.ExternalID != "OL1M" || got.MatchScore != 87 {
		t.Errorf("row = %+v", got)
	}
	if got.TaskID == nil || *got.TaskID != task || got.CoverURL == nil || *got.CoverURL != cover {
		t.Errorf("taskId/coverUrl = %v/%v", got.TaskID, got.CoverURL)
	}
	if len(got.Fields) != 1 || got.Fields[0].Field != "description" || got.Fields[0].BaseHash != "h1" ||
		got.Fields[0].CurrentSource != "EMBEDDED" || string(got.Fields[0].Proposed) != `"A fox."` ||
		string(got.Fields[0].Current) != `null` {
		t.Errorf("fields = %+v", got.Fields)
	}
	if d := got.ExpiresAt.Sub(f.now); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Errorf("expiresAt - now = %s, want ~30 days", d)
	}
	if got.CreatedAt.IsZero() {
		t.Error("createdAt not set by the database")
	}
}

func TestProposalsUpsertSupersedesTheBooksPendingProposal(t *testing.T) {
	f := newPPFixture(t)
	book := f.bookTitled(t, f.lib, "Fox")
	f.upsert(t, f.proposal(book, 60, time.Hour))

	next := f.proposal(book, 95, time.Hour)
	next.Provider, next.ExternalID = "googlebooks", "gb-1"
	id := f.upsert(t, next)

	if n := f.count(t); n != 1 {
		t.Fatalf("pending proposals = %d, want exactly 1 per book", n)
	}
	got, err := f.store.ProposalByID(context.Background(), f.pool, admin(), id, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "googlebooks" || got.ExternalID != "gb-1" || got.MatchScore != 95 {
		t.Errorf("superseding proposal = %+v", got)
	}
}

func TestProposalsReadsHideInvisibleAndExpired(t *testing.T) {
	f := newPPFixture(t)
	other := insertLibrary(t, f.pool, "other")
	mine := f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Mine"), 70, time.Hour))
	theirs := f.upsert(t, f.proposal(f.bookTitled(t, other, "Theirs"), 70, time.Hour))
	old := f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Old"), 70, -time.Hour))

	u := reader(f.lib)
	if _, err := f.store.ProposalByID(context.Background(), f.pool, u, mine, f.now); err != nil {
		t.Errorf("own proposal: %v", err)
	}
	for name, id := range map[string]int64{"invisible": theirs, "expired": old, "unknown": 987654} {
		if _, err := f.store.ProposalByID(context.Background(), f.pool, u, id, f.now); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s ProposalByID = %v, want ErrNotFound", name, err)
		}
	}
	rows, total, err := f.store.ListProposals(context.Background(), f.pool, u, ProposalFilter{}, ProposalSortScore, true, f.now, 50, 0)
	if err != nil {
		t.Fatalf("ListProposals: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].ID != mine {
		t.Errorf("list = %d rows / total %d, want only the visible unexpired proposal", len(rows), total)
	}
	if _, total, _ := f.store.ListProposals(context.Background(), f.pool, admin(), ProposalFilter{}, ProposalSortScore, true, f.now, 50, 0); total != 2 {
		t.Errorf("admin total = %d, want 2 (expired still excluded)", total)
	}
}

func TestProposalsListFiltersOrderAndPaging(t *testing.T) {
	f := newPPFixture(t)
	other := insertLibrary(t, f.pool, "other")
	f.task(t, "run-a")
	a := "run-a"
	scores := []int16{90, 55, 70, 100}
	titlesIn := []string{"Delta", "Alpha", "Charlie", "Bravo"}
	ids := map[string]int64{}
	for i, s := range scores {
		lib := f.lib
		if i == 3 {
			lib = other
		}
		p := f.proposal(f.bookTitled(t, lib, titlesIn[i]), s, time.Hour)
		if i < 2 {
			p.TaskID = &a
		}
		ids[titlesIn[i]] = f.upsert(t, p)
	}
	list := func(flt ProposalFilter, field string, desc bool, limit, offset int) ([]string, int64) {
		t.Helper()
		rows, total, err := f.store.ListProposals(context.Background(), f.pool, admin(), flt, field, desc, f.now, limit, offset)
		if err != nil {
			t.Fatalf("ListProposals(%+v, %s): %v", flt, field, err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Title)
		}
		return out, total
	}
	num := func(n int) *int { return &n }

	if got, total := list(ProposalFilter{}, ProposalSortScore, true, 50, 0); !slices.Equal(got, []string{"Bravo", "Delta", "Charlie", "Alpha"}) || total != 4 {
		t.Errorf("score desc = %v total %d", got, total)
	}
	if got, _ := list(ProposalFilter{}, ProposalSortTitle, false, 50, 0); !slices.Equal(got, []string{"Alpha", "Bravo", "Charlie", "Delta"}) {
		t.Errorf("title asc = %v", got)
	}
	if got, _ := list(ProposalFilter{MinScore: num(70), MaxScore: num(90)}, ProposalSortScore, false, 50, 0); !slices.Equal(got, []string{"Charlie", "Delta"}) {
		t.Errorf("score 70..90 asc = %v (bounds are inclusive)", got)
	}
	if got, _ := list(ProposalFilter{LibraryID: &other}, ProposalSortScore, true, 50, 0); !slices.Equal(got, []string{"Bravo"}) {
		t.Errorf("library filter = %v", got)
	}
	if got, _ := list(ProposalFilter{TaskID: &a}, ProposalSortScore, true, 50, 0); !slices.Equal(got, []string{"Delta", "Alpha"}) {
		t.Errorf("task filter = %v", got)
	}
	if got, total := list(ProposalFilter{}, ProposalSortScore, true, 2, 2); !slices.Equal(got, []string{"Charlie", "Alpha"}) || total != 4 {
		t.Errorf("page 2 = %v total %d, want the last two with the full total", got, total)
	}
	_ = ids
}

func TestProposalsByIDsTxIncludesExpiredAndSkipsInvisible(t *testing.T) {
	f := newPPFixture(t)
	other := insertLibrary(t, f.pool, "other")
	live := f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Live"), 70, time.Hour))
	dead := f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Dead"), 70, -time.Hour))
	hidden := f.upsert(t, f.proposal(f.bookTitled(t, other, "Hidden"), 70, time.Hour))

	var got []ProposalRow
	err := NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		var err error
		got, err = f.store.ProposalsByIDsTx(context.Background(), tx.Tx, reader(f.lib), []int64{live, dead, hidden, 424242})
		return err
	})
	if err != nil {
		t.Fatalf("ProposalsByIDsTx: %v", err)
	}
	var ids []int64
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	if want := []int64{live, dead}; !slices.Equal(ids, want) {
		t.Errorf("ids = %v, want %v (expired kept so apply can report EXPIRED; invisible and unknown absent)", ids, want)
	}
}

func TestProposalsDeleteAndPurgeExpired(t *testing.T) {
	f := newPPFixture(t)
	keep := f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Keep"), 70, time.Hour))
	drop := f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Drop"), 70, time.Hour))
	f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Expired1"), 70, -time.Minute))
	f.upsert(t, f.proposal(f.bookTitled(t, f.lib, "Expired2"), 70, -48*time.Hour))

	n, err := f.store.PurgeExpiredProposals(context.Background(), f.now)
	if err != nil {
		t.Fatalf("PurgeExpiredProposals: %v", err)
	}
	if n != 2 || f.count(t) != 2 {
		t.Fatalf("purged %d, left %d; want 2 purged and 2 left", n, f.count(t))
	}

	var deleted int64
	err = NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		var err error
		deleted, err = f.store.DeleteProposalsTx(context.Background(), tx.Tx, []int64{drop, 31337})
		return err
	})
	if err != nil {
		t.Fatalf("DeleteProposalsTx: %v", err)
	}
	if deleted != 1 || f.count(t) != 1 {
		t.Errorf("deleted %d, left %d; want 1 and 1", deleted, f.count(t))
	}
	if _, err := f.store.ProposalByID(context.Background(), f.pool, admin(), keep, f.now); err != nil {
		t.Errorf("kept proposal gone: %v", err)
	}
}

func TestProposalsTaskDeleteKeepsRowWithNullTask(t *testing.T) {
	f := newPPFixture(t)
	f.task(t, "gone")
	id := "gone"
	p := f.proposal(f.bookTitled(t, f.lib, "Orphan"), 70, time.Hour)
	p.TaskID = &id
	pid := f.upsert(t, p)

	if _, err := f.pool.Exec(context.Background(), `DELETE FROM tasks WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.ProposalByID(context.Background(), f.pool, admin(), pid, f.now)
	if err != nil {
		t.Fatalf("ProposalByID: %v", err)
	}
	if got.TaskID != nil {
		t.Errorf("taskId = %v, want nil once the task is gone", *got.TaskID)
	}
}
