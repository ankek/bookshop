package api_test

// T019: metadata proposals, refresh items, bulk edit and bulk refresh
// resolution, and a queued refresh of a book hidden afterwards (FR-021,
// NFR-001, CHK404, CHK413). Proposals and ledger rows created BEFORE the hide
// still reference the hidden copy; the predicate must keep them out of every
// list, count and bulk operation, and the worker must skip the item.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// leakProposals maps a book name to its seeded proposal.
type leakProposals struct {
	id    map[string]int64
	score map[string]int
}

func (p leakProposals) ids(w *leakWorld, user string) []int64 {
	var out []int64
	for name := range p.id {
		if r := w.byName[name]; r.visible() && w.inScope(user, r) {
			out = append(out, p.id[name])
		}
	}
	return out
}

// bySortedScore is the visible proposals ordered by match score.
func (p leakProposals) bySortedScore(w *leakWorld, user string, desc bool) []int64 {
	var names []string
	for name := range p.id {
		if r := w.byName[name]; r.visible() && w.inScope(user, r) {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		if desc {
			return p.score[b] - p.score[a]
		}
		return p.score[a] - p.score[b]
	})
	out := make([]int64, len(names))
	for i, n := range names {
		out[i] = p.id[n]
	}
	return out
}

// ledgerTask creates a finished refresh task with one PENDING ledger row per
// named book, as a run queued before the hide would have.
func (w *leakWorld) ledgerTask(id string, names ...string) {
	w.t.Helper()
	ctx := context.Background()
	ts := postgres.NewTaskStore(w.s.pool)
	if err := ts.Create(ctx, id, domain.TaskTypeMetadataRefresh, nil); err != nil {
		w.t.Fatal(err)
	}
	if err := ts.Finish(ctx, id, domain.TaskCompleted, nil); err != nil {
		w.t.Fatal(err)
	}
	for _, n := range names {
		w.d.exec(`INSERT INTO metadata_refresh_items (task_id, book_id) VALUES ($1, $2)`, id, w.id(n))
	}
}

func (w *leakWorld) proposalPage(t *testing.T, user, query string) ([]int64, int64) {
	t.Helper()
	path := proposalsPath + query
	var body struct {
		Content []struct {
			ID int64 `json:"id"`
		} `json:"content"`
		Total int64 `json:"totalElements"`
	}
	w.decodeBody(t, w.expectOK(t, user, path), &body)
	var ids []int64
	for _, c := range body.Content {
		ids = append(ids, c.ID)
	}
	return ids, body.Total
}

