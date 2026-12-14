package enrich_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/googlebooks"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/openlibrary"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// T028: the candidates service. Real adapters run over replay servers that
// serve the T026/T027 fixtures; fakes cover ordering, concurrency and failure
// shapes. Every transport dials loopback only (FR-016).

const (
	olData = "../provider/openlibrary/testdata/"
	gbData = "../provider/googlebooks/testdata/"
)

const (
	foxISBN = "9780140328721"
	foxID   = "OL7353617M"
)

type replaySet struct {
	ol, gb *providertest.Server
	mgr    *provider.Manager
}

// newReplaySet serves Fantastic Mr. Fox from Open Library (by ISBN and id,
// title search empty) and the Hobbit from Google Books (isbn hit, other
// searches empty, volume by id).
func newReplaySet(t *testing.T, settings provider.Settings) *replaySet {
	t.Helper()
	ol := providertest.NewServer(t,
		providertest.Route{Path: "/isbn/" + foxISBN + ".json", Status: http.StatusFound, Header: map[string]string{"Location": "/books/" + foxID + ".json"}},
		providertest.Route{Path: "/books/" + foxID + ".json", File: olData + "edition_OL7353617M.json"},
		providertest.Route{Path: "/works/OL45804W.json", File: olData + "work_OL45804W.json"},
		providertest.Route{Path: "/authors/OL34184A.json", File: olData + "author_OL34184A.json"},
		providertest.Route{Path: "/isbn/9780547928227.json", Status: http.StatusNotFound, Body: []byte(`{}`)},
		providertest.Route{Path: "/books/OL999999M.json", Status: http.StatusNotFound, Body: []byte(`{}`)},
		providertest.Route{Path: "/search.json", File: olData + "search_fantastic_mr_fox.json"},
	)
	gb := providertest.NewServer(t,
		providertest.Route{Path: "/books/v1/volumes", Query: map[string]string{"q": "isbn:9780547928227"}, File: gbData + "volumes-isbn-hit.json"},
		providertest.Route{Path: "/books/v1/volumes/hbT1kQAAQBAJ", File: gbData + "volume-hbT1kQAAQBAJ.json"},
		providertest.Route{Path: "/books/v1/volumes", File: gbData + "volumes-empty.json"},
	)
	mgr := provider.NewManager(provider.ManagerOptions{
		Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) { return settings, nil }),
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: openlibrary.NewFactory(openlibrary.Options{BaseURL: ol.URL, CoversBaseURL: ol.URL + "/covers"}),
			provider.GoogleBooks: googlebooks.NewFactory(googlebooks.Options{BaseURL: gb.URL}),
		},
		HTTP: provider.HTTPOptions{Base: providertest.Transport(t)},
	})
	return &replaySet{ol: ol, gb: gb, mgr: mgr}
}

func fastSettings(disabled ...string) provider.Settings {
	on := func(id string) bool { return !slices.Contains(disabled, id) }
	return provider.Settings{Providers: []provider.ProviderSettings{
		{ID: provider.OpenLibrary, Enabled: on(provider.OpenLibrary), RateLimitPerSec: 10},
		{ID: provider.GoogleBooks, Enabled: on(provider.GoogleBooks), RateLimitPerSec: 10},
	}}
}

// searchOnly is a Service with providers and no database: candidates must
// never touch it.
func searchOnly(m *provider.Manager) *enrich.Service { return &enrich.Service{Providers: m} }

//go:fix inline
func str(s string) *string { return new(s) }

func status(res enrich.CandidatesResult, id string) enrich.ProviderStatus {
	for _, p := range res.Providers {
		if p.ID == id {
			return p
		}
	}
	return enrich.ProviderStatus{ID: id, Status: "<absent>"}
}

