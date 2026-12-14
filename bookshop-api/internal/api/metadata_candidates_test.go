package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/googlebooks"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/openlibrary"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// T028: POST /books/{id}/metadata/candidates and PUT …/metadata with `source`
// (contracts/metadata-rest.md). Providers are the real adapters over replay
// servers that serve only the T026/T027 fixtures; every transport dials
// loopback only, so no test reaches a live host (FR-016).

const (
	olTestdata = "../metadata/provider/openlibrary/testdata/"
	gbTestdata = "../metadata/provider/googlebooks/testdata/"

	foxISBN = "9780140328721"
	foxOLID = "OL7353617M"
	gbID    = "hbT1kQAAQBAJ"
)

// noLiveProviders is the default provider manager of every test server: real
// adapters at their real base URLs behind a dialer that fails the test on any
// non-loopback connection. A test that needs answers swaps in replayProviders.
func noLiveProviders(t *testing.T) *provider.Manager {
	t.Helper()
	return provider.NewManager(provider.ManagerOptions{
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: openlibrary.NewFactory(openlibrary.Options{}),
			provider.GoogleBooks: googlebooks.NewFactory(googlebooks.Options{}),
		},
		HTTP: provider.HTTPOptions{Base: providertest.Transport(t)},
	})
}

// replay is a provider manager over two replay servers, with switchable
// enablement.
type replay struct {
	mgr    *provider.Manager
	ol, gb *providertest.Server

	mu       sync.Mutex
	disabled map[string]bool
}

func newReplay(t *testing.T, olRoutes, gbRoutes []providertest.Route) *replay {
	t.Helper()
	r := &replay{
		ol:       providertest.NewServer(t, olRoutes...),
		gb:       providertest.NewServer(t, gbRoutes...),
		disabled: map[string]bool{},
	}
	r.mgr = provider.NewManager(provider.ManagerOptions{
		Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return provider.Settings{Providers: []provider.ProviderSettings{
				{ID: provider.OpenLibrary, Enabled: !r.disabled[provider.OpenLibrary], RateLimitPerSec: 10},
				{ID: provider.GoogleBooks, Enabled: !r.disabled[provider.GoogleBooks], RateLimitPerSec: 10},
			}}, nil
		}),
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: openlibrary.NewFactory(openlibrary.Options{
				BaseURL: r.ol.URL, CoversBaseURL: r.ol.URL + "/covers",
			}),
			provider.GoogleBooks: googlebooks.NewFactory(googlebooks.Options{BaseURL: r.gb.URL}),
		},
		HTTP: provider.HTTPOptions{Base: providertest.Transport(t)},
	})
	return r
}

func (r *replay) setDisabled(id string, off bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disabled[id] = off
}

func olFile(path, file string) providertest.Route {
	return providertest.Route{Path: path, File: olTestdata + file}
}

func gbFile(path string, q map[string]string, file string) providertest.Route {
	return providertest.Route{Path: path, Query: q, File: gbTestdata + file}
}

// foxOpenLibrary serves the Fantastic Mr. Fox edition by ISBN and by id; any
// title search finds nothing.
func foxOpenLibrary() []providertest.Route {
	return []providertest.Route{
		{Path: "/isbn/" + foxISBN + ".json", Status: http.StatusFound, Header: map[string]string{"Location": "/books/" + foxOLID + ".json"}},
		olFile("/books/"+foxOLID+".json", "edition_OL7353617M.json"),
		olFile("/works/OL45804W.json", "work_OL45804W.json"),
		olFile("/authors/OL34184A.json", "author_OL34184A.json"),
		olFile("/search.json", "search_empty.json"),
	}
}

// duneGoogleBooks answers the Dune title/author query with the search
// fixture, the volume by id with the Hobbit fixture and everything else empty.
func duneGoogleBooks() []providertest.Route {
	return []providertest.Route{
		gbFile("/books/v1/volumes", map[string]string{"q": `intitle:"Dune" inauthor:"Frank Herbert"`}, "volumes-search.json"),
		gbFile("/books/v1/volumes/"+gbID, nil, "volume-hbT1kQAAQBAJ.json"),
		gbFile("/books/v1/volumes", nil, "volumes-empty.json"),
	}
}

func candidatesPath(id int64) string { return fmt.Sprintf("/api/v1/books/%d/metadata/candidates", id) }

