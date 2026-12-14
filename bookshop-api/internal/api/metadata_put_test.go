package api_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// T013: PUT /books/{id}/metadata (contracts/metadata-rest.md). Each top-level
// test owns one live server (a second fixture in one Go test steals the River
// scan job).

// putFixture is a server with one scanned book.
func newPutFixture(t *testing.T) (*server, int64) {
	t.Helper()
	s := newServer(t).asAdmin()
	writeEPUBWith(t, s.root, "put/alpha.epub", "Put Alpha", "Ann One")
	s.scan(s.createLibrary("Put Library"))
	return s, s.firstBookIDNoScan()
}

// firstBookIDNoScan returns the id of the first listed book.
func (s *server) firstBookIDNoScan() int64 {
	s.t.Helper()
	var page struct {
		Content []struct {
			ID int64 `json:"id"`
		} `json:"content"`
	}
	s.decode(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK), &page)
	if len(page.Content) == 0 {
		s.t.Fatal("no books")
	}
	return page.Content[0].ID
}

func putPath(id int64) string { return fmt.Sprintf("/api/v1/books/%d/metadata", id) }

// meta returns the "metadata" object of the book resource.
func (s *server) meta(id int64) map[string]any {
	s.t.Helper()
	rec := s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", id), nil), http.StatusOK)
	return s.raw(rec)["metadata"].(map[string]any)
}

func sources(m map[string]any) map[string]any { return m["fieldSources"].(map[string]any) }

func TestMetadataPutEditing(t *testing.T) {
	s, id := newPutFixture(t)

	// Partial edit: only the sent keys change; each changed group is MANUAL and
	// auto-locked; the response is the full book.
	rec := s.expect(s.do(http.MethodPut, putPath(id), map[string]any{
		"publisher": "Manual House", "subtitle": "A Subtitle", "pageCount": 321,
		"tags": []string{"keep", "Keep", "other"},
	}), http.StatusOK)
	body := s.raw(rec)
	m := body["metadata"].(map[string]any)
	if body["id"] != float64(id) || m["title"] != "Put Alpha" {
		t.Errorf("response is not the full book: %v", body)
	}
	if m["publisher"] != "Manual House" || m["subtitle"] != "A Subtitle" || m["pageCount"] != float64(321) {
		t.Errorf("values not written: %v", m)
	}
	if got := m["tags"].([]any); len(got) != 2 {
		t.Errorf("tags = %v, want de-duplicated to 2", got)
	}
	for _, k := range []string{"publisherLocked", "subtitleLocked", "pageCountLocked", "tagsLocked"} {
		if m[k] != true {
			t.Errorf("%s = %v, want true (auto-lock)", k, m[k])
		}
	}
	if m["titleLocked"] != false || m["authorsLocked"] != false {
		t.Errorf("untouched groups were locked: %v", m)
	}
	for _, k := range []string{"publisher", "subtitle", "pageCount", "tags"} {
		if sources(m)[k] != "MANUAL" {
			t.Errorf("fieldSources[%s] = %v, want MANUAL", k, sources(m)[k])
		}
	}
	if m["authors"].([]any)[0] != "Ann One" {
		t.Errorf("authors changed: %v", m["authors"])
	}

	// null clears; "" clears too; absent leaves alone.
	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"publisher": nil, "subtitle": ""}), http.StatusOK)
	m = s.raw(rec)["metadata"].(map[string]any)
	if m["publisher"] != nil || m["subtitle"] != nil {
		t.Errorf("clear failed: publisher=%v subtitle=%v", m["publisher"], m["subtitle"])
	}
	if m["pageCount"] != float64(321) {
		t.Errorf("absent key changed pageCount: %v", m["pageCount"])
	}
	if sources(m)["publisher"] != nil {
		t.Errorf("cleared group still has a source: %v", sources(m)["publisher"])
	}
	// A cleared group is still locked: the curator cleared it on purpose.
	if m["publisherLocked"] != true {
		t.Errorf("cleared group lost its lock")
	}

	// A locked field can be edited manually and stays locked (A31).
	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"title": "Put Alpha Edited"}), http.StatusOK)
	m = s.raw(rec)["metadata"].(map[string]any)
	if m["titleLocked"] != true {
		t.Fatalf("title not auto-locked")
	}
	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"title": "Put Alpha Edited Again"}), http.StatusOK)
	m = s.raw(rec)["metadata"].(map[string]any)
	if m["title"] != "Put Alpha Edited Again" || m["titleLocked"] != true {
		t.Errorf("manual edit of a locked field: title=%v locked=%v", m["title"], m["titleLocked"])
	}

	// Lock-only request: locks change, no value or provenance changes.
	before := s.meta(id)
	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"titleLocked": false, "descriptionLocked": true, "coverLocked": true}), http.StatusOK)
	m = s.raw(rec)["metadata"].(map[string]any)
	if m["titleLocked"] != false || m["descriptionLocked"] != true || m["coverLocked"] != true {
		t.Errorf("lock-only: %v", m)
	}
	if m["title"] != before["title"] || m["description"] != before["description"] {
		t.Errorf("lock-only changed values")
	}
	if fmt.Sprint(sources(m)) != fmt.Sprint(sources(before)) {
		t.Errorf("lock-only changed provenance: %v -> %v", sources(before), sources(m))
	}

	// Explicit lock boolean wins over the auto-lock.
	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"language": "de", "languageLocked": false}), http.StatusOK)
	m = s.raw(rec)["metadata"].(map[string]any)
	if m["language"] != "de" || m["languageLocked"] != false || sources(m)["language"] != "MANUAL" {
		t.Errorf("explicit lock: language=%v locked=%v source=%v", m["language"], m["languageLocked"], sources(m)["language"])
	}

	// Series is assembled from three keys; a lone number keeps the stored name.
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"seriesName": "Saga", "seriesNumber": 2.5, "seriesTotal": 9}), http.StatusOK)
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"seriesNumber": 3}), http.StatusOK)
	m = s.meta(id)
	if m["seriesName"] != "Saga" || m["seriesNumber"] != float64(3) || m["seriesTotal"] != float64(9) || m["seriesLocked"] != true {
		t.Errorf("series: %v", m)
	}

	// ISBN-10 is stored as its ISBN-13.
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"isbn10": "0-306-40615-2"}), http.StatusOK)
	m = s.meta(id)
	if m["isbn13"] != "9780306406157" {
		t.Errorf("isbn13 = %v", m["isbn13"])
	}

	// An equal value is not a change: nothing new locks (a fresh group).
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"subtitle": nil}), http.StatusOK)
	if m = s.meta(id); m["subtitleLocked"] != true {
		t.Errorf("subtitle lock vanished")
	}
}

