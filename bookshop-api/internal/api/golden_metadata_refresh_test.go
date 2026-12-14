package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
)

// T038: wire shapes of the refresh start and the proposals routes (FR-026..
// FR-029). The 202 body is read while the worker races it, so only status and
// progress values are normalized (their keys stay pinned).

func TestGoldenMetadataRefreshStart(t *testing.T) {
	s, lib := newRefreshFixture(t)

	rec := s.expect(s.do(http.MethodPost, refreshPath, map[string]any{"libraryId": lib, "mode": "FILL_GAPS"}), http.StatusAccepted)
	var task map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	id, _ := task["id"].(string)
	switch task["status"] {
	case "QUEUED", "RUNNING", "COMPLETED":
	default:
		t.Errorf("status = %v", task["status"])
	}
	// Racing fields: only their keys are pinned.
	for _, k := range []string{"status", "finishedAt", "error"} {
		if _, ok := task[k]; !ok {
			t.Errorf("task lacks %q", k)
		}
		task[k] = "<" + k + ">"
	}
	if p, ok := task["progress"].(map[string]any); ok {
		for k := range p {
			p[k] = "<" + k + ">"
		}
	}
	norm, _ := json.Marshal(task)
	assertGolden(t, "metadata-refresh-task", norm)
	waitTask(t, s, id)
}

func TestGoldenMetadataRefreshAlreadyRunning(t *testing.T) {
	s, lib := newRefreshFixture(t)
	if _, err := s.pool.Exec(context.Background(),
		`INSERT INTO tasks (id, type, status) VALUES ('rf-active', 'METADATA_REFRESH', 'RUNNING')`); err != nil {
		t.Fatal(err)
	}
	rec := s.expect(s.do(http.MethodPost, refreshPath, map[string]any{"libraryId": lib, "mode": "FILL_GAPS"}), http.StatusConflict)
	assertGolden(t, "error-metadata-refresh-already-running", rec.Body.Bytes())
}

func TestGoldenMetadataProposals(t *testing.T) {
	s, _, books := proposalBooks(t)
	a := seedProposal(t, s, books[0], 90, "Alpha House")
	b := seedProposal(t, s, books[1], 75, "Beta House")
	c := seedProposal(t, s, books[2], 60, "Gamma House")

	rec := s.expect(s.do(http.MethodGet, proposalsPath, nil), http.StatusOK)
	assertGolden(t, "metadata-proposals-page", rec.Body.Bytes())

	rec = s.expect(s.do(http.MethodGet, fmt.Sprintf("%s/%d", proposalsPath, a), nil), http.StatusOK)
	assertGolden(t, "metadata-proposal", rec.Body.Bytes())

	rec = s.expect(s.do(http.MethodGet, proposalsPath+"/987654", nil), http.StatusNotFound)
	assertGolden(t, "error-proposal-not-found", rec.Body.Bytes())

	items := make([]map[string]any, enrich.MaxProposalBatch+1)
	for i := range items {
		items[i] = map[string]any{"id": i + 1}
	}
	rec = s.expect(s.do(http.MethodPost, proposalsPath+"/apply", map[string]any{"items": items}), http.StatusBadRequest)
	assertGolden(t, "error-bulk-limit-exceeded", rec.Body.Bytes())

	// One applies, one is stale (CHANGED), so both result shapes are pinned.
	if _, err := s.pool.Exec(context.Background(), `UPDATE book_metadata SET publisher = 'Edited Elsewhere' WHERE book_id = $1`, books[1]); err != nil {
		t.Fatal(err)
	}
	rec = s.expect(s.do(http.MethodPost, proposalsPath+"/apply", map[string]any{
		"items": []map[string]any{{"id": a}, {"id": b}},
	}), http.StatusOK)
	assertGolden(t, "metadata-proposals-apply", rec.Body.Bytes())

	rec = s.expect(s.do(http.MethodPost, proposalsPath+"/reject", map[string]any{"ids": []int64{c}}), http.StatusOK)
	assertGolden(t, "metadata-proposals-reject", rec.Body.Bytes())
}