func newFoxFixture(t *testing.T, rp *replay) (*server, int64) {
	t.Helper()
	s := newServer(t).asAdmin()
	s.mdSvc.Providers = rp.mgr
	writeEPUBWith(t, s.root, "fox/fox.epub", "Fantastic Mr. Fox", "Roald Dahl")
	s.scan(s.createLibrary("Fox Library"))
	return s, s.firstBookIDNoScan()
}

type candidatesBody struct {
	BookID int64 `json:"bookId"`
	Query  struct {
		ISBN    *string  `json:"isbn"`
		Title   *string  `json:"title"`
		Authors []string `json:"authors"`
	} `json:"query"`
	Providers []struct {
		ID     string  `json:"id"`
		Status string  `json:"status"`
		Error  *string `json:"error"`
	} `json:"providers"`
	Candidates []struct {
		Provider   string         `json:"provider"`
		ExternalID string         `json:"externalId"`
		MatchScore int            `json:"matchScore"`
		Metadata   map[string]any `json:"metadata"`
		CoverURL   *string        `json:"coverUrl"`
	} `json:"candidates"`
}

func (s *server) candidates(id int64, body any) candidatesBody {
	s.t.Helper()
	var out candidatesBody
	s.decode(s.expect(s.do(http.MethodPost, candidatesPath(id), body), http.StatusOK), &out)
	return out
}

func statusOf(b candidatesBody, id string) string {
	for _, p := range b.Providers {
		if p.ID == id {
			return p.Status
		}
	}
	return "<absent>"
}

