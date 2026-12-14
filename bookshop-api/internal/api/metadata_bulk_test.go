package api_test

// T043: POST /books/metadata/bulk-edit (FR-030..FR-032; A29, A33): all or
// nothing, idempotence, locks, 400/403/404, one audit row, batched push.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
)

const bulkPath = "/api/v1/books/metadata/bulk-edit"

// bulkEvents records the BooksUpdated calls.
type bulkEvents struct {
	mu    sync.Mutex
	calls [][]int64 // libraryID, ids...
}

func (e *bulkEvents) BooksUpdated(_ context.Context, lib int64, ids ...int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, append([]int64{lib}, ids...))
}
func (e *bulkEvents) snapshot() [][]int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([][]int64(nil), e.calls...)
}

func TestMetadataBulkEdit(t *testing.T) {
	s, lib, books := proposalBooks(t)
	ev := &bulkEvents{}
	s.mdSvc.Events = ev

	// Success: set + add + remove + locks over three books.
	body := map[string]any{
		"bookIds": books,
		"set":     map[string]any{"publisher": "Bulk House", "language": "en"},
		"add":     map[string]any{"tags": []string{"Fresh", "fresh"}, "categories": []string{"Sci-Fi"}},
		"remove":  map[string]any{"authors": []string{" ann ONE "}},
		"locks":   map[string]any{"coverLocked": true},
	}
	rec := s.expect(s.do(http.MethodPost, bulkPath, body), http.StatusOK)
	assertGolden(t, "metadata-bulk-edit", rec.Body.Bytes())

	for _, id := range books {
		m := s.meta(id)
		if m["publisher"] != "Bulk House" || m["publisherLocked"] != true || m["coverLocked"] != true || m["tagsLocked"] != true {
			t.Errorf("book %d metadata = %v", id, m)
		}
		src := sources(m)
		if src["publisher"] != "MANUAL" || src["tags"] != "MANUAL" || src["categories"] != "MANUAL" {
			t.Errorf("book %d sources = %v", id, src)
		}
		if tags, _ := m["tags"].([]any); len(tags) != 1 || tags[0] != "Fresh" {
			t.Errorf("book %d tags = %v, want [Fresh]", id, m["tags"])
		}
	}
	// "Ann One" was removed (case-insensitive, padded) from the two books that had it, not from Bob Two's.
	for _, id := range books {
		a := s.meta(id)["authors"].([]any)
		if s.meta(id)["title"] == "Refresh Three" { // Bob Two only
			if len(a) != 1 || a[0] != "Bob Two" {
				t.Errorf("authors of the book without the removed value = %v", a)
			}
		} else if len(a) != 0 {
			t.Errorf("book %d authors after remove = %v", id, a)
		}
	}

	// One audit row, counts and field names only.
	row := s.onlyAuditRow(auditlog.ActionMetadataBulkEdit)
	blob, _ := json.Marshal(row.Details)
	for _, bad := range []string{"Bulk House", "Fresh", "Sci-Fi", "Ann", "bookIds"} {
		if strings.Contains(string(blob), bad) {
			t.Errorf("METADATA_BULK_EDIT details leak %q: %s", bad, blob)
		}
	}
	for _, want := range []string{"books", "updated", "publisher", "tags", "cover", "MANUAL"} {
		if !strings.Contains(string(blob), want) {
			t.Errorf("METADATA_BULK_EDIT details %s lack %q", blob, want)
		}
	}

	// Push: one batched call for the library, after the commit.
	calls := ev.snapshot()
	if len(calls) != 1 || calls[0][0] != lib || len(calls[0]) != 1+len(books) {
		t.Errorf("announcements = %v, want one call with all %d books of library %d", calls, len(books), lib)
	}

	// Idempotence: the same request again changes nothing and stays quiet.
	rec = s.expect(s.do(http.MethodPost, bulkPath, body), http.StatusOK)
	if got := s.raw(rec)["updated"]; got != float64(0) {
		t.Errorf("repeat updated = %v, want 0", got)
	}
	if len(ev.snapshot()) != 1 {
		t.Errorf("a no-op repeat announced: %v", ev.snapshot())
	}
	if n := len(s.auditRows(auditlog.ActionMetadataBulkEdit)); n != 2 {
		t.Errorf("audit rows after the repeat = %d, want one per request", n)
	}

	// Lock-only request is allowed and clears nothing else.
	rec = s.expect(s.do(http.MethodPost, bulkPath, map[string]any{
		"bookIds": books[:1], "locks": map[string]any{"titleLocked": true},
	}), http.StatusOK)
	if got := s.raw(rec)["updated"]; got != float64(1) {
		t.Errorf("lock-only updated = %v, want 1", got)
	}
	if m := s.meta(books[0]); m["titleLocked"] != true || m["publisher"] != "Bulk House" {
		t.Errorf("lock-only result = %v", m)
	}
}

