package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/push"
)

const metaSecret = "AIzaSyT051-secret-key-0123456789"

func putSettings(s *server, body any, want int) *httptest.ResponseRecorder {
	s.t.Helper()
	return s.expect(s.do(http.MethodPut, "/api/v1/settings", body), want)
}

func metadataBlock(t *testing.T, s *server) map[string]any {
	t.Helper()
	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	block, ok := got["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("settings must carry a metadata object: %v", got)
	}
	return block
}

func providerEntry(t *testing.T, block map[string]any, id string) map[string]any {
	t.Helper()
	for _, p := range block["providers"].([]any) {
		if m := p.(map[string]any); m["id"] == id {
			return m
		}
	}
	t.Fatalf("no provider %q in %v", id, block["providers"])
	return nil
}

// GET always carries the block with the shipped defaults.
func TestSettingsMetadataDefaults(t *testing.T) {
	s := newServer(t).asAdmin()
	b := metadataBlock(t, s)

	if b["autoEnrichNewBooks"] != false || b["autoApplyThreshold"] != float64(80) || b["defaultReplaceMode"] != "FILL_GAPS" {
		t.Errorf("scalar defaults = %v", b)
	}
	ol, gb := providerEntry(t, b, "openlibrary"), providerEntry(t, b, "googlebooks")
	if ol["enabled"] != true || ol["rateLimitPerSec"] != float64(1) || ol["apiKeySet"] != false {
		t.Errorf("openlibrary = %v", ol)
	}
	if gb["enabled"] != true || gb["rateLimitPerSec"] != float64(2) || gb["apiKeySet"] != false {
		t.Errorf("googlebooks = %v", gb)
	}
	prio := b["fieldPriority"].(map[string]any)
	if len(prio) != 13 {
		t.Fatalf("fieldPriority has %d keys, want 13: %v", len(prio), prio)
	}
	for _, g := range metadata.Groups() {
		ids, ok := prio[string(g)].([]any)
		if !ok {
			t.Fatalf("fieldPriority.%s = %v, want an array", g, prio[string(g)])
		}
		switch g {
		case metadata.GroupTags:
			if len(ids) != 0 {
				t.Errorf("tags = %v, want []", ids)
			}
		case metadata.GroupDescription, metadata.GroupCategories:
			if ids[0] != "googlebooks" {
				t.Errorf("%s = %v, want googlebooks first", g, ids)
			}
		default:
			if ids[0] != "openlibrary" {
				t.Errorf("%s = %v, want openlibrary first", g, ids)
			}
		}
	}
}

// The domain constants mirror the provider package; domain does not import it.
func TestSettingsMetadataProviderIDsMatchProviderPackage(t *testing.T) {
	if domain.MetadataProviderOpenLibrary != provider.OpenLibrary || domain.MetadataProviderGoogleBooks != provider.GoogleBooks {
		t.Fatal("domain provider ids drifted from the provider package")
	}
	def := provider.DefaultSettings()
	for i, p := range domain.DefaultMetadataSettings().Providers {
		if d := def.Providers[i]; d.ID != p.ID || d.Enabled != p.Enabled || d.RateLimitPerSec != p.RateLimitPerSec {
			t.Errorf("domain default %+v != provider default %+v", p, d)
		}
	}
}