func TestMetadataCandidates(t *testing.T) {
	rp := newReplay(t, foxOpenLibrary(), duneGoogleBooks())
	s, id := newFoxFixture(t, rp)

	// Default query: the book's title and authors, no ISBN yet. Open Library's
	// title search finds nothing, Google Books has no matching text query.
	b := s.candidates(id, nil)
	if b.BookID != id || b.Query.ISBN != nil || b.Query.Title == nil || *b.Query.Title != "Fantastic Mr. Fox" ||
		len(b.Query.Authors) != 1 || b.Query.Authors[0] != "Roald Dahl" {
		t.Errorf("default query = %+v", b.Query)
	}
	if statusOf(b, "openlibrary") != "NO_RESULTS" || statusOf(b, "googlebooks") != "NO_RESULTS" || len(b.Candidates) != 0 {
		t.Errorf("providers = %+v candidates = %d, want NO_RESULTS twice", b.Providers, len(b.Candidates))
	}
	raw := s.raw(s.expect(s.do(http.MethodPost, candidatesPath(id), map[string]any{}), http.StatusOK))
	if c, ok := raw["candidates"].([]any); !ok || len(c) != 0 {
		t.Errorf("candidates must be an empty array, got %v", raw["candidates"])
	}

	// With an ISBN, Open Library answers the exact edition.
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"isbn13": foxISBN}), http.StatusOK)
	updates := len(s.auditRows(auditlog.ActionMetadataUpdate))
	before := s.meta(id)

	b = s.candidates(id, nil)
	if b.Query.ISBN == nil || *b.Query.ISBN != foxISBN {
		t.Errorf("query isbn = %v", b.Query.ISBN)
	}
	if statusOf(b, "openlibrary") != "OK" || statusOf(b, "googlebooks") != "NO_RESULTS" || len(b.Candidates) != 1 {
		t.Fatalf("providers = %+v candidates = %d", b.Providers, len(b.Candidates))
	}
	c := b.Candidates[0]
	if c.Provider != "openlibrary" || c.ExternalID != foxOLID || c.MatchScore != 100 {
		t.Errorf("candidate = %+v", c)
	}
	if c.Metadata["isbn13"] != foxISBN || c.Metadata["isbn10"] != "0140328726" {
		t.Errorf("candidate isbns = %v / %v", c.Metadata["isbn13"], c.Metadata["isbn10"])
	}
	if title, _ := c.Metadata["title"].(string); !strings.Contains(title, "Fantastic Mr") {
		t.Errorf("candidate title = %v", c.Metadata["title"])
	}
	for _, k := range []string{"title", "subtitle", "authors", "description", "publisher", "publishedDate", "seriesName",
		"seriesNumber", "seriesTotal", "isbn10", "isbn13", "pageCount", "language", "categories"} {
		if _, ok := c.Metadata[k]; !ok {
			t.Errorf("candidate metadata lacks key %q", k)
		}
	}

	// Read-only towards the database: nothing written, nothing audited.
	if after := s.meta(id); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("candidates changed the book:\n%v\n%v", before, after)
	}
	if rows := len(s.auditRows(auditlog.ActionMetadataUpdate)); rows != updates {
		t.Errorf("candidates wrote %d audit rows", rows-updates)
	}

	// Override: the title/author query replaces the book's (and its ISBN);
	// Google Books ranks the Dune volumes first.
	b = s.candidates(id, map[string]any{"isbn": "", "title": "Dune", "author": "Frank Herbert"})
	if b.Query.ISBN != nil || *b.Query.Title != "Dune" || b.Query.Authors[0] != "Frank Herbert" {
		t.Errorf("override query = %+v", b.Query)
	}
	if statusOf(b, "googlebooks") != "OK" || statusOf(b, "openlibrary") != "NO_RESULTS" {
		t.Errorf("override providers = %+v", b.Providers)
	}
	if n := len(b.Candidates); n == 0 || n > 5 {
		t.Fatalf("override candidates = %d, want 1..5", n)
	}
	for i := 1; i < len(b.Candidates); i++ {
		if b.Candidates[i-1].MatchScore < b.Candidates[i].MatchScore {
			t.Errorf("candidates not ranked by score: %d before %d", b.Candidates[i-1].MatchScore, b.Candidates[i].MatchScore)
		}
	}
	if top := b.Candidates[0]; top.Provider != "googlebooks" || top.MatchScore < 90 {
		t.Errorf("top candidate = %s/%s score %d, want an exact Dune match", top.Provider, top.ExternalID, top.MatchScore)
	}

	// The providers override restricts the run: Open Library is not asked.
	olBefore := len(rp.ol.Requests())
	b = s.candidates(id, map[string]any{"title": "Dune", "providers": []string{"googlebooks"}})
	if len(b.Providers) != 1 || b.Providers[0].ID != "googlebooks" {
		t.Errorf("providers = %+v, want only googlebooks", b.Providers)
	}
	if n := len(rp.ol.Requests()) - olBefore; n != 0 {
		t.Errorf("Open Library received %d requests for a googlebooks-only run", n)
	}

	// Validation and unknown provider.
	rec := s.do(http.MethodPost, candidatesPath(id), map[string]any{"isbn": "123"})
	wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "bad isbn override")
	rec = s.do(http.MethodPost, candidatesPath(id), map[string]any{"providers": []string{"nope"}})
	wantMetadataError(t, s, rec, http.StatusNotFound, "PROVIDER_NOT_FOUND", "unknown provider")
	rec = s.do(http.MethodPost, candidatesPath(id), map[string]any{"colour": "red"})
	wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "unknown key")

	// A stored external id is fetched directly: no ISBN lookup, no search.
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{
		"publisher": "Applied House", "source": map[string]any{"provider": "openlibrary", "externalId": foxOLID},
	}), http.StatusOK)
	mark := len(rp.ol.Requests())
	b = s.candidates(id, nil)
	if statusOf(b, "openlibrary") != "OK" || len(b.Candidates) == 0 || b.Candidates[0].ExternalID != foxOLID {
		t.Fatalf("stored-id run = %+v / %+v", b.Providers, b.Candidates)
	}
	for _, r := range rp.ol.Requests()[mark:] {
		if r.URL.Path == "/search.json" || strings.HasPrefix(r.URL.Path, "/isbn/") {
			t.Errorf("stored id run searched: %s", r.URL.Path)
		}
	}

	// All providers disabled: every status DISABLED, no candidates, 200.
	rp.setDisabled("openlibrary", true)
	rp.setDisabled("googlebooks", true)
	b = s.candidates(id, nil)
	if statusOf(b, "openlibrary") != "DISABLED" || statusOf(b, "googlebooks") != "DISABLED" || len(b.Candidates) != 0 {
		t.Errorf("all disabled = %+v / %d candidates", b.Providers, len(b.Candidates))
	}
}

