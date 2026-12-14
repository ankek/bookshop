package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// liveRegistry reads the service's current provider manager on every request,
// so a test that swaps s.mdSvc.Providers is seen by the status handler too.
type liveRegistry struct{ svc *enrich.Service }

func (l liveRegistry) Registry(ctx context.Context) (*provider.Registry, error) {
	return l.svc.Providers.Registry(ctx)
}

const providersPath = "/api/v1/metadata/providers"

type providerRow struct {
	ID            string  `json:"id"`
	Enabled       bool    `json:"enabled"`
	Circuit       string  `json:"circuit"`
	LastSuccessAt *string `json:"lastSuccessAt"`
	LastErrorAt   *string `json:"lastErrorAt"`
	LastError     *string `json:"lastError"`
	Requests24h   int     `json:"requests24h"`
	Failures24h   int     `json:"failures24h"`
}

func providerRows(t *testing.T, s *server, query string) []providerRow {
	t.Helper()
	var b struct {
		Providers []providerRow `json:"providers"`
	}
	s.decode(s.expect(s.do(http.MethodGet, providersPath+query, nil), http.StatusOK), &b)
	return b.Providers
}

// forcedFailureReplay: Open Library answers 429 (opens the circuit at once),
// Google Books answers 500 (counted, circuit still closed after one call).
func forcedFailureReplay(t *testing.T, gbStatus int) *replay {
	t.Helper()
	ol := []providertest.Route{{Path: "/search.json", Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "60"}, Body: []byte(`{}`)}}
	gb := []providertest.Route{{Path: "/books/v1/volumes", Status: gbStatus, Body: []byte(`{"error":{"code":500}}`)}}
	if gbStatus == http.StatusOK {
		gb = []providertest.Route{gbFile("/books/v1/volumes", nil, "volumes-search.json")}
	}
	return newReplay(t, ol, gb)
}

// FR-035: status per provider with a forced failure (429 / 500): the 429
// provider is OPEN with its counts, the 500 provider is CLOSED with one failure,
// ?id filters, an unknown id is 404 and there is no /metrics.
func TestMetadataProvidersStatus(t *testing.T) {
	rp := forcedFailureReplay(t, http.StatusInternalServerError)
	s, id := newFoxFixture(t, rp)

	rows := providerRows(t, s, "")
	if len(rows) != 2 || rows[0].ID != "openlibrary" || rows[1].ID != "googlebooks" {
		t.Fatalf("rows = %+v, want openlibrary then googlebooks", rows)
	}
	for _, r := range rows {
		if !r.Enabled || r.Circuit != "CLOSED" || r.Requests24h != 0 || r.Failures24h != 0 ||
			r.LastSuccessAt != nil || r.LastErrorAt != nil || r.LastError != nil {
			t.Errorf("fresh %s = %+v, want idle CLOSED", r.ID, r)
		}
	}

	s.expect(s.do(http.MethodPost, candidatesPath(id), map[string]any{}), http.StatusOK)

	ol := providerRows(t, s, "?id=openlibrary")
	if len(ol) != 1 {
		t.Fatalf("?id=openlibrary = %+v", ol)
	}
	if o := ol[0]; o.Circuit != "OPEN" || o.Failures24h < 1 || o.Requests24h != o.Failures24h ||
		o.LastErrorAt == nil || o.LastError == nil || *o.LastError != provider.CodeRateLimited || o.LastSuccessAt != nil {
		t.Errorf("429 provider = %+v, want OPEN with rate_limited", o)
	}
	gb := providerRows(t, s, "?id=googlebooks")
	if len(gb) != 1 {
		t.Fatalf("?id=googlebooks = %+v", gb)
	}
	if g := gb[0]; g.Circuit != "CLOSED" || g.Failures24h != 1 || g.Requests24h != 1 || g.LastError == nil || *g.LastError != provider.CodeHTTPStatus {
		t.Errorf("500 provider = %+v, want CLOSED with one http_error", g)
	}

	// A settings change rebuilds the registry (disabled shows at once) but the
	// circuit and counts live on the manager and survive it.
	rp.setDisabled("openlibrary", true)
	if o := providerRows(t, s, "?id=openlibrary")[0]; o.Enabled || o.Circuit != "OPEN" || o.Failures24h != ol[0].Failures24h {
		t.Errorf("after disable = %+v, want disabled, still OPEN, same counts", o)
	}

	for _, q := range []string{"?id=nosuch", "?id="} {
		wantMetadataError(t, s, s.do(http.MethodGet, providersPath+q, nil), http.StatusNotFound, "PROVIDER_NOT_FOUND", q)
	}
	if rec := s.do(http.MethodGet, "/metrics", nil); rec.Code != http.StatusNotFound {
		t.Errorf("/metrics = %d, want 404 (no metrics endpoint)", rec.Code)
	}
	if rec := s.do(http.MethodGet, providersPath+"/openlibrary", nil); rec.Code != http.StatusNotFound {
		t.Errorf("per-id route = %d, want 404 (only ?id=)", rec.Code)
	}
}

// The response never carries a key or URL, whatever the failure was.
func TestMetadataProvidersNeverExposeSecrets(t *testing.T) {
	rp := forcedFailureReplay(t, http.StatusInternalServerError)
	s, id := newFoxFixture(t, rp)
	s.expect(s.do(http.MethodPost, candidatesPath(id), map[string]any{}), http.StatusOK)
	body := s.do(http.MethodGet, providersPath, nil).Body.String()
	for _, bad := range []string{"apiKey", "key=", "http://", "https://", "127.0.0.1"} {
		if strings.Contains(body, bad) {
			t.Errorf("status body contains %q: %s", bad, body)
		}
	}
}

// Golden: OPEN (429) and a healthy provider with a success.
func TestGoldenMetadataProviders(t *testing.T) {
	rp := forcedFailureReplay(t, http.StatusOK)
	s, id := newFoxFixture(t, rp)
	s.expect(s.do(http.MethodPost, candidatesPath(id), map[string]any{}), http.StatusOK)
	assertGolden(t, "metadata-providers", s.expect(s.do(http.MethodGet, providersPath, nil), http.StatusOK).Body.Bytes())
}