// Round trip, partial merge, write-only key; the key is non-public storage.
func TestSettingsMetadataRoundTripAndWriteOnlyKey(t *testing.T) {
	s := newServer(t).asAdmin()

	rec := putSettings(s, map[string]any{"metadata": map[string]any{
		"providers":          []any{map[string]any{"id": "googlebooks", "apiKey": metaSecret, "rateLimitPerSec": 5.5}},
		"autoEnrichNewBooks": true,
		"autoApplyThreshold": 90,
		"defaultReplaceMode": "OVERWRITE",
		"fieldPriority":      map[string]any{"title": []string{"googlebooks"}},
	}}, http.StatusOK)
	if strings.Contains(rec.Body.String(), metaSecret) {
		t.Fatalf("PUT response contains the key: %s", rec.Body)
	}

	b := metadataBlock(t, s)
	gb := providerEntry(t, b, "googlebooks")
	if gb["apiKeySet"] != true || gb["rateLimitPerSec"] != 5.5 || gb["enabled"] != true {
		t.Errorf("googlebooks = %v", gb)
	}
	if _, leaked := gb["apiKey"]; leaked {
		t.Error("GET carries an apiKey member")
	}
	if ol := providerEntry(t, b, "openlibrary"); ol["rateLimitPerSec"] != float64(1) {
		t.Errorf("untouched provider changed: %v", ol)
	}
	if b["autoEnrichNewBooks"] != true || b["autoApplyThreshold"] != float64(90) || b["defaultReplaceMode"] != "OVERWRITE" {
		t.Errorf("scalars = %v", b)
	}
	prio := b["fieldPriority"].(map[string]any)
	if got := prio["title"].([]any); len(got) != 1 || got[0] != "googlebooks" || len(prio) != 13 {
		t.Errorf("fieldPriority.title = %v (len %d)", got, len(prio))
	}
	if got := prio["authors"].([]any); got[0] != "openlibrary" {
		t.Errorf("an unnamed group changed: %v", got)
	}
	if raw := s.do(http.MethodGet, "/api/v1/settings", nil).Body.String(); strings.Contains(raw, metaSecret) {
		t.Fatalf("GET /settings contains the key: %s", raw)
	}

	// Absent apiKey leaves it; an unrelated PUT leaves the block alone.
	putSettings(s, map[string]any{"metadata": map[string]any{"providers": []any{map[string]any{"id": "googlebooks", "enabled": false}}}}, http.StatusOK)
	putSettings(s, map[string]any{"appName": "Elsewhere"}, http.StatusOK)
	gb = providerEntry(t, metadataBlock(t, s), "googlebooks")
	if gb["apiKeySet"] != true || gb["enabled"] != false {
		t.Errorf("after partial merges googlebooks = %v", gb)
	}

	// Storage: non-public rows; the providers row holds no key; the key has
	// its own row; the public settings carry none of it.
	pool := rsPool(t)
	var nPublic int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM app_settings WHERE key LIKE 'metadata.%' AND public`).Scan(&nPublic); err != nil || nPublic != 0 {
		t.Errorf("public metadata rows = %d (%v), want 0", nPublic, err)
	}
	var providersRow string
	if err := pool.QueryRow(context.Background(),
		`SELECT value::text FROM app_settings WHERE key = 'metadata.providers'`).Scan(&providersRow); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(providersRow, metaSecret) || strings.Contains(strings.ToLower(providersRow), "apikey") {
		t.Errorf("metadata.providers row holds the key: %s", providersRow)
	}
	var keyRow string
	if err := pool.QueryRow(context.Background(),
		`SELECT value::text FROM app_settings WHERE key = 'metadata.apiKey.googlebooks'`).Scan(&keyRow); err != nil || !strings.Contains(keyRow, metaSecret) {
		t.Errorf("key row = %q (%v)", keyRow, err)
	}
	for k := range domain.PublicKeys {
		if strings.HasPrefix(k, "metadata.") {
			t.Errorf("%s is in PublicKeys", k)
		}
	}
	anon := s.anonymous()
	pub := anon.raw(anon.expect(anon.do(http.MethodGet, "/api/v1/settings/public", nil), http.StatusOK))
	if _, ok := pub["metadata"]; ok || strings.Contains(anon.do(http.MethodGet, "/api/v1/settings/public", nil).Body.String(), "googlebooks") {
		t.Errorf("public settings expose the metadata block: %v", pub)
	}

	// "" clears.
	putSettings(s, map[string]any{"metadata": map[string]any{"providers": []any{map[string]any{"id": "googlebooks", "apiKey": ""}}}}, http.StatusOK)
	if gb = providerEntry(t, metadataBlock(t, s), "googlebooks"); gb["apiKeySet"] != false {
		t.Errorf("apiKey \"\" did not clear: %v", gb)
	}
}

// Ordinary users cannot read or write the block.
func TestSettingsMetadataIsAdminOnly(t *testing.T) {
	s := newServer(t).asAdmin()
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "reader", "password": "readerpassword", "email": nil,
		"admin": false, "permissions": map[string]bool{}, "libraryIds": []int64{},
	}), http.StatusNoContent)
	s.login("reader", "readerpassword")
	s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusForbidden)
	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{"metadata": map[string]any{"autoEnrichNewBooks": true}}), http.StatusForbidden)
}

// Whole-request validation: any bad value rejects the request and changes
// nothing, and no error body or log line echoes a key.
func TestSettingsMetadataValidation(t *testing.T) {
	ring, raw := captureLogs(t)
	s := newServer(t).asAdmin()

	cases := []struct {
		name string
		meta map[string]any
		want string // substring of one detail ("" = malformed body)
	}{
		{"unknown provider id", map[string]any{"providers": []any{map[string]any{"id": "goodreads", "enabled": true}}}, "unknown provider"},
		{"duplicate provider id", map[string]any{"providers": []any{map[string]any{"id": "openlibrary"}, map[string]any{"id": "openlibrary"}}}, "duplicate provider"},
		{"rate too low", map[string]any{"providers": []any{map[string]any{"id": "openlibrary", "rateLimitPerSec": 0.05}}}, "rateLimitPerSec must be between"},
		{"rate too high", map[string]any{"providers": []any{map[string]any{"id": "googlebooks", "rateLimitPerSec": 10.5}}}, "rateLimitPerSec must be between"},
		{"threshold too low", map[string]any{"autoApplyThreshold": 49}, "autoApplyThreshold must be between"},
		{"threshold too high", map[string]any{"autoApplyThreshold": 101}, "autoApplyThreshold must be between"},
		{"bad replace mode", map[string]any{"defaultReplaceMode": "MERGE"}, "defaultReplaceMode"},
		{"unknown group", map[string]any{"fieldPriority": map[string]any{"colour": []string{"openlibrary"}}}, "unknown field"},
		{"unknown provider in priority", map[string]any{"fieldPriority": map[string]any{"title": []string{"goodreads"}}}, "unknown provider"},
		{"duplicate in priority", map[string]any{"fieldPriority": map[string]any{"title": []string{"openlibrary", "openlibrary"}}}, "duplicate provider"},
		{"key on a keyless provider", map[string]any{"providers": []any{map[string]any{"id": "openlibrary", "apiKey": metaSecret}}}, "apiKey is not supported"},
		{"oversized key", map[string]any{"providers": []any{map[string]any{"id": "googlebooks", "apiKey": strings.Repeat(metaSecret, 20)}}}, "at most"},
		{"unknown key in block", map[string]any{"nope": true}, ""},
		{"unknown key in provider", map[string]any{"providers": []any{map[string]any{"id": "googlebooks", "apiKey": metaSecret, "url": "https://x.example/?key=" + metaSecret}}}, ""},
	}
	for _, tc := range cases {
		rec := putSettings(s, map[string]any{"appName": "ShouldNotApply", "metadata": tc.meta}, http.StatusBadRequest)
		var body struct {
			Code    string   `json:"code"`
			Details []string `json:"details"`
		}
		s.decode(rec, &body)
		if body.Code != "VALIDATION_FAILED" {
			t.Errorf("%s: code = %q", tc.name, body.Code)
		}
		if tc.want != "" && !strings.Contains(strings.Join(body.Details, "|"), tc.want) {
			t.Errorf("%s: details = %v, want one containing %q", tc.name, body.Details, tc.want)
		}
		if strings.Contains(rec.Body.String(), metaSecret) || strings.Contains(rec.Body.String(), "x.example") {
			t.Errorf("%s: error body echoes a secret or URL: %s", tc.name, rec.Body)
		}
	}

	// Nothing was applied, not even the valid appName sent alongside.
	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	if got["appName"] != "BookShop" {
		t.Errorf("appName = %v: a rejected request must change nothing", got["appName"])
	}
	if rows := s.auditRows(auditlog.ActionSettingsUpdate); len(rows) != 0 {
		t.Errorf("rejected requests wrote %d SETTINGS_UPDATE rows", len(rows))
	}

	ringJSON, _ := json.Marshal(ring.Snapshot())
	for name, hay := range map[string]string{"raw logs": raw.String(), "log ring": string(ringJSON)} {
		if strings.Contains(hay, metaSecret) || strings.Contains(hay, "x.example") {
			t.Errorf("%s contain a secret or URL from a rejected request", name)
		}
	}
}

// SETTINGS_UPDATE names the changed keys and never the key or a URL; the log
// lines, the logtail ring and the audit table never see the secret.
func TestSettingsMetadataAuditAndLogs(t *testing.T) {
	ring, raw := captureLogs(t)
	s := newServer(t).asAdmin()

	putSettings(s, map[string]any{"metadata": map[string]any{
		"providers":          []any{map[string]any{"id": "googlebooks", "apiKey": metaSecret}},
		"autoApplyThreshold": 95,
		"fieldPriority":      map[string]any{"cover": []string{"googlebooks", "openlibrary"}},
	}}, http.StatusOK)

	row := s.onlyAuditRow(auditlog.ActionSettingsUpdate)
	changed, _ := row.Details["changed"].(string)
	for _, want := range []string{"metadata.providers[googlebooks]", "metadata.autoApplyThreshold", "metadata.fieldPriority.cover"} {
		if !strings.Contains(changed, want) {
			t.Errorf("changed = %q, missing %q", changed, want)
		}
	}
	if strings.Contains(changed, "openlibrary") {
		t.Errorf("changed = %q names an untouched provider", changed)
	}

	dump, _ := json.Marshal(s.auditRows(auditlog.ActionSettingsUpdate))
	ringJSON, _ := json.Marshal(ring.Snapshot())
	if ring.Len() == 0 || raw.Len() == 0 {
		t.Fatal("no logs captured, so the scan below proves nothing")
	}
	for name, hay := range map[string]string{"audit rows": string(dump), "raw logs": raw.String(), "log ring": string(ringJSON)} {
		if strings.Contains(hay, metaSecret) {
			t.Errorf("%s contain the API key", name)
		}
	}
	// Names only: neither a key member nor a url member in the audit details.
	for _, forbidden := range []string{"apiKey", `"url"`} {
		if strings.Contains(string(dump), forbidden) {
			t.Errorf("audit rows contain %s: %s", forbidden, dump)
		}
	}
}

// There is no settings push topic: a settings write cannot reach a socket,
// and the key has no payload to ride in.
func TestSettingsMetadataHasNoPushTopic(t *testing.T) {
	for _, topic := range push.DefaultRegistry.Names() {
		if strings.Contains(topic, "setting") {
			t.Errorf("topic %q carries settings", topic)
		}
	}
}

// Goldens: the PUT response (key set) and the whole-request validation error.
func TestGoldenSettingsMetadata(t *testing.T) {
	s := newServer(t).asAdmin()

	bad := putSettings(s, map[string]any{"metadata": map[string]any{
		"providers":          []any{map[string]any{"id": "goodreads"}, map[string]any{"id": "openlibrary", "rateLimitPerSec": 11}},
		"autoApplyThreshold": 40,
		"defaultReplaceMode": "MERGE",
		"fieldPriority":      map[string]any{"title": []string{"openlibrary", "openlibrary"}},
	}}, http.StatusBadRequest)
	assertGolden(t, "error-settings-metadata-validation", bad.Body.Bytes())

	rec := putSettings(s, map[string]any{"metadata": map[string]any{
		"providers":          []any{map[string]any{"id": "googlebooks", "enabled": true, "rateLimitPerSec": 4, "apiKey": metaSecret}},
		"autoEnrichNewBooks": true,
		"autoApplyThreshold": 90,
		"defaultReplaceMode": "OVERWRITE",
		"fieldPriority":      map[string]any{"title": []string{"googlebooks", "openlibrary"}, "tags": []string{}},
	}}, http.StatusOK)
	assertGolden(t, "settings-metadata-put", rec.Body.Bytes())
}

// A73/A38: a refresh run snapshots autoApplyThreshold and the provider order
// from the settings block at start; a per-run fieldPriority overrides a group.
func TestSettingsMetadataFeedsRefreshRunSnapshot(t *testing.T) {
	s, lib := newRefreshFixture(t)
	putSettings(s, map[string]any{"metadata": map[string]any{
		"autoApplyThreshold": 95,
		"fieldPriority":      map[string]any{"title": []string{"googlebooks"}},
	}}, http.StatusOK)

	task := s.raw(s.expect(s.do(http.MethodPost, refreshPath, map[string]any{
		"libraryId": lib, "mode": "FILL_GAPS",
		"fieldPriority": map[string]any{"publisher": []string{"googlebooks"}},
	}), http.StatusAccepted))
	waitTask(t, s, task["id"].(string))

	var args string
	if err := s.pool.QueryRow(context.Background(),
		`SELECT args::text FROM river_job WHERE args::text LIKE '%autoApplyThreshold%' ORDER BY id DESC LIMIT 1`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	var run struct {
		Run struct {
			Threshold int                 `json:"autoApplyThreshold"`
			Priority  map[string][]string `json:"fieldPriority"`
		} `json:"run"`
		AutoApplyThreshold int                 `json:"autoApplyThreshold"`
		FieldPriority      map[string][]string `json:"fieldPriority"`
	}
	if err := json.Unmarshal([]byte(args), &run); err != nil {
		t.Fatal(err)
	}
	thr, prio := run.AutoApplyThreshold, run.FieldPriority
	if thr == 0 {
		thr, prio = run.Run.Threshold, run.Run.Priority
	}
	if thr != 95 {
		t.Errorf("snapshot threshold = %d, want 95 (args %s)", thr, args)
	}
	if prio["title"][0] != "googlebooks" || prio["publisher"][0] != "googlebooks" || prio["description"][0] != "googlebooks" {
		t.Errorf("snapshot priority = %v", prio)
	}
	if _, ok := prio["cover"]; ok {
		t.Errorf("cover must not be seeded into the run order: %v", prio)
	}
	if strings.Contains(args, "apiKey") {
		t.Errorf("job args carry a key member: %s", args)
	}
}