func TestCandidatesDefaultQueryAndRanking(t *testing.T) {
	rs := newReplaySet(t, fastSettings())
	svc := searchOnly(rs.mgr)

	// The Hobbit by (hyphenated) ISBN: Google Books has the exact volume, Open
	// Library has no such ISBN and falls back to the title search, whose Fox
	// hits score far lower.
	res, err := svc.Candidates(context.Background(), enrich.CandidatesInput{
		BookID:   7,
		Identity: metadata.Identity{ISBN: "978-0-547-92822-7", Title: " The Hobbit ", Authors: []string{"J. R. R. Tolkien", " "}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.BookID != 7 || res.Query.ISBN != "9780547928227" || res.Query.Title != "The Hobbit" ||
		!slices.Equal(res.Query.Authors, []string{"J. R. R. Tolkien"}) {
		t.Errorf("query = %+v", res.Query)
	}
	if status(res, "openlibrary").Status != enrich.StatusOK || status(res, "googlebooks").Status != enrich.StatusOK {
		t.Fatalf("providers = %+v", res.Providers)
	}
	if got := []string{res.Providers[0].ID, res.Providers[1].ID}; got[0] != "openlibrary" || got[1] != "googlebooks" {
		t.Errorf("provider order = %v, want settings order", got)
	}
	if len(res.Candidates) < 2 {
		t.Fatalf("candidates = %d", len(res.Candidates))
	}
	top := res.Candidates[0]
	if top.Provider != "googlebooks" || top.ExternalID != "hbT1kQAAQBAJ" || top.MatchScore != 100 {
		t.Errorf("top = %s/%s %d, want the exact ISBN match first", top.Provider, top.ExternalID, top.MatchScore)
	}
	for i := 1; i < len(res.Candidates); i++ {
		if res.Candidates[i-1].MatchScore < res.Candidates[i].MatchScore {
			t.Errorf("not ranked: %d before %d", res.Candidates[i-1].MatchScore, res.Candidates[i].MatchScore)
		}
	}
	if n := countFor(res, "openlibrary"); n == 0 || n > provider.MaxCandidates {
		t.Errorf("openlibrary candidates = %d, want 1..%d", n, provider.MaxCandidates)
	}
}

func countFor(res enrich.CandidatesResult, id string) int {
	n := 0
	for _, c := range res.Candidates {
		if c.Provider == id {
			n++
		}
	}
	return n
}

func TestCandidatesStoredExternalIDIsFetchedFirst(t *testing.T) {
	rs := newReplaySet(t, fastSettings(provider.GoogleBooks))
	svc := searchOnly(rs.mgr)
	in := enrich.CandidatesInput{
		Identity:    metadata.Identity{Title: "Fantastic Mr. Fox", Authors: []string{"Roald Dahl"}},
		ExternalIDs: map[string]string{"openlibrary": foxID, "googlebooks": "ignored-disabled"},
	}

	res, err := svc.Candidates(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Candidates) != 1 || res.Candidates[0].ExternalID != foxID {
		t.Fatalf("candidates = %+v", res.Candidates)
	}
	for _, r := range rs.ol.Requests() {
		if r.URL.Path == "/search.json" {
			t.Errorf("a stored id still triggered a search")
		}
	}
	if status(res, "googlebooks").Status != enrich.StatusDisabled {
		t.Errorf("googlebooks = %+v", status(res, "googlebooks"))
	}

	// A query override means "search for this": the stored id is not used.
	before := len(rs.ol.Requests())
	in.Override.Title = new("Fantastic Mr Fox")
	if _, err := svc.Candidates(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	var searched bool
	for _, r := range rs.ol.Requests()[before:] {
		searched = searched || r.URL.Path == "/search.json"
	}
	if !searched {
		t.Errorf("an override did not search")
	}

	// A stored id the provider no longer has falls back to the search.
	before = len(rs.ol.Requests())
	res, err = svc.Candidates(context.Background(), enrich.CandidatesInput{
		Identity:    metadata.Identity{Title: "Fantastic Mr. Fox"},
		ExternalIDs: map[string]string{"openlibrary": "OL999999M"},
	})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, r := range rs.ol.Requests()[before:] {
		paths[r.URL.Path] = true
	}
	if !paths["/books/OL999999M.json"] || !paths["/search.json"] || status(res, "openlibrary").Status != enrich.StatusOK {
		t.Errorf("fallback: paths %v, status %+v", paths, status(res, "openlibrary"))
	}
}

func TestCandidatesQueryRules(t *testing.T) {
	rs := newReplaySet(t, fastSettings())
	svc := searchOnly(rs.mgr)

	var ve *enrich.ValidationError
	// A34: neither an ISBN nor a usable title.
	_, err := svc.Candidates(context.Background(), enrich.CandidatesInput{Identity: metadata.Identity{Title: "  ", Authors: []string{"A"}}})
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want ValidationError", err)
	}
	// An override that clears the only evidence is empty too.
	_, err = svc.Candidates(context.Background(), enrich.CandidatesInput{
		Identity: metadata.Identity{Title: "Has Title"}, Override: enrich.CandidateOverride{Title: new("")},
	})
	if !errors.As(err, &ve) {
		t.Fatalf("cleared title: err = %v", err)
	}
	// A bad ISBN override names the key.
	_, err = svc.Candidates(context.Background(), enrich.CandidatesInput{
		Identity: metadata.Identity{Title: "T"}, Override: enrich.CandidateOverride{ISBN: new("12345")},
	})
	if !errors.As(err, &ve) || !strings.HasPrefix(ve.Details[0], "isbn: ") {
		t.Fatalf("bad isbn: err = %v", err)
	}
	if n := len(rs.ol.Requests()) + len(rs.gb.Requests()); n != 0 {
		t.Errorf("invalid queries reached providers (%d requests)", n)
	}

	// An unknown provider in the override, even with a valid query.
	_, err = svc.Candidates(context.Background(), enrich.CandidatesInput{
		Identity: metadata.Identity{Title: "T"}, Override: enrich.CandidateOverride{Providers: []string{"openlibrary", "nope"}},
	})
	if !errors.Is(err, enrich.ErrProviderNotFound) {
		t.Fatalf("err = %v, want ErrProviderNotFound", err)
	}

	// No registry wired: no providers, empty (non-nil) result; naming one is not found.
	res, err := (&enrich.Service{}).Candidates(context.Background(), enrich.CandidatesInput{Identity: metadata.Identity{Title: "T"}})
	if err != nil || res.Candidates == nil || len(res.Candidates) != 0 || len(res.Providers) != 0 {
		t.Errorf("no registry: %+v, %v", res, err)
	}
	_, err = (&enrich.Service{}).Candidates(context.Background(), enrich.CandidatesInput{
		Identity: metadata.Identity{Title: "T"}, Override: enrich.CandidateOverride{Providers: []string{"openlibrary"}},
	})
	if !errors.Is(err, enrich.ErrProviderNotFound) {
		t.Errorf("no registry + named provider: err = %v", err)
	}
}

func TestCandidatesAllDisabled(t *testing.T) {
	rs := newReplaySet(t, fastSettings(provider.OpenLibrary, provider.GoogleBooks))
	res, err := searchOnly(rs.mgr).Candidates(context.Background(), enrich.CandidatesInput{Identity: metadata.Identity{Title: "T"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidates == nil || len(res.Candidates) != 0 {
		t.Errorf("candidates = %#v", res.Candidates)
	}
	for _, id := range []string{"openlibrary", "googlebooks"} {
		if st := status(res, id); st.Status != enrich.StatusDisabled || st.Error != "" {
			t.Errorf("%s = %+v", id, st)
		}
	}
	if n := len(rs.ol.Requests()) + len(rs.gb.Requests()); n != 0 {
		t.Errorf("disabled providers were called (%d requests)", n)
	}
}

// fake is a scripted provider.
type fake struct {
	id    string
	delay time.Duration
	cands []provider.Candidate
	err   error

	mu    sync.Mutex
	calls int
}

func (f *fake) ID() string { return f.id }
func (f *fake) Search(ctx context.Context, _ provider.Query, _ int) ([]provider.Candidate, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	select {
	case <-time.After(f.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return f.cands, f.err
}
func (f *fake) Fetch(context.Context, string) (provider.Candidate, error) {
	return provider.Candidate{}, provider.ErrNotFound
}
func (f *fake) FetchCover(context.Context, provider.Candidate) (io.ReadCloser, error) {
	return nil, provider.ErrNotFound
}

func fakeManager(fakes ...*fake) *provider.Manager {
	factories := map[string]provider.Factory{}
	var ps []provider.ProviderSettings
	for _, f := range fakes {
		factories[f.id] = func(provider.ProviderSettings, *http.Client) (provider.Provider, error) { return f, nil }
		ps = append(ps, provider.ProviderSettings{ID: f.id, Enabled: true, RateLimitPerSec: 10})
	}
	return provider.NewManager(provider.ManagerOptions{
		Settings:  provider.SettingsFunc(func(context.Context) (provider.Settings, error) { return provider.Settings{Providers: ps}, nil }),
		Factories: factories,
	})
}

func titled(id, title string) provider.Candidate {
	c := provider.NewCandidate("", id)
	c.Set(metadata.GroupTitle, title)
	return c
}

func TestCandidatesRunInParallelAndTieBreakByProviderOrder(t *testing.T) {
	a := &fake{id: "fa", delay: 250 * time.Millisecond, cands: []provider.Candidate{titled("A1", "Same Title")}}
	b := &fake{id: "fb", delay: 250 * time.Millisecond, cands: []provider.Candidate{titled("B1", "Same Title")}}
	svc := searchOnly(fakeManager(a, b))

	start := time.Now()
	res, err := svc.Candidates(context.Background(), enrich.CandidatesInput{Identity: metadata.Identity{Title: "Same Title"}})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 450*time.Millisecond {
		t.Errorf("two 250 ms providers took %v: not parallel", d)
	}
	if len(res.Candidates) != 2 || res.Candidates[0].ExternalID != "A1" || res.Candidates[1].ExternalID != "B1" ||
		res.Candidates[0].MatchScore != res.Candidates[1].MatchScore {
		t.Errorf("candidates = %+v, want a tie broken by provider order", res.Candidates)
	}
	if res.Candidates[0].Provider != "fa" {
		t.Errorf("candidate provider = %q", res.Candidates[0].Provider)
	}
}

func TestCandidatesFailureIsAStatus(t *testing.T) {
	down := &fake{id: "down", err: errors.New("dial tcp 10.0.0.1:443?key=SECRET: refused")}
	none := &fake{id: "none"}
	ok := &fake{id: "ok", cands: []provider.Candidate{titled("K1", "Title")}}
	res, err := searchOnly(fakeManager(down, none, ok)).Candidates(context.Background(),
		enrich.CandidatesInput{Identity: metadata.Identity{Title: "Title"}})
	if err != nil {
		t.Fatal(err)
	}
	if st := status(res, "down"); st.Status != enrich.StatusUnavailable || st.Error == "" ||
		strings.Contains(st.Error, "SECRET") || strings.Contains(st.Error, "10.0.0.1") {
		t.Errorf("down = %+v: want UNAVAILABLE with a sanitised error", st)
	}
	if st := status(res, "none"); st.Status != enrich.StatusNoResults || st.Error != "" {
		t.Errorf("none = %+v", st)
	}
	if st := status(res, "ok"); st.Status != enrich.StatusOK || len(res.Candidates) != 1 {
		t.Errorf("ok = %+v, candidates %d", st, len(res.Candidates))
	}

	// A caller that goes away is not a provider failure.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slow := &fake{id: "slow", delay: time.Second}
	if _, err := searchOnly(fakeManager(slow)).Candidates(ctx, enrich.CandidatesInput{Identity: metadata.Identity{Title: "T"}}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: err = %v", err)
	}
}

// ---- candidate apply (Edit with Source) ------------------------------------

func foxFixture(t *testing.T) (*fixture, *replaySet) {
	t.Helper()
	f := newFixture(t)
	rs := newReplaySet(t, fastSettings())
	f.svc.Providers = rs.mgr
	return f, rs
}

func (f *fixture) score(t *testing.T) *int16 {
	t.Helper()
	var s *int16
	if err := f.pool.QueryRow(context.Background(), `SELECT match_score FROM book_metadata WHERE book_id = $1`, f.bookID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEditSourceWritesProviderProvenanceWithoutLockAndScores(t *testing.T) {
	f, _ := foxFixture(t)
	src := &enrich.ProviderSource{Provider: "openlibrary", ExternalID: foxID}

	// Give the book the Fox ISBN so the re-fetched record is an exact match.
	if _, err := f.edit(enrich.EditInput{ISBN13: some(foxISBN)}); err != nil {
		t.Fatal(err)
	}
	res, err := f.edit(enrich.EditInput{
		Source:    src,
		Publisher: some("Pub"),      // equal to the stored EMBEDDED value: provenance moves (A19)
		Subtitle:  some("Sub"),      // equal to the stored EMBEDDED value too
		Language:  some("en"),       // empty -> value
		Tags:      null[[]string](), // empty -> empty: nothing to do
		Locks:     map[metadata.Group]bool{metadata.GroupSubtitle: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.SourceApplied || res.MatchScore == nil || *res.MatchScore != 100 || !res.Changed() {
		t.Errorf("result = %+v", res)
	}
	st := f.state(t)
	p := metadata.Provider("openlibrary")
	for _, g := range []metadata.Group{metadata.GroupPublisher, metadata.GroupLanguage} {
		if st.Sources[g] != p || st.Locked[g] {
			t.Errorf("%s: source=%v locked=%v, want PROVIDER:openlibrary unlocked", g, st.Sources[g], st.Locked[g])
		}
	}
	if st.Sources[metadata.GroupSubtitle] != p || !st.Locked[metadata.GroupSubtitle] {
		t.Errorf("subtitle: source=%v locked=%v, want explicit lock honoured", st.Sources[metadata.GroupSubtitle], st.Locked[metadata.GroupSubtitle])
	}
	if st.Sources[metadata.GroupISBN] != metadata.Manual {
		t.Errorf("an unsent group changed provenance: %v", st.Sources[metadata.GroupISBN])
	}
	if got := f.score(t); got == nil || *got != 100 {
		t.Errorf("match_score = %v, want 100", got)
	}
	ids, err := f.store.ExternalIDs(context.Background(), f.pool, f.bookID)
	if err != nil || ids["openlibrary"] != foxID {
		t.Errorf("external ids = %v, %v", ids, err)
	}
	if f.events.count() != 2 {
		t.Errorf("announcements = %d, want 2 (one per edit)", f.events.count())
	}

	// A19: an equal value keeps PROVIDER/MANUAL provenance.
	if _, err := f.edit(enrich.EditInput{Title: some("Manual Title")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.edit(enrich.EditInput{Source: src, Title: some("Manual Title"), Publisher: some("Pub")}); err != nil {
		t.Fatal(err)
	}
	st = f.state(t)
	if st.Sources[metadata.GroupTitle] != metadata.Manual || !st.Locked[metadata.GroupTitle] {
		t.Errorf("equal value over MANUAL: %v locked=%v", st.Sources[metadata.GroupTitle], st.Locked[metadata.GroupTitle])
	}

	// A locked group is overwritten by a provider apply and stays locked.
	if _, err := f.edit(enrich.EditInput{Source: src, Title: some("Provider Title")}); err != nil {
		t.Fatal(err)
	}
	st = f.state(t)
	if st.Current[metadata.GroupTitle].Str != "Provider Title" || st.Sources[metadata.GroupTitle] != p || !st.Locked[metadata.GroupTitle] {
		t.Errorf("locked title: %q %v locked=%v", st.Current[metadata.GroupTitle].Str, st.Sources[metadata.GroupTitle], st.Locked[metadata.GroupTitle])
	}
}

func TestEditSourceRejectionsWriteNothing(t *testing.T) {
	f, rs := foxFixture(t)
	var ve *enrich.ValidationError

	_, err := f.edit(enrich.EditInput{Publisher: some("X"), Source: &enrich.ProviderSource{Provider: "nope", ExternalID: "1"}})
	if !errors.Is(err, enrich.ErrProviderNotFound) {
		t.Errorf("unknown provider: err = %v", err)
	}
	_, err = f.edit(enrich.EditInput{Publisher: some("X"), Source: &enrich.ProviderSource{Provider: "openlibrary", ExternalID: " "}})
	if !errors.As(err, &ve) || !strings.HasPrefix(ve.Details[0], "source.externalId: ") {
		t.Errorf("blank externalId: err = %v", err)
	}
	_, err = f.edit(enrich.EditInput{Publisher: some("X"), PageCount: some(int32(-1)), Source: &enrich.ProviderSource{Provider: "openlibrary", ExternalID: foxID}})
	if !errors.As(err, &ve) {
		t.Errorf("bad value: err = %v", err)
	}
	f.svc.Providers = nil
	_, err = f.edit(enrich.EditInput{Publisher: some("X"), Source: &enrich.ProviderSource{Provider: "openlibrary", ExternalID: foxID}})
	if !errors.Is(err, enrich.ErrProviderNotFound) {
		t.Errorf("no registry: err = %v", err)
	}

	if got := f.state(t).Current[metadata.GroupPublisher].Str; got != "Pub" {
		t.Errorf("publisher = %q after rejected applies", got)
	}
	if n := len(rs.ol.Requests()); n != 0 {
		t.Errorf("rejected applies still fetched (%d requests)", n)
	}
	if f.events.count() != 0 {
		t.Errorf("a rejected apply announced")
	}
}

func TestEditSourceKeepsScoreWhenRefetchFails(t *testing.T) {
	f, rs := foxFixture(t)
	src := &enrich.ProviderSource{Provider: "openlibrary", ExternalID: foxID}

	if _, err := f.edit(enrich.EditInput{ISBN13: some(foxISBN), Source: src}); err != nil {
		t.Fatal(err)
	}
	firstP := f.score(t)
	if firstP == nil {
		t.Fatal("first apply stored no score")
	}
	first := *firstP

	// The record disappears upstream (404): the apply still succeeds.
	rs.ol.Close()
	res, err := f.edit(enrich.EditInput{Publisher: some("Still Applied"), Source: src})
	if err != nil {
		t.Fatalf("apply with a down provider: %v", err)
	}
	if res.MatchScore != nil || !res.SourceApplied {
		t.Errorf("result = %+v, want applied without a new score", res)
	}
	if got := f.score(t); got == nil || *got != first {
		t.Errorf("score = %v, want unchanged %d", got, first)
	}
	if f.state(t).Current[metadata.GroupPublisher].Str != "Still Applied" {
		t.Errorf("value not applied")
	}
}