func TestMetadataPutValidation(t *testing.T) {
	s, id := newPutFixture(t)
	before := s.meta(id)
	rowsBefore := len(s.auditRows(auditlog.ActionMetadataUpdate))

	tests := []struct {
		name string
		body map[string]any
		want string // a detail prefix
	}{
		{"title null", map[string]any{"title": nil}, "title: must not be null"},
		{"title blank", map[string]any{"title": "   "}, "title: "},
		{"bad isbn", map[string]any{"isbn13": "9780306406158"}, "isbn13: "},
		{"bad language", map[string]any{"language": "not a tag!"}, "language: "},
		{"bad date", map[string]any{"publishedDate": "yesterday"}, "publishedDate: "},
		{"negative pages", map[string]any{"pageCount": -1}, "pageCount: "},
		{"empty list entry", map[string]any{"tags": []string{"a", " "}}, "tags: "},
		{"series number without name", map[string]any{"seriesNumber": 4}, "seriesName: "},
		{"lock not boolean", map[string]any{"titleLocked": nil}, "titleLocked: "},
		{"unknown key", map[string]any{"colour": "red"}, "colour: unknown field"},
		{"read-only key fieldSources", map[string]any{"fieldSources": map[string]any{}}, "fieldSources: unknown field"},
		{"read-only key allLocked", map[string]any{"allLocked": true}, "allLocked: unknown field"},
		{"read-only key metadataMatchScore", map[string]any{"metadataMatchScore": 1}, "metadataMatchScore: unknown field"},
		{"read-only key externalIds", map[string]any{"externalIds": map[string]any{}}, "externalIds: unknown field"},
		{"read-only key coverUpdatedAt", map[string]any{"coverUpdatedAt": "2020-01-01T00:00:00Z"}, "coverUpdatedAt: unknown field"},
		// T028: `source` is accepted; its own shape is still validated.
		{"source without provider", map[string]any{"source": map[string]any{"externalId": "OL1M"}}, "source.provider: "},
		{"source without externalId", map[string]any{"source": map[string]any{"provider": "openlibrary"}}, "source.externalId: "},
		{"source unknown key", map[string]any{"source": map[string]any{"provider": "openlibrary", "externalId": "OL1M", "score": 1}}, "score: unknown field"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// A valid key rides along: the whole request is rejected.
			body := map[string]any{"publisher": "Must Not Land"}
			maps.Copy(body, tc.body)
			rec := s.do(http.MethodPut, putPath(id), body)
			wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", tc.name)
			details, _ := s.raw(rec)["details"].([]any)
			found := false
			for _, d := range details {
				if str, _ := d.(string); len(str) >= len(tc.want) && str[:len(tc.want)] == tc.want {
					found = true
				}
			}
			if !found {
				t.Errorf("details %v lack %q", details, tc.want)
			}
		})
	}

	if after := s.meta(id); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("a rejected request changed the book:\n%v\n%v", before, after)
	}
	if rows := len(s.auditRows(auditlog.ActionMetadataUpdate)); rows != rowsBefore {
		t.Errorf("rejected requests wrote %d audit rows", rows-rowsBefore)
	}

	// A malformed body is 400 too.
	rec := s.do(http.MethodPut, putPath(id), "not an object")
	wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "string body")

	// Several problems are all reported, in a stable order.
	rec = s.do(http.MethodPut, putPath(id), map[string]any{"pageCount": -1, "title": nil, "language": "x y"})
	wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "multiple")
	details := s.raw(rec)["details"].([]any)
	if len(details) != 3 {
		t.Errorf("details = %v, want 3 entries", details)
	}
	keys := make([]string, len(details))
	for i, d := range details {
		keys[i] = d.(string)
	}
	if !sort.StringsAreSorted(keys[:1]) || keys[0][:5] != "title" {
		t.Errorf("details not in wire order: %v", keys)
	}
}