func TestMetadataBulkEditErrors(t *testing.T) {
	s, _, books := proposalBooks(t)
	fingerprint := func() string {
		var out strings.Builder
		rows, err := s.pool.Query(context.Background(),
			`SELECT book_id, coalesce(publisher,''), tags_locked, field_sources::text FROM book_metadata ORDER BY book_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var pub, src string
			var locked bool
			if err := rows.Scan(&id, &pub, &locked, &src); err != nil {
				t.Fatal(err)
			}
			out.WriteString(fmt.Sprintf("%d|%s|%v|%s\n", id, pub, locked, src))
		}
		return out.String()
	}
	before := fingerprint()
	set := map[string]any{"publisher": "Nope"}

	// 400 BULK_LIMIT_EXCEEDED over 500 ids (own golden: the message names books).
	ids := make([]int64, 501)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	rec := s.expect(s.do(http.MethodPost, bulkPath, map[string]any{"bookIds": ids, "set": set}), http.StatusBadRequest)
	wantMetadataError(t, s, rec, http.StatusBadRequest, "BULK_LIMIT_EXCEEDED", "501 ids")
	assertGolden(t, "error-bulk-edit-limit-exceeded", rec.Body.Bytes())

	// 400 VALIDATION_FAILED: shape and values, before any id lookup.
	for name, req := range map[string]map[string]any{
		"no ids":        {"bookIds": []int64{}, "set": set},
		"no change":     {"bookIds": books},
		"bad value":     {"bookIds": books, "set": map[string]any{"pageCount": -1}},
		"unknown key":   {"bookIds": books, "set": map[string]any{"bogus": 1}},
		"unknown block": {"bookIds": books, "replace": set},
		"bad lock":      {"bookIds": books, "locks": map[string]any{"tagsLocked": "yes"}},
		"set and add":   {"bookIds": books, "set": map[string]any{"tags": []string{"a"}}, "add": map[string]any{"tags": []string{"b"}}},
		"unknown id":    {"bookIds": []int64{books[0], 999_999_999}, "set": map[string]any{"pageCount": -1}},
	} {
		rec := s.do(http.MethodPost, bulkPath, req)
		wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", name)
	}

	// 404 BOOK_NOT_FOUND for one unknown id; nothing changed.
	rec = s.do(http.MethodPost, bulkPath, map[string]any{"bookIds": append([]int64{999_999_999}, books...), "set": set})
	wantMetadataError(t, s, rec, http.StatusNotFound, "BOOK_NOT_FOUND", "unknown id")

	// 403 without CAN_BULK_EDIT, even for CAN_EDIT_METADATA.
	addPermUser(t, s, "justeditor", domain.PermEditMetadata)
	ed := s.as("justeditor")
	wantMetadataError(t, ed, ed.do(http.MethodPost, bulkPath, map[string]any{"bookIds": books, "set": set}), http.StatusForbidden, "FORBIDDEN", "editor")

	if after := fingerprint(); after != before {
		t.Errorf("a rejected bulk edit changed data:\n%s\n%s", before, after)
	}
	if n := len(s.auditRows(auditlog.ActionMetadataBulkEdit)); n != 0 {
		t.Errorf("failed requests wrote %d METADATA_BULK_EDIT rows", n)
	}
}