// startRefresh posts a refresh; on 202 it waits for the run and returns the
// summary's total and the books the ledger holds for the task.
func (w *leakWorld) startRefresh(t *testing.T, user string, body any) (*httptest.ResponseRecorder, int, []int64) {
	t.Helper()
	rec := w.do(user, http.MethodPost, refreshPath, body)
	if rec.Code != http.StatusAccepted {
		return rec, 0, nil
	}
	task := w.client(user).raw(rec)
	id, _ := task["id"].(string)
	if done := waitTask(t, w.s, id); done["status"] != "COMPLETED" {
		t.Fatalf("refresh task %s = %v, want COMPLETED", id, done)
	}
	sum := w.client(user).raw(w.client(user).expect(w.do(user, http.MethodGet, refreshSummaryPath(id), nil), http.StatusOK))
	rows, err := w.s.pool.Query(context.Background(), `SELECT book_id FROM metadata_refresh_items WHERE task_id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var books []int64
	for rows.Next() {
		var b int64
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		books = append(books, b)
	}
	return rec, int(sum["total"].(float64)), books
}

func (w *leakWorld) publisherOfName(name string) string {
	w.t.Helper()
	return publisherOf(w.t, w.s, w.id(name))
}

func (w *leakWorld) proposalRows(ids ...int64) int64 {
	return w.queryInt(`SELECT count(*) FROM metadata_proposals WHERE id = ANY($1)`, ids)
}

// TestLeakProposalsRefresh: proposals, refresh items, bulk edit, bulk refresh
// and the worker's re-check.
func TestLeakProposalsRefresh(t *testing.T) {
	w := newLeakWorld(t)
	p := leakProposals{id: map[string]int64{}, score: map[string]int{"K": 80, "C1": 70, "C2": 60, "V1": 50, "B1": 55}}
	for _, name := range []string{"K", "C1", "C2", "V1", "B1"} {
		p.id[name] = seedProposal(t, w.s, w.id(name), p.score[name], "Prop House")
	}
	w.ledgerTask("leak-ledger", "K", "C1", "C2", "V1", "B1")
	w.ledgerTask("leak-queued", "C1", "V1")

	// Controls before the hide: the hidden copy's proposal and ledger row are
	// reachable, so the assertions below cannot pass by absence of data.
	if ids, total := w.proposalPage(t, "admin", "?size=100"); total != 5 || !slices.Contains(ids, p.id["C1"]) {
		t.Fatalf("control: proposals before the hide = %v total %d, want all 5", ids, total)
	}
	pre := w.client("admin").raw(w.client("admin").expect(w.do("admin", http.MethodGet, refreshSummaryPath("leak-ledger"), nil), http.StatusOK))
	if pre["total"] != float64(5) {
		t.Fatalf("control: ledger summary before the hide = %v, want total 5", pre)
	}

	w.hide()
	hiddenProposals := []int64{p.id["C1"], p.id["C2"]}

	t.Run("proposal list", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr", "other"} {
			ids, total := w.proposalPage(t, u, "?size=100")
			w.wantIDs(t, u+" GET /metadata/proposals", ids, p.ids(w, u))
			if total != int64(len(p.ids(w, u))) {
				t.Errorf("%s GET /metadata/proposals total = %d, want %d", u, total, len(p.ids(w, u)))
			}
		}
		for _, c := range []struct {
			q    string
			want func(name string) bool
		}{
			{"?size=100&libraryId=" + strconv.FormatInt(w.libA, 10), func(n string) bool { return w.byName[n].lib == w.libA }},
			{"?size=100&libraryId=" + strconv.FormatInt(w.libB, 10), func(n string) bool { return w.byName[n].lib == w.libB }},
			{"?size=100&minScore=55", func(n string) bool { return p.score[n] >= 55 }},
			{"?size=100&maxScore=60", func(n string) bool { return p.score[n] <= 60 }},
			{"?size=100&sort=title,asc", func(string) bool { return true }},
			{"?size=100&sort=matchScore,asc", func(string) bool { return true }},
		} {
			var want []int64
			for name, id := range p.id {
				if r := w.byName[name]; r.visible() && c.want(name) {
					want = append(want, id)
				}
			}
			ids, total := w.proposalPage(t, "admin", c.q)
			w.wantIDs(t, "admin GET /metadata/proposals"+c.q, ids, want)
			if total != int64(len(want)) {
				t.Errorf("admin GET /metadata/proposals%s total = %d, want %d", c.q, total, len(want))
			}
		}
		for _, desc := range []bool{false, true} {
			dir := map[bool]string{false: "asc", true: "desc"}[desc]
			ids, _ := w.proposalPage(t, "admin", "?size=100&sort=matchScore,"+dir)
			if want := p.bySortedScore(w, "admin", desc); !slices.Equal(ids, want) {
				t.Errorf("admin GET /metadata/proposals?sort=matchScore,%s = %v, want %v", dir, ids, want)
			}
		}
	})

	t.Run("proposal resource, apply and reject", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr"} {
			w.sameAsNever(t, u+" GET "+proposalsPath, hiddenProposals, http.StatusNotFound, func(x int64) *httptest.ResponseRecorder {
				return w.do(u, http.MethodGet, fmt.Sprintf("%s/%d", proposalsPath, x), nil)
			})
			w.sameAsNever(t, u+" POST "+proposalsPath+"/apply", hiddenProposals, 0, func(x int64) *httptest.ResponseRecorder {
				return w.do(u, http.MethodPost, proposalsPath+"/apply", map[string]any{"items": []map[string]any{{"id": x}}})
			})
			w.sameAsNever(t, u+" POST "+proposalsPath+"/reject", hiddenProposals, 0, func(x int64) *httptest.ResponseRecorder {
				return w.do(u, http.MethodPost, proposalsPath+"/reject", map[string]any{"ids": []int64{x}})
			})
		}
		if n := w.proposalRows(hiddenProposals...); n != 2 {
			t.Errorf("explicit apply or reject removed a hidden copy's proposal: %d of 2 rows left", n)
		}

		// {all:true} touches the visible proposals only.
		res := w.client("admin").raw(w.client("admin").expect(w.do("admin", http.MethodPost, proposalsPath+"/apply",
			map[string]any{"all": true, "libraryId": w.libA}), http.StatusOK))
		var applied []int64
		for _, r := range res["results"].([]any) {
			applied = append(applied, int64(r.(map[string]any)["bookId"].(float64)))
		}
		w.noHiddenIDs(t, "POST /metadata/proposals/apply {all:true}", applied)
		if got := w.publisherOfName("C1"); got != "Leak Press" {
			t.Errorf("apply all changed the hidden copy C1: publisher = %q, want %q", got, "Leak Press")
		}
		if got := w.publisherOfName("C2"); got != "Ghost Press" {
			t.Errorf("apply all changed the hidden copy C2: publisher = %q, want %q", got, "Ghost Press")
		}
		visibleLeft := w.queryInt(`SELECT count(*) FROM metadata_proposals p JOIN books b ON b.id = p.book_id
		                            WHERE NOT b.deleted AND b.duplicate_of IS NULL`)
		rej := w.client("admin").raw(w.client("admin").expect(w.do("admin", http.MethodPost, proposalsPath+"/reject",
			map[string]any{"all": true}), http.StatusOK))
		if rej["rejected"] != float64(visibleLeft) {
			t.Errorf("reject all rejected %v proposals, want the %d visible ones", rej["rejected"], visibleLeft)
		}
		if n := w.proposalRows(hiddenProposals...); n != 2 {
			t.Errorf("reject all removed a hidden copy's proposal: %d of 2 rows left", n)
		}
	})

	t.Run("refresh items", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr", "other"} {
			want := 0
			for _, n := range []string{"K", "C1", "C2", "V1", "B1"} {
				if r := w.byName[n]; r.visible() && w.inScope(u, r) {
					want++
				}
			}
			sum := w.client(u).raw(w.client(u).expect(w.do(u, http.MethodGet, refreshSummaryPath("leak-ledger"), nil), http.StatusOK))
			outcomes, _ := sum["outcomes"].(map[string]any)
			if sum["total"] != float64(want) || outcomes["PENDING"] != float64(want) {
				t.Errorf("%s GET %s = total %v PENDING %v, want %d (ledger rows of hidden copies must not count)",
					u, refreshSummaryPath("leak-ledger"), sum["total"], outcomes["PENDING"], want)
			}
		}
	})

	t.Run("bulk edit resolution", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr"} {
			edit := func(ids ...int64) *httptest.ResponseRecorder {
				return w.do(u, http.MethodPost, bulkPath, map[string]any{
					"bookIds": ids, "set": map[string]any{"publisher": "Bulk Leak"}})
			}
			for _, hidden := range w.hiddenIDs() {
				// A hidden id resolves like an id that never existed, alone or beside a visible book.
				sameShape(t, fmt.Sprintf("%s bulk edit [%s]", u, w.name(hidden)), edit(hidden), edit(leakNeverID), 0,
					[]string{fmt.Sprint(hidden)}, []string{fmt.Sprint(leakNeverID)})
				sameShape(t, fmt.Sprintf("%s bulk edit [K %s]", u, w.name(hidden)), edit(w.id("K"), hidden), edit(w.id("K"), leakNeverID), 0,
					[]string{fmt.Sprint(hidden)}, []string{fmt.Sprint(leakNeverID)})
			}
		}
		if n := w.queryInt(`SELECT count(*) FROM book_metadata WHERE publisher = 'Bulk Leak'`); n != 0 {
			t.Errorf("a bulk edit naming a hidden copy edited %d books", n)
		}
	})

	t.Run("bulk refresh resolution", func(t *testing.T) {
		ref := func(ids ...int64) map[string]any { return map[string]any{"bookIds": ids, "mode": "FILL_GAPS"} }
		for _, hidden := range w.hiddenIDs() {
			sameShape(t, fmt.Sprintf("POST /metadata/refresh [%s]", w.name(hidden)),
				w.do("admin", http.MethodPost, refreshPath, ref(hidden)), w.do("admin", http.MethodPost, refreshPath, ref(leakNeverID)),
				http.StatusBadRequest, []string{fmt.Sprint(hidden)}, []string{fmt.Sprint(leakNeverID)})
		}

		// Beside a visible book the hidden ids are dropped from the run.
		_, total, books := w.startRefresh(t, "admin", ref(w.id("K"), w.id("C1"), w.id("C2")))
		w.noHiddenIDs(t, "refresh run of [K C1 C2] ledger", books)
		if total != 1 {
			t.Errorf("refresh of [K C1 C2] summary total = %d, want 1 (K only)", total)
		}

		// Library scope: every visible book of the library, no hidden copy.
		want := w.where("admin", func(r *leakRow) bool { return r.lib == w.libA })
		_, total, books = w.startRefresh(t, "admin", map[string]any{"libraryId": w.libA, "mode": "FILL_GAPS"})
		w.wantIDs(t, "refresh run of library A ledger", books, rowIDs(want))
		if total != len(want) {
			t.Errorf("refresh of library A summary total = %d, want %d", total, len(want))
		}
	})

	t.Run("queued refresh of a book hidden afterwards is skipped", func(t *testing.T) {
		ctx := context.Background()
		mgr := disabledProviders(t)
		reg, err := mgr.Registry(ctx)
		if err != nil {
			t.Fatal(err)
		}
		svc := &enrich.Service{
			DB: postgres.NewDB(w.s.pool), Store: postgres.NewBookStore(w.s.pool), Providers: mgr,
			Ledger: postgres.NewRefreshLedger(w.s.pool), Proposals: postgres.NewProposalStore(w.s.pool),
		}
		run := enrich.RefreshRun{Mode: metadata.ModeFillGaps}

		// Control: the queued item of a visible book is processed (not FAILED).
		res, err := svc.ProcessItem(ctx, enrich.ItemInput{TaskID: "leak-queued", BookID: w.id("V1"), Run: run, Registry: reg})
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome == domain.RefreshFailed || res.LibraryID != w.libA {
			t.Errorf("control: ProcessItem(V1) = outcome %v library %d, want a processed visible book", res.Outcome, res.LibraryID)
		}

		// The item queued while C1 was visible: C1 is hidden now.
		before := w.publisherOfName("C1")
		res, err = svc.ProcessItem(ctx, enrich.ItemInput{TaskID: "leak-queued", BookID: w.id("C1"), Run: run, Registry: reg})
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != domain.RefreshFailed || res.LibraryID != 0 {
			t.Errorf("ProcessItem(hidden C1) = outcome %v library %d, want FAILED with no library (skipped like a deleted book)",
				res.Outcome, res.LibraryID)
		}
		if after := w.publisherOfName("C1"); after != before {
			t.Errorf("the queued refresh changed the hidden copy: publisher %q -> %q", before, after)
		}
		var outcome string
		if err := w.s.pool.QueryRow(ctx, `SELECT outcome FROM metadata_refresh_items WHERE task_id = 'leak-queued' AND book_id = $1`,
			w.id("C1")).Scan(&outcome); err != nil || outcome == "PENDING" {
			t.Errorf("the queued item of the hidden copy is %q (%v), want a terminal outcome", outcome, err)
		}
	})
}