// A failing provider is a status, never an error; the other provider's
// candidates still come back. The status text carries no URL or key.
func TestMetadataCandidatesPartialFailure(t *testing.T) {
	rp := newReplay(t,
		[]providertest.Route{{Path: "/search.json", Status: http.StatusServiceUnavailable, Body: []byte(`{"error":"x"}`)}},
		duneGoogleBooks())
	s, id := newFoxFixture(t, rp)

	b := s.candidates(id, map[string]any{"title": "Dune", "author": "Frank Herbert"})
	if statusOf(b, "openlibrary") != "UNAVAILABLE" || statusOf(b, "googlebooks") != "OK" {
		t.Fatalf("providers = %+v", b.Providers)
	}
	for _, p := range b.Providers {
		if p.ID == "openlibrary" {
			if p.Error == nil || *p.Error == "" {
				t.Errorf("UNAVAILABLE without an error text")
			} else if strings.Contains(*p.Error, "://") || strings.Contains(*p.Error, "?") || strings.Contains(*p.Error, rp.ol.URL) {
				t.Errorf("error text leaks a URL: %q", *p.Error)
			}
		} else if p.Error != nil {
			t.Errorf("OK provider has an error: %q", *p.Error)
		}
	}
	if len(b.Candidates) == 0 {
		t.Errorf("partial failure dropped the healthy provider's candidates")
	}
}

// A34: no ISBN, no usable title and no override is a 400 on the query.
func TestMetadataCandidatesEmptyQuery(t *testing.T) {
	rp := newReplay(t, foxOpenLibrary(), duneGoogleBooks())
	s, id := newFoxFixture(t, rp)

	rec := s.do(http.MethodPost, candidatesPath(id), map[string]any{"title": "   "})
	body := wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "empty query")
	if fmt.Sprint(body["details"]) == "<nil>" {
		t.Errorf("no details: %v", body)
	}
	if n := len(rp.ol.Requests()) + len(rp.gb.Requests()); n != 0 {
		t.Errorf("an empty query reached a provider (%d requests)", n)
	}
	// A title-only override on the same book is a valid query.
	s.candidates(id, map[string]any{"title": "Dune", "providers": []string{"googlebooks"}})
}

// PUT with `source`: PROVIDER provenance, no auto-lock, external id stored,
// score recomputed by re-fetch (R-7, A42), explicit locks as sent (A32).
func TestMetadataPutSource(t *testing.T) {
	rp := newReplay(t, foxOpenLibrary(), duneGoogleBooks())
	s, id := newFoxFixture(t, rp)
	src := map[string]any{"provider": "openlibrary", "externalId": foxOLID}

	// The ISBN makes the re-fetched record an exact match: score 100.
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"isbn13": foxISBN}), http.StatusOK)
	rec := s.do(http.MethodPut, putPath(id), map[string]any{
		"publisher": "Applied House", "source": src,
		"metadataMatchScore": 5, // a client-supplied score is a read-only, unknown key
	})
	wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "client score")

	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{
		"publisher": "Applied House", "description": "Applied synopsis", "source": src,
	}), http.StatusOK)
	m := s.raw(rec)["metadata"].(map[string]any)
	if m["publisher"] != "Applied House" || m["description"] != "Applied synopsis" {
		t.Errorf("values not written: %v", m)
	}
	for _, k := range []string{"publisher", "description"} {
		if sources(m)[k] != "PROVIDER:openlibrary" {
			t.Errorf("fieldSources[%s] = %v, want PROVIDER:openlibrary", k, sources(m)[k])
		}
		if m[k+"Locked"] != false {
			t.Errorf("%sLocked = %v, want false (no auto-lock, A30)", k, m[k+"Locked"])
		}
	}
	if sources(m)["isbn"] != "MANUAL" {
		t.Errorf("an untouched group changed provenance: %v", sources(m)["isbn"])
	}
	if ids := m["externalIds"].(map[string]any); ids["openlibrary"] != foxOLID {
		t.Errorf("externalIds = %v", ids)
	}
	if m["metadataMatchScore"] != float64(100) {
		t.Errorf("metadataMatchScore = %v, want 100", m["metadataMatchScore"])
	}

	// One audit row names the provider source, never values.
	rows := s.auditRows(auditlog.ActionMetadataUpdate)
	last := rows[len(rows)-1].Details
	if last["source"] != "PROVIDER:openlibrary" || containsAny(fmt.Sprint(last), "Applied") {
		t.Errorf("audit details = %v", last)
	}

	// A19: an equal value keeps a MANUAL provenance; explicit locks apply as
	// sent (A32); a locked group is written and stays locked.
	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"subtitle": "Manual Sub"}), http.StatusOK)
	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{
		"subtitle": "Manual Sub", "publisher": "Locked Provider House", "publisherLocked": true, "source": src,
	}), http.StatusOK)
	m = s.raw(rec)["metadata"].(map[string]any)
	if sources(m)["subtitle"] != "MANUAL" || m["subtitleLocked"] != true {
		t.Errorf("equal value over MANUAL: source=%v locked=%v", sources(m)["subtitle"], m["subtitleLocked"])
	}
	if sources(m)["publisher"] != "PROVIDER:openlibrary" || m["publisherLocked"] != true {
		t.Errorf("explicit lock: source=%v locked=%v", sources(m)["publisher"], m["publisherLocked"])
	}
	rec = s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"publisher": "Again", "source": src}), http.StatusOK)
	m = s.raw(rec)["metadata"].(map[string]any)
	if m["publisher"] != "Again" || m["publisherLocked"] != true {
		t.Errorf("locked group over a provider apply: %v locked=%v", m["publisher"], m["publisherLocked"])
	}

	// Rejections write nothing: unknown provider 404, bad source 400.
	snapshot := fmt.Sprint(s.meta(id))
	rec = s.do(http.MethodPut, putPath(id), map[string]any{"publisher": "X", "source": map[string]any{"provider": "nope", "externalId": "1"}})
	wantMetadataError(t, s, rec, http.StatusNotFound, "PROVIDER_NOT_FOUND", "unknown source provider")
	rec = s.do(http.MethodPut, putPath(id), map[string]any{"publisher": "X", "source": map[string]any{"provider": "openlibrary", "externalId": ""}})
	wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "empty externalId")
	rec = s.do(http.MethodPut, putPath(id), map[string]any{"publisher": "X", "source": map[string]any{"provider": "openlibrary", "externalId": foxOLID, "score": 1}})
	wantMetadataError(t, s, rec, http.StatusBadRequest, "VALIDATION_FAILED", "unknown source key")
	if after := fmt.Sprint(s.meta(id)); after != snapshot {
		t.Errorf("a rejected apply changed the book:\n%s\n%s", snapshot, after)
	}
}

