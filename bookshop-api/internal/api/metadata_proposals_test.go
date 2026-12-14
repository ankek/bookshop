package api_test

// T037: the proposals routes (FR-026..FR-029; A36, A48, A75): list filters and
// sort, get, apply with per-field staleness, reject, and the audit rows.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
)

const proposalsPath = "/api/v1/metadata/proposals"

// proposalBooks scans three books into one library and returns their ids.
func proposalBooks(t *testing.T) (*server, int64, []int64) {
	t.Helper()
	s, lib := newRefreshFixture(t)
	rows, err := s.pool.Query(context.Background(), `SELECT id FROM books WHERE library_id = $1 ORDER BY id`, lib)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if len(ids) != 3 {
		t.Fatalf("fixture books = %v", ids)
	}
	return s, lib, ids
}

// seedProposal stores a publisher proposal with the real BaseHash of the
// book's current state.
func seedProposal(t *testing.T, s *server, bookID int64, score int, publisher string) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.mdSvc.Store.ReadMetadataState(ctx, tx, bookID)
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fields, _ := json.Marshal(map[string]any{
		"publisher": map[string]any{
			"current": nil, "proposed": publisher, "baseSource": "",
			"baseHash": enrich.BaseHash(st, metadata.GroupPublisher),
		},
	})
	var id int64
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO metadata_proposals (book_id, provider, external_id, match_score, fields, expires_at)
		 VALUES ($1, 'openlibrary', $2, $3, $4::jsonb, now() + interval '30 days') RETURNING id`,
		bookID, fmt.Sprintf("OL%dM", bookID), score, string(fields)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func publisherOf(t *testing.T, s *server, bookID int64) string {
	t.Helper()
	var p *string
	if err := s.pool.QueryRow(context.Background(), `SELECT publisher FROM book_metadata WHERE book_id = $1`, bookID).Scan(&p); err != nil {
		t.Fatal(err)
	}
	if p == nil {
		return ""
	}
	return *p
}

func proposalCount(t *testing.T, s *server) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM metadata_proposals`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func listIDs(t *testing.T, s *server, query string) []float64 {
	t.Helper()
	body := s.raw(s.expect(s.do(http.MethodGet, proposalsPath+query, nil), http.StatusOK))
	var ids []float64
	for _, c := range body["content"].([]any) {
		ids = append(ids, c.(map[string]any)["id"].(float64))
	}
	return ids
}

func TestMetadataProposalsListAndGet(t *testing.T) {
	s, lib, books := proposalBooks(t)
	hi := seedProposal(t, s, books[0], 90, "Hi House")
	mid := seedProposal(t, s, books[1], 75, "Mid House")
	lo := seedProposal(t, s, books[2], 60, "Lo House")
	for i, title := range []string{"Alpha", "Zulu", "Mike"} {
		if _, err := s.pool.Exec(context.Background(), `UPDATE book_metadata SET title = $2 WHERE book_id = $1`, books[i], title); err != nil {
			t.Fatal(err)
		}
	}
	f := func(ids ...int64) []float64 {
		out := make([]float64, len(ids))
		for i, id := range ids {
			out[i] = float64(id)
		}
		return out
	}
	eq := func(what string, got, want []float64) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}

	eq("default (score desc)", listIDs(t, s, ""), f(hi, mid, lo))
	eq("sort=matchScore,asc", listIDs(t, s, "?sort=matchScore,asc"), f(lo, mid, hi))
	eq("sort=title,asc", listIDs(t, s, "?sort=title,asc"), f(hi, lo, mid)) // Alpha, Mike, Zulu
	eq("minScore=70", listIDs(t, s, "?minScore=70"), f(hi, mid))
	eq("maxScore=75", listIDs(t, s, "?maxScore=75"), f(mid, lo))
	eq("libraryId", listIDs(t, s, fmt.Sprintf("?libraryId=%d", lib)), f(hi, mid, lo))
	eq("libraryId other", listIDs(t, s, "?libraryId=987654"), nil)
	eq("taskId none", listIDs(t, s, "?taskId=nope"), nil)
	eq("paged", listIDs(t, s, "?size=1&page=1"), f(mid))

	body := s.raw(s.expect(s.do(http.MethodGet, proposalsPath+"?size=1", nil), http.StatusOK))
	if body["totalElements"] != float64(3) || body["totalPages"] != float64(3) {
		t.Errorf("page envelope = %v", body)
	}

	for _, q := range []string{"?sort=bogus,asc", "?sort=matchScore,asc&sort=title,asc", "?minScore=abc", "?maxScore=101", "?libraryId=0"} {
		if rec := s.do(http.MethodGet, proposalsPath+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", q, rec.Code)
		}
	}

	got := s.raw(s.expect(s.do(http.MethodGet, fmt.Sprintf("%s/%d", proposalsPath, hi), nil), http.StatusOK))
	want := []string{"bookId", "coverUrl", "createdAt", "expiresAt", "externalId", "fields", "id", "matchScore", "provider", "taskId", "title"}
	if k := keysOf(got); strings.Join(k, ",") != strings.Join(want, ",") {
		t.Errorf("proposal keys = %v, want %v", k, want)
	}
	fld := got["fields"].([]any)[0].(map[string]any)
	if fld["field"] != "publisher" || fld["proposed"] != "Hi House" || fld["current"] != nil || fld["currentSource"] != nil {
		t.Errorf("field = %v", fld)
	}
	if got["title"] != "Alpha" || got["taskId"] != nil || got["matchScore"] != float64(90) {
		t.Errorf("proposal = %v", got)
	}

	for _, p := range []string{"/987654", "/abc"} {
		if rec := s.do(http.MethodGet, proposalsPath+p, nil); rec.Code != http.StatusNotFound || s.raw(rec)["code"] != "PROPOSAL_NOT_FOUND" {
			t.Errorf("GET %s = %d %s, want 404 PROPOSAL_NOT_FOUND", p, rec.Code, rec.Body)
		}
	}
}

