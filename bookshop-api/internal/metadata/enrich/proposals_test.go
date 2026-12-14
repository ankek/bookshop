package enrich_test

// T033 (TDD red): proposal apply and reject (FR-026, FR-027, SC-006; A36, A48).
//
// Proposals with a real BaseHash are produced by ProcessItem in a review run
// (the hash algorithm is the implementation's), then the book is changed or
// locked behind the proposal's back. Bulk-cap and reject tests seed rows with
// plain SQL.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

var propAdmin = &domain.User{ID: 1, Admin: true}

// seedProposal creates a pending proposal for a fresh book through a review
// run: description (empty -> "Spice.") and publisher ("Old Pub" -> "Ace").
func (e *rfEnv) seedProposal(t *testing.T, title string) (bookID, proposalID int64) {
	t.Helper()
	bookID = e.book(t, rfBook{title: title, publisher: "Old Pub"})
	e.ol.returns(rfCand(provider.OpenLibrary, "OL1M", "title", title, "description", "Spice.", "publisher", "Ace"))
	res := e.process(t, bookID, rfRun(metadata.ModeOverwrite, true, 50))
	if res.Outcome != domain.RefreshProposed || res.ProposalID == 0 {
		t.Fatalf("seed: outcome = %s proposal %d, want PROPOSED", res.Outcome, res.ProposalID)
	}
	return bookID, res.ProposalID
}

func (e *rfEnv) apply(t *testing.T, in enrich.ApplyProposalsInput) enrich.ApplyProposalsResult {
	t.Helper()
	if in.User == nil {
		in.User = propAdmin
	}
	res, err := e.svc.ApplyProposals(context.Background(), in)
	if err != nil {
		t.Fatalf("ApplyProposals: %v", err)
	}
	return res
}

func skipsOf(r enrich.ProposalApplyResult) []string {
	out := make([]string, len(r.Skipped))
	for i, s := range r.Skipped {
		out[i] = string(s.Field) + ":" + s.Reason
	}
	slices.Sort(out)
	return out
}

func (e *rfEnv) proposalCount(t *testing.T) int {
	t.Helper()
	return count(t, e.pool, `SELECT count(*) FROM metadata_proposals`)
}

func TestProposalsApplyWritesFieldsAsProviderDataAndConsumesTheProposal(t *testing.T) {
	e := newRFEnv(t)
	book, pid := e.seedProposal(t, "Dune")
	before := e.events.count()

	res := e.apply(t, enrich.ApplyProposalsInput{Items: []enrich.ProposalApplyItem{{ID: pid}}})

	if len(res.Results) != 1 || res.Results[0].ID != pid || res.Results[0].BookID != book || res.Remaining != 0 {
		t.Fatalf("result = %+v", res)
	}
	r := res.Results[0]
	if !slices.Equal(groupNames(r.Applied), []string{"description", "publisher"}) || len(r.Skipped) != 0 {
		t.Errorf("applied/skipped = %v / %v", groupNames(r.Applied), skipsOf(r))
	}
	st := e.state(t, book)
	if st.Current[metadata.GroupDescription].Str != "Spice." || st.Current[metadata.GroupPublisher].Str != "Ace" ||
		st.Sources[metadata.GroupPublisher] != metadata.Provider(provider.OpenLibrary) {
		t.Errorf("state after apply: description=%q publisher=%q source=%v",
			st.Current[metadata.GroupDescription].Str, st.Current[metadata.GroupPublisher].Str, st.Sources[metadata.GroupPublisher])
	}
	if n := e.proposalCount(t); n != 0 {
		t.Errorf("pending proposals = %d, want 0 once applied", n)
	}
	if got := e.events.count() - before; got != 1 {
		t.Errorf("BooksUpdated announcements = %d, want 1 batched call after commit", got)
	} else if last := e.events.calls[len(e.events.calls)-1]; !slices.Equal(last, []int64{e.lib, book}) {
		t.Errorf("announcement = %v, want [library, book]", last)
	}
}