func TestMetadataPutAccess(t *testing.T) {
	s, id := newPutFixture(t)
	addPermUser(t, s, "viewer", "")
	addPermUser(t, s, "editor", domain.PermEditMetadata)
	viewer, editor := s.as("viewer"), s.as("editor")

	wantMetadataError(t, viewer, viewer.do(http.MethodPut, putPath(id), map[string]any{"publisher": "X"}),
		http.StatusForbidden, "FORBIDDEN", "viewer")
	// An editor with no library assignment sees no book at all.
	wantMetadataError(t, editor, editor.do(http.MethodPut, putPath(id), map[string]any{"publisher": "X"}),
		http.StatusNotFound, "BOOK_NOT_FOUND", "editor without the library")
	wantMetadataError(t, s, s.do(http.MethodPut, putPath(987654), map[string]any{"publisher": "X"}),
		http.StatusNotFound, "BOOK_NOT_FOUND", "unknown book")
	wantMetadataError(t, s, s.do(http.MethodPut, "/api/v1/books/abc/metadata", map[string]any{"publisher": "X"}),
		http.StatusNotFound, "BOOK_NOT_FOUND", "non-numeric id")
	if m := s.meta(id); m["publisher"] != nil {
		t.Errorf("a refused request wrote: %v", m["publisher"])
	}
}

// READ_ONLY_STORAGE does not gate a metadata edit: nothing writes under /library.
func TestMetadataPutReadOnlyStorage(t *testing.T) {
	s := newServerStorage(t, true, nil, nil, nil, nil).asAdmin()
	writeEPUBWith(t, s.root, "ro/alpha.epub", "Read Only Alpha", "Ann One")
	s.scan(s.createLibrary("RO Library"))
	id := s.firstBookIDNoScan()

	rec := s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"publisher": "Read Only House"}), http.StatusOK)
	if got := s.raw(rec)["metadata"].(map[string]any)["publisher"]; got != "Read Only House" {
		t.Errorf("publisher = %v", got)
	}
}

// Exactly one METADATA_UPDATE row per accepted request, carrying field names
// and lock changes but never values.
func TestMetadataPutAudit(t *testing.T) {
	s, id := newPutFixture(t)

	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{
		"description": "Top secret synopsis", "authors": []string{"New Author"}, "tagsLocked": true,
	}), http.StatusOK)
	e := s.onlyAuditRow(auditlog.ActionMetadataUpdate)
	d := e.Details
	if d["bookId"] != float64(id) || d["source"] != "MANUAL" {
		t.Errorf("details = %v", d)
	}
	if fmt.Sprint(d["fields"]) != "[authors description]" {
		t.Errorf("fields = %v", d["fields"])
	}
	if fmt.Sprint(d["locks"]) != "[authors:locked description:locked tags:locked]" {
		t.Errorf("locks = %v", d["locks"])
	}
	if containsAny(fmt.Sprint(d), "Top secret", "New Author") {
		t.Errorf("details carry a value: %v", d)
	}

	// A request that changes nothing is still one row (the call happened).
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{}), http.StatusOK)
	if rows := s.auditRows(auditlog.ActionMetadataUpdate); len(rows) != 2 {
		t.Errorf("rows = %d, want 2", len(rows))
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
	}
	return false
}

// PUT p95 smoke (NFR-01, < 300 ms). Not a benchmark: it fails only on a gross
// regression such as an accidental per-request scan.
func TestMetadataPutP95Smoke(t *testing.T) {
	s, id := newPutFixture(t)
	const n = 40
	lat := make([]time.Duration, 0, n)
	for i := range n {
		start := time.Now()
		rec := s.do(http.MethodPut, putPath(id), map[string]any{"publisher": fmt.Sprintf("House %d", i), "tags": []string{"t", fmt.Sprint(i)}})
		lat = append(lat, time.Since(start))
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	slices.Sort(lat)
	p95 := lat[(n*95)/100]
	t.Logf("PUT p95 = %v (max %v)", p95, lat[n-1])
	if limit := 300 * time.Millisecond; p95 >= limit {
		t.Errorf("PUT p95 = %v, want < %v", p95, limit)
	}
}