func TestMetadataProposalsApplyItemsAndAudit(t *testing.T) {
	s, _, books := proposalBooks(t)
	good := seedProposal(t, s, books[0], 90, "Secret Applied House")
	stale := seedProposal(t, s, books[1], 80, "Stale House")
	if _, err := s.pool.Exec(context.Background(), `UPDATE book_metadata SET publisher = 'Edited Elsewhere' WHERE book_id = $1`, books[1]); err != nil {
		t.Fatal(err)
	}

	body := s.raw(s.expect(s.do(http.MethodPost, proposalsPath+"/apply", map[string]any{
		"items": []map[string]any{{"id": good}, {"id": stale}},
	}), http.StatusOK))
	if body["remaining"] != float64(0) {
		t.Errorf("remaining = %v, want 0", body["remaining"])
	}
	res := body["results"].([]any)
	r0, r1 := res[0].(map[string]any), res[1].(map[string]any)
	if r0["id"] != float64(good) || r0["bookId"] != float64(books[0]) || fmt.Sprint(r0["applied"]) != "[publisher]" || fmt.Sprint(r0["skipped"]) != "[]" {
		t.Errorf("applied result = %v", r0)
	}
	sk := r1["skipped"].([]any)[0].(map[string]any)
	if fmt.Sprint(r1["applied"]) != "[]" || sk["field"] != "publisher" || sk["reason"] != "CHANGED" {
		t.Errorf("stale result = %v", r1)
	}

	if got := publisherOf(t, s, books[0]); got != "Secret Applied House" {
		t.Errorf("publisher = %q, want the proposed one", got)
	}
	if got := publisherOf(t, s, books[1]); got != "Edited Elsewhere" {
		t.Errorf("stale publisher = %q, a CHANGED field must not be overwritten", got)
	}
	if n := proposalCount(t, s); n != 1 {
		t.Errorf("pending proposals = %d, want only the fully skipped one", n)
	}
	var src string
	if err := s.pool.QueryRow(context.Background(), `SELECT field_sources->>'publisher' FROM book_metadata WHERE book_id = $1`, books[0]).Scan(&src); err != nil || src != "PROVIDER:openlibrary" {
		t.Errorf("publisher source = %q (%v), want PROVIDER:openlibrary", src, err)
	}

	row := s.onlyAuditRow(auditlog.ActionMetadataProposalsApply)
	blob, _ := json.Marshal(row.Details)
	if strings.Contains(string(blob), "Secret") || strings.Contains(string(blob), "http") {
		t.Errorf("audit details leak a value: %s", blob)
	}
	for _, want := range []string{"items", "publisher", "appliedProposals", "skippedFields"} {
		if !strings.Contains(string(blob), want) {
			t.Errorf("audit details %s lack %q", blob, want)
		}
	}

	// A consumed proposal is gone for good.
	if rec := s.do(http.MethodPost, proposalsPath+"/apply", map[string]any{"items": []map[string]any{{"id": good}}}); rec.Code != http.StatusNotFound {
		t.Errorf("re-apply = %d, want 404", rec.Code)
	}
	if rows := s.auditRows(auditlog.ActionMetadataProposalsApply); len(rows) != 1 {
		t.Errorf("a failed apply wrote an audit row (%d rows)", len(rows))
	}
}