func TestProposalsApplySkipsAFieldChangedSinceTheProposal(t *testing.T) { // SC-006
	e := newRFEnv(t)
	book, pid := e.seedProposal(t, "Dune")
	// Someone edits the publisher after the proposal was made (value differs,
	// not locked).
	if _, err := e.pool.Exec(context.Background(), `UPDATE book_metadata SET publisher = 'Edited Elsewhere' WHERE book_id = $1`, book); err != nil {
		t.Fatal(err)
	}

	res := e.apply(t, enrich.ApplyProposalsInput{Items: []enrich.ProposalApplyItem{{ID: pid}}})

	r := res.Results[0]
	if !slices.Equal(groupNames(r.Applied), []string{"description"}) || !slices.Equal(skipsOf(r), []string{"publisher:CHANGED"}) {
		t.Fatalf("applied %v skipped %v, want description applied and publisher skipped CHANGED", groupNames(r.Applied), skipsOf(r))
	}
	st := e.state(t, book)
	if st.Current[metadata.GroupPublisher].Str != "Edited Elsewhere" {
		t.Errorf("publisher = %q, a stale field must not be overwritten", st.Current[metadata.GroupPublisher].Str)
	}
	if st.Current[metadata.GroupDescription].Str != "Spice." {
		t.Errorf("description = %q, the fresh field must still apply", st.Current[metadata.GroupDescription].Str)
	}
}

func TestProposalsApplySkipsAFieldLockedSinceTheProposal(t *testing.T) { // SC-006
	e := newRFEnv(t)
	book, pid := e.seedProposal(t, "Dune")
	if _, err := e.pool.Exec(context.Background(), `UPDATE book_metadata SET description_locked = true WHERE book_id = $1`, book); err != nil {
		t.Fatal(err)
	}

	res := e.apply(t, enrich.ApplyProposalsInput{Items: []enrich.ProposalApplyItem{{ID: pid}}})

	r := res.Results[0]
	if !slices.Equal(groupNames(r.Applied), []string{"publisher"}) || !slices.Equal(skipsOf(r), []string{"description:LOCKED"}) {
		t.Fatalf("applied %v skipped %v, want publisher applied and description skipped LOCKED", groupNames(r.Applied), skipsOf(r))
	}
	if got := e.state(t, book).Current[metadata.GroupDescription].Str; got != "" {
		t.Errorf("description = %q, a locked group must not be written", got)
	}
}