// R-7/A42: when the re-fetch fails the apply still succeeds and the score is
// left as it was.
func TestMetadataPutSourceFetchFailureKeepsScore(t *testing.T) {
	rp := newReplay(t, foxOpenLibrary(), duneGoogleBooks())
	s, id := newFoxFixture(t, rp)
	src := map[string]any{"provider": "openlibrary", "externalId": foxOLID}

	s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"isbn13": foxISBN}), http.StatusOK)
	m := s.raw(s.expect(s.do(http.MethodPut, putPath(id), map[string]any{"publisher": "One", "source": src}), http.StatusOK))["metadata"].(map[string]any)
	if m["metadataMatchScore"] != float64(100) {
		t.Fatalf("score = %v, want 100", m["metadataMatchScore"])
	}

	// Google Books now answers 500 for the record: an unavailable provider.
	s.mdSvc.Providers = newReplayFailing(t)
	m = s.raw(s.expect(s.do(http.MethodPut, putPath(id), map[string]any{
		"description": "From a down provider", "source": map[string]any{"provider": "googlebooks", "externalId": gbID},
	}), http.StatusOK))["metadata"].(map[string]any)
	if m["description"] != "From a down provider" || sources(m)["description"] != "PROVIDER:googlebooks" {
		t.Errorf("apply did not succeed: %v", m["description"])
	}
	if m["metadataMatchScore"] != float64(100) {
		t.Errorf("score changed to %v after a failed re-fetch", m["metadataMatchScore"])
	}
	if ids := m["externalIds"].(map[string]any); ids["googlebooks"] != gbID || ids["openlibrary"] != foxOLID {
		t.Errorf("externalIds = %v", ids)
	}
}

// newReplayFailing is a manager whose replay servers answer 500 to everything.
func newReplayFailing(t *testing.T) *provider.Manager {
	t.Helper()
	fail := []providertest.Route{
		{Path: "/books/v1/volumes/" + gbID, Status: http.StatusInternalServerError, Body: []byte(`{"error":{"code":500}}`)},
	}
	return newReplay(t, nil, fail).mgr
}