func TestMetadataProposalsApplyValidation(t *testing.T) {
	s, _, books := proposalBooks(t)
	id := seedProposal(t, s, books[0], 90, "House")

	for name, req := range map[string]map[string]any{
		"unknown field": {"items": []map[string]any{{"id": id, "fields": []string{"nope"}}}},
		"empty":         {},
		"both":          {"all": true, "items": []map[string]any{{"id": id}}},
		"bad minScore":  {"all": true, "minScore": 101},
	} {
		rec := s.do(http.MethodPost, proposalsPath+"/apply", req)
		if rec.Code != http.StatusBadRequest || s.raw(rec)["code"] != "VALIDATION_FAILED" {
			t.Errorf("%s: %d %s, want 400 VALIDATION_FAILED", name, rec.Code, rec.Body)
		}
	}

	items := make([]map[string]any, enrich.MaxProposalBatch+1)
	for i := range items {
		items[i] = map[string]any{"id": i + 1}
	}
	rec := s.do(http.MethodPost, proposalsPath+"/apply", map[string]any{"items": items})
	if rec.Code != http.StatusBadRequest || s.raw(rec)["code"] != "BULK_LIMIT_EXCEEDED" {
		t.Errorf("501 items: %d %s, want 400 BULK_LIMIT_EXCEEDED", rec.Code, rec.Body)
	}
	if n := proposalCount(t, s); n != 1 || publisherOf(t, s, books[0]) != "" {
		t.Error("a rejected request changed state")
	}
}

func TestMetadataProposalsApplyAllMinScoreAndFieldSelection(t *testing.T) {
	s, lib, books := proposalBooks(t)
	hi := seedProposal(t, s, books[0], 90, "Hi House")
	seedProposal(t, s, books[1], 60, "Lo House")

	body := s.raw(s.expect(s.do(http.MethodPost, proposalsPath+"/apply",
		map[string]any{"all": true, "minScore": 80, "libraryId": lib}), http.StatusOK))
	res := body["results"].([]any)
	if len(res) != 1 || res[0].(map[string]any)["id"] != float64(hi) || body["remaining"] != float64(0) {
		t.Fatalf("apply all = %v", body)
	}
	if publisherOf(t, s, books[0]) != "Hi House" || publisherOf(t, s, books[1]) != "" {
		t.Error("only the proposal with score >= 80 may apply")
	}
	row := s.auditRows(auditlog.ActionMetadataProposalsApply)[0]
	if blob, _ := json.Marshal(row.Details); !strings.Contains(string(blob), `"all"`) {
		t.Errorf("audit details %s lack the all mode", blob)
	}

	// Field selection: an unselected field is reported NOT_SELECTED.
	lo := listIDs(t, s, "")[0]
	body = s.raw(s.expect(s.do(http.MethodPost, proposalsPath+"/apply", map[string]any{
		"items": []map[string]any{{"id": lo, "fields": []string{"title"}}},
	}), http.StatusOK))
	sk := body["results"].([]any)[0].(map[string]any)["skipped"].([]any)[0].(map[string]any)
	if sk["field"] != "publisher" || sk["reason"] != "NOT_SELECTED" {
		t.Errorf("skipped = %v, want publisher NOT_SELECTED", sk)
	}
}

func TestMetadataProposalsReject(t *testing.T) {
	s, lib, books := proposalBooks(t)
	a := seedProposal(t, s, books[0], 90, "A House")
	b := seedProposal(t, s, books[1], 60, "B House")
	seedProposal(t, s, books[2], 40, "C House")

	if rec := s.do(http.MethodPost, proposalsPath+"/reject", map[string]any{"ids": []int64{a, 987654}}); rec.Code != http.StatusNotFound || s.raw(rec)["code"] != "PROPOSAL_NOT_FOUND" {
		t.Errorf("reject with unknown id = %d %s, want 404", rec.Code, rec.Body)
	}
	if n := proposalCount(t, s); n != 3 {
		t.Fatalf("pending = %d, a refused reject must delete nothing", n)
	}
	if rec := s.do(http.MethodPost, proposalsPath+"/reject", map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Errorf("empty reject = %d, want 400", rec.Code)
	}

	body := s.raw(s.expect(s.do(http.MethodPost, proposalsPath+"/reject", map[string]any{"ids": []int64{a}}), http.StatusOK))
	if body["rejected"] != float64(1) || proposalCount(t, s) != 2 {
		t.Errorf("reject ids = %v, left %d", body, proposalCount(t, s))
	}
	body = s.raw(s.expect(s.do(http.MethodPost, proposalsPath+"/reject",
		map[string]any{"all": true, "maxScore": 60, "libraryId": lib}), http.StatusOK))
	if body["rejected"] != float64(2) || proposalCount(t, s) != 0 {
		t.Errorf("reject all = %v, left %d", body, proposalCount(t, s))
	}
	_ = b

	rows := s.auditRows(auditlog.ActionMetadataProposalsReject)
	if len(rows) != 2 {
		t.Fatalf("reject audit rows = %d, want 2 (one per successful call)", len(rows))
	}
	var modes []string
	for _, r := range rows {
		blob, _ := json.Marshal(r.Details)
		if strings.Contains(string(blob), "House") {
			t.Errorf("audit details leak a value: %s", blob)
		}
		modes = append(modes, fmt.Sprint(r.Details["mode"]))
	}
	sort.Strings(modes)
	if strings.Join(modes, ",") != "all,ids" {
		t.Errorf("audit modes = %v", modes)
	}
}