func TestProposalsApplyFullySkippedProposalStaysPending(t *testing.T) {
	e := newRFEnv(t)
	book, pid := e.seedProposal(t, "Dune")
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE book_metadata SET description_locked = true, publisher_locked = true WHERE book_id = $1`, book); err != nil {
		t.Fatal(err)
	}
	before := e.events.count()

	res := e.apply(t, enrich.ApplyProposalsInput{Items: []enrich.ProposalApplyItem{{ID: pid}}})

	r := res.Results[0]
	if len(r.Applied) != 0 || !slices.Equal(skipsOf(r), []string{"description:LOCKED", "publisher:LOCKED"}) {
		t.Fatalf("applied %v skipped %v", groupNames(r.Applied), skipsOf(r))
	}
	if n := e.proposalCount(t); n != 1 {
		t.Errorf("pending proposals = %d, want 1 (a fully skipped proposal stays)", n)
	}
	if e.events.count() != before {
		t.Error("an apply that changed nothing announced a book update")
	}
}

func TestProposalsApplyHonoursFieldSelection(t *testing.T) {
	e := newRFEnv(t)
	book, pid := e.seedProposal(t, "Dune")

	res := e.apply(t, enrich.ApplyProposalsInput{Items: []enrich.ProposalApplyItem{{ID: pid, Fields: []metadata.Group{metadata.GroupDescription}}}})

	r := res.Results[0]
	if !slices.Equal(groupNames(r.Applied), []string{"description"}) || !slices.Equal(skipsOf(r), []string{"publisher:NOT_SELECTED"}) {
		t.Fatalf("applied %v skipped %v", groupNames(r.Applied), skipsOf(r))
	}
	if got := e.state(t, book).Current[metadata.GroupPublisher].Str; got != "Old Pub" {
		t.Errorf("publisher = %q, an unselected field must not change", got)
	}
}

func TestProposalsApplyReportsAnExpiredProposalPerField(t *testing.T) {
	e := newRFEnv(t)
	book, pid := e.seedProposal(t, "Dune")
	if _, err := e.pool.Exec(context.Background(), `UPDATE metadata_proposals SET expires_at = now() - interval '1 day' WHERE id = $1`, pid); err != nil {
		t.Fatal(err)
	}

	res := e.apply(t, enrich.ApplyProposalsInput{Items: []enrich.ProposalApplyItem{{ID: pid}}})

	r := res.Results[0]
	if len(r.Applied) != 0 || !slices.Equal(skipsOf(r), []string{"description:EXPIRED", "publisher:EXPIRED"}) {
		t.Fatalf("applied %v skipped %v, want everything skipped EXPIRED", groupNames(r.Applied), skipsOf(r))
	}
	if got := e.state(t, book).Current[metadata.GroupDescription].Str; got != "" {
		t.Errorf("description = %q, an expired proposal must not apply", got)
	}
}

func TestProposalsApplyUnknownOrInvisibleIsNotFoundForTheWholeRequest(t *testing.T) {
	e := newRFEnv(t)
	book, pid := e.seedProposal(t, "Dune")
	otherLib, err := insertLib(e, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	stranger := &domain.User{ID: 9, LibraryIDs: []int64{otherLib}}

	for name, in := range map[string]enrich.ApplyProposalsInput{
		"unknown id":       {User: propAdmin, Items: []enrich.ProposalApplyItem{{ID: pid}, {ID: 987654}}},
		"invisible (A36)":  {User: stranger, Items: []enrich.ProposalApplyItem{{ID: pid}}},
		"invisible in mix": {User: &domain.User{ID: 8, LibraryIDs: []int64{e.lib}}, Items: []enrich.ProposalApplyItem{{ID: pid}, {ID: 987654}}},
	} {
		_, err := e.svc.ApplyProposals(context.Background(), in)
		if !errors.Is(err, enrich.ErrProposalNotFound) {
			t.Errorf("%s: err = %v, want ErrProposalNotFound", name, err)
		}
	}
	if got := e.state(t, book).Current[metadata.GroupDescription].Str; got != "" {
		t.Errorf("description = %q, a 404 request must apply nothing", got)
	}
	if n := e.proposalCount(t); n != 1 {
		t.Errorf("pending proposals = %d, want 1", n)
	}
}

func insertLib(e *rfEnv, name string) (int64, error) {
	var id int64
	err := e.pool.QueryRow(context.Background(), `INSERT INTO libraries (name) VALUES ($1) RETURNING id`, name).Scan(&id)
	return id, err
}

func TestProposalsApplyRejectsMoreThan500Items(t *testing.T) {
	e := newRFEnv(t)
	items := make([]enrich.ProposalApplyItem, enrich.MaxProposalBatch+1)
	for i := range items {
		items[i] = enrich.ProposalApplyItem{ID: int64(i + 1)}
	}
	_, err := e.svc.ApplyProposals(context.Background(), enrich.ApplyProposalsInput{User: propAdmin, Items: items})
	if !errors.Is(err, enrich.ErrBulkLimitExceeded) {
		t.Errorf("err = %v, want ErrBulkLimitExceeded", err)
	}
}

// seedRawProposals bulk-inserts n books in a library, each with a proposal
// whose score is score(i). The BaseHash is bogus, so applying them skips
// fields; the tests using this only look at counts and ordering.
func (e *rfEnv) seedRawProposals(t *testing.T, lib int64, n int, score func(i int) int) []int64 {
	t.Helper()
	ctx := context.Background()
	rows, err := e.pool.Query(ctx, `INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, $2) RETURNING id`, lib, n)
	if err != nil {
		t.Fatal(err)
	}
	var books []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		books = append(books, id)
	}
	rows.Close()
	var ids []int64
	for i, b := range books {
		if _, err := e.pool.Exec(ctx, `INSERT INTO book_metadata (book_id, title) VALUES ($1, $2)`, b, fmt.Sprintf("Raw %03d", i)); err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := e.pool.QueryRow(ctx,
			`INSERT INTO metadata_proposals (book_id, provider, external_id, match_score, fields, expires_at)
			 VALUES ($1, 'openlibrary', $2, $3, $4::jsonb, now() + interval '30 days') RETURNING id`,
			b, fmt.Sprintf("OL%dM", i), score(i),
			`{"description":{"current":null,"proposed":"x","baseSource":"EMBEDDED","baseHash":"bogus"}}`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestProposalsApplyAllProcessesAtMost500ByScoreAndReportsRemaining(t *testing.T) { // A48
	e := newRFEnv(t)
	ids := e.seedRawProposals(t, e.lib, 501, func(i int) int { return 50 + i%51 }) // 50..100

	res := e.apply(t, enrich.ApplyProposalsInput{All: true, MinScore: 50})

	if len(res.Results) != enrich.MaxProposalBatch || res.Remaining != 1 {
		t.Fatalf("results = %d remaining = %d, want 500 and 1", len(res.Results), res.Remaining)
	}
	done := map[int64]bool{}
	for _, r := range res.Results {
		done[r.ID] = true
	}
	var left int64
	for _, id := range ids {
		if !done[id] {
			left = id
		}
	}
	var score int
	if err := e.pool.QueryRow(context.Background(), `SELECT match_score FROM metadata_proposals WHERE id = $1`, left).Scan(&score); err != nil {
		t.Fatal(err)
	}
	var min int
	if err := e.pool.QueryRow(context.Background(), `SELECT min(match_score) FROM metadata_proposals`).Scan(&min); err != nil {
		t.Fatal(err)
	}
	if score != min {
		t.Errorf("the unprocessed proposal has score %d, want the lowest (%d): processing is score-descending", score, min)
	}
}

func TestProposalsApplyAllMinScoreFiltersAndWithinCapHasNoRemaining(t *testing.T) {
	e := newRFEnv(t)
	e.seedRawProposals(t, e.lib, 6, func(i int) int { return 40 + i*10 }) // 40,50,60,70,80,90

	res := e.apply(t, enrich.ApplyProposalsInput{All: true, MinScore: 70})

	if len(res.Results) != 3 || res.Remaining != 0 {
		t.Errorf("results = %d remaining = %d, want the 3 proposals with score >= 70 and none remaining", len(res.Results), res.Remaining)
	}
}

func TestProposalsRejectByIDsDeletesAndCounts(t *testing.T) {
	e := newRFEnv(t)
	ids := e.seedRawProposals(t, e.lib, 3, func(i int) int { return 60 + i })

	n, err := e.svc.RejectProposals(context.Background(), enrich.RejectProposalsInput{User: propAdmin, IDs: ids[:2]})
	if err != nil {
		t.Fatalf("RejectProposals: %v", err)
	}
	if n != 2 || e.proposalCount(t) != 1 {
		t.Errorf("rejected %d, left %d; want 2 and 1", n, e.proposalCount(t))
	}
}

func TestProposalsRejectUnknownOrInvisibleIDRejectsNothing(t *testing.T) {
	e := newRFEnv(t)
	ids := e.seedRawProposals(t, e.lib, 2, func(i int) int { return 60 })
	otherLib, err := insertLib(e, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}

	_, err = e.svc.RejectProposals(context.Background(), enrich.RejectProposalsInput{User: propAdmin, IDs: []int64{ids[0], 987654}})
	if !errors.Is(err, enrich.ErrProposalNotFound) {
		t.Errorf("unknown id: err = %v, want ErrProposalNotFound", err)
	}
	_, err = e.svc.RejectProposals(context.Background(), enrich.RejectProposalsInput{
		User: &domain.User{ID: 9, LibraryIDs: []int64{otherLib}}, IDs: ids[:1],
	})
	if !errors.Is(err, enrich.ErrProposalNotFound) {
		t.Errorf("invisible id: err = %v, want ErrProposalNotFound (A36)", err)
	}
	if n := e.proposalCount(t); n != 2 {
		t.Errorf("pending proposals = %d, want 2 (nothing rejected)", n)
	}
}

func TestProposalsRejectAllFilteredByMaxScoreAndLibrary(t *testing.T) {
	e := newRFEnv(t)
	other, err := insertLib(e, "other")
	if err != nil {
		t.Fatal(err)
	}
	e.seedRawProposals(t, e.lib, 4, func(i int) int { return 50 + i*10 }) // 50,60,70,80
	e.seedRawProposals(t, other, 2, func(i int) int { return 55 })

	max := 60
	n, err := e.svc.RejectProposals(context.Background(), enrich.RejectProposalsInput{User: propAdmin, All: true, MaxScore: &max, LibraryID: &e.lib})
	if err != nil {
		t.Fatalf("RejectProposals: %v", err)
	}
	if n != 2 || e.proposalCount(t) != 4 {
		t.Errorf("rejected %d, left %d; want the 2 in-library proposals with score <= 60 gone, 4 left", n, e.proposalCount(t))
	}

	n, err = e.svc.RejectProposals(context.Background(), enrich.RejectProposalsInput{User: propAdmin, All: true})
	if err != nil || n != 4 || e.proposalCount(t) != 0 {
		t.Errorf("reject all = %d (%v), left %d; want 4 and 0", n, err, e.proposalCount(t))
	}
}
