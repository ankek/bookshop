package api_test

import (
	"fmt"
	"net/http"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// The settings resource is the whole shape an administrator screen binds to,
// including the read-only runtime block. Missing keys break that screen, so
// they are asserted by name rather than by struct decoding, which would
// silently tolerate an absent field.
func TestSettingsResourceShape(t *testing.T) {
	s := newServer(t).asAdmin()

	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))

	for _, key := range []string{"appName", "defaultPageSize", "runtime"} {
		if _, ok := got[key]; !ok {
			t.Errorf("settings response is missing %q: %v", key, got)
		}
	}
	if got["appName"] != "BookShop" {
		t.Errorf("appName = %v, want the default BookShop", got["appName"])
	}
	if got["defaultPageSize"] != float64(20) {
		t.Errorf("defaultPageSize = %v, want 20", got["defaultPageSize"])
	}

	runtime, ok := got["runtime"].(map[string]any)
	if !ok {
		t.Fatalf("runtime = %v, want an object", got["runtime"])
	}
	for _, key := range []string{"version", "readOnlyStorage", "libraryRoot", "importRoot"} {
		if _, ok := runtime[key]; !ok {
			t.Errorf("runtime is missing %q: %v", key, runtime)
		}
	}
	if runtime["readOnlyStorage"] != false {
		t.Errorf("readOnlyStorage = %v, want false for this test server", runtime["readOnlyStorage"])
	}
}

// Settings expose the deployment's content roots and its safe-mode state, so
// an ordinary user must not be able to read them — nor to write them, which
// would let any account rename the server.
func TestSettingsAreAdministratorOnly(t *testing.T) {
	s := newServer(t).asAdmin()

	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "reader", "password": "readerpassword", "email": nil,
		"admin": false, "permissions": map[string]bool{}, "libraryIds": []int64{},
	}), http.StatusNoContent)

	adminToken := s.token
	s.login("reader", "readerpassword")

	s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusForbidden)
	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"appName": "Hijacked",
	}), http.StatusForbidden)

	// The public subset stays readable, because the sign-in screen needs it.
	s.token = ""
	s.expect(s.do(http.MethodGet, "/api/v1/settings/public", nil), http.StatusOK)

	s.token = adminToken
}

// A partial update leaves untouched keys alone, so two administrators editing
// different fields do not overwrite each other, and a client may send one key
// without reading the rest first.
func TestSettingsUpdateIsPartial(t *testing.T) {
	s := newServer(t).asAdmin()

	got := s.raw(s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"defaultPageSize": 40,
	}), http.StatusOK))

	if got["defaultPageSize"] != float64(40) {
		t.Errorf("defaultPageSize = %v, want 40", got["defaultPageSize"])
	}
	if got["appName"] != "BookShop" {
		t.Errorf("appName = %v, want the untouched default", got["appName"])
	}

	got = s.raw(s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"appName": "Anton's Library",
	}), http.StatusOK))

	if got["appName"] != "Anton's Library" {
		t.Errorf("appName = %v, want the new name", got["appName"])
	}
	if got["defaultPageSize"] != float64(40) {
		t.Errorf("defaultPageSize = %v, want the earlier 40 to survive", got["defaultPageSize"])
	}

	// And it survives a re-read rather than living only in the response.
	got = s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	if got["appName"] != "Anton's Library" || got["defaultPageSize"] != float64(40) {
		t.Errorf("re-read = %v, want the saved values", got)
	}
}

// The runtime block is reported, never accepted. An attempt to disarm safe
// mode over HTTP must fail loudly rather than appear to succeed.
func TestSettingsRejectRuntimeFields(t *testing.T) {
	s := newServer(t).asAdmin()

	rec := s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"appName": "Fine",
		"runtime": map[string]any{"readOnlyStorage": false},
	}), http.StatusBadRequest)

	if code := s.raw(rec)["code"]; code != "VALIDATION_FAILED" {
		t.Errorf("code = %v, want VALIDATION_FAILED", code)
	}

	// The rejected request must not have applied its valid half either.
	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	if got["appName"] != "BookShop" {
		t.Errorf("appName = %v, want the rejected update to have changed nothing", got["appName"])
	}
}

func TestSettingsValidation(t *testing.T) {
	s := newServer(t).asAdmin()

	for name, body := range map[string]map[string]any{
		"empty name":     {"appName": "   "},
		"name too long":  {"appName": string(make([]byte, 65))},
		"page size zero": {"defaultPageSize": 0},
		"page size huge": {"defaultPageSize": 201},
		"negative size":  {"defaultPageSize": -5},
	} {
		t.Run(name, func(t *testing.T) {
			rec := s.expect(s.do(http.MethodPut, "/api/v1/settings", body), http.StatusBadRequest)
			got := s.raw(rec)
			if got["code"] != "VALIDATION_FAILED" {
				t.Errorf("code = %v, want VALIDATION_FAILED", got["code"])
			}
			if got["details"] == nil {
				t.Error("details must carry the per-field message, not be null")
			}
		})
	}
}

// The setting has to do something. A client that names no size gets the
// administrator's default, and the page envelope reports it.
func TestDefaultPageSizeAppliesToListEndpoints(t *testing.T) {
	s := newServer(t).asAdmin()
	for i := range 5 {
		writeEPUB(t, s.root, fmt.Sprintf("Book%d.epub", i), fmt.Sprintf("Book %d", i))
	}
	s.scan(s.createLibrary("Fiction"))

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	if page["size"] != float64(20) {
		t.Fatalf("size = %v, want the built-in default 20", page["size"])
	}

	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"defaultPageSize": 2,
	}), http.StatusOK)

	page = s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	if page["size"] != float64(2) {
		t.Errorf("size = %v, want the configured 2", page["size"])
	}
	if n := len(page["content"].([]any)); n != 2 {
		t.Errorf("content length = %d, want 2", n)
	}
	if page["totalPages"] != float64(3) {
		t.Errorf("totalPages = %v, want 3 for 5 books at 2 per page", page["totalPages"])
	}

	// An explicit size still wins over the configured default.
	page = s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?size=5", nil), http.StatusOK))
	if page["size"] != float64(5) {
		t.Errorf("explicit size = %v, want 5", page["size"])
	}

	// And the ceiling is not configurable away.
	page = s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?size=9999", nil), http.StatusOK))
	if page["size"] != float64(200) {
		t.Errorf("size = %v, want it clamped to MaxPageSize", page["size"])
	}
}

// The app name is administrator-set and reaches the sign-in screen, which
// reads it before anyone has authenticated.
func TestPublicSettingsReflectTheConfiguredAppName(t *testing.T) {
	s := newServer(t).asAdmin()

	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"appName": "The Reading Room",
	}), http.StatusOK)

	adminToken := s.token
	s.token = ""

	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings/public", nil), http.StatusOK))
	if got["appName"] != "The Reading Room" {
		t.Errorf("public appName = %v, want The Reading Room", got["appName"])
	}
	// The public subset is an allowlist, not a projection of AppSettings: no
	// deployment detail may leak to an anonymous caller.
	for _, forbidden := range []string{"runtime", "defaultPageSize", "libraryRoot"} {
		if _, ok := got[forbidden]; ok {
			t.Errorf("public settings leak %q: %v", forbidden, got)
		}
	}

	s.token = adminToken
}

// jobs.* and audit.* are additive admin-only keys with documented defaults,
// partial merge semantics, and persistence across a re-read (A23).
func TestSettingsJobsAndAudit(t *testing.T) {
	s := newServer(t).asAdmin()

	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	jobs, _ := got["jobs"].(map[string]any)
	audit, _ := got["audit"].(map[string]any)
	if jobs == nil || audit == nil {
		t.Fatalf("settings must carry jobs and audit objects: %v", got)
	}
	cleanup, _ := jobs["deletedBooksCleanup"].(map[string]any)
	rescan, _ := jobs["libraryRescan"].(map[string]any)
	if cleanup["enabled"] != false || cleanup["retentionDays"] != float64(30) ||
		rescan["enabled"] != false || rescan["intervalHours"] != float64(24) ||
		audit["retentionDays"] != float64(365) {
		t.Errorf("defaults wrong: jobs=%v audit=%v", jobs, audit)
	}

	// Partial: set only the cleanup flag; siblings survive.
	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"jobs":  map[string]any{"deletedBooksCleanup": map[string]any{"enabled": true}},
		"audit": map[string]any{"retentionDays": 7},
	}), http.StatusOK)
	got = s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	cleanup = got["jobs"].(map[string]any)["deletedBooksCleanup"].(map[string]any)
	if cleanup["enabled"] != true || cleanup["retentionDays"] != float64(30) {
		t.Errorf("cleanup = %v, want enabled with retention 30 kept", cleanup)
	}
	if got["audit"].(map[string]any)["retentionDays"] != float64(7) {
		t.Errorf("audit = %v, want 7", got["audit"])
	}

	// Not on the public subset.
	s.token = ""
	pub := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings/public", nil), http.StatusOK))
	for _, k := range []string{"jobs", "audit"} {
		if _, ok := pub[k]; ok {
			t.Errorf("/settings/public must not expose %q", k)
		}
	}
}

func TestSettingsJobsAndAuditValidation(t *testing.T) {
	s := newServer(t).asAdmin()

	for name, body := range map[string]map[string]any{
		"audit retention below 7": {"audit": map[string]any{"retentionDays": 6}},
		"cleanup retention zero": {"jobs": map[string]any{
			"deletedBooksCleanup": map[string]any{"retentionDays": 0}}},
		"rescan interval zero": {"jobs": map[string]any{
			"libraryRescan": map[string]any{"intervalHours": 0}}},
		"mixed valid and invalid": {
			"jobs":  map[string]any{"libraryRescan": map[string]any{"enabled": true}},
			"audit": map[string]any{"retentionDays": -1}},
	} {
		t.Run(name, func(t *testing.T) {
			got := s.raw(s.expect(s.do(http.MethodPut, "/api/v1/settings", body), http.StatusBadRequest))
			if got["code"] != "VALIDATION_FAILED" {
				t.Errorf("code = %v, want VALIDATION_FAILED", got["code"])
			}
		})
	}

	// Rejected requests changed nothing.
	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	if got["jobs"].(map[string]any)["libraryRescan"].(map[string]any)["enabled"] != false {
		t.Errorf("rejected update leaked: %v", got["jobs"])
	}
}

// opds.enabled was removed (spec 007 FR-3, A2): the catalog is always on, so
// the settings resource no longer carries an opds block, and the strict
// decoder refuses one rather than pretending to store it.
func TestSettingsOPDSBlockRemoved(t *testing.T) {
	s := newServer(t).asAdmin()

	got := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings", nil), http.StatusOK))
	if _, ok := got["opds"]; ok {
		t.Errorf("settings still carry an opds block: %v", got)
	}

	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"opds": map[string]any{"enabled": true},
	}), http.StatusBadRequest)
	if n := len(s.auditRows(auditlog.ActionSettingsUpdate)); n != 0 {
		t.Errorf("a refused opds block wrote %d SETTINGS_UPDATE rows, want 0", n)
	}

	s.token = ""
	pub := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/settings/public", nil), http.StatusOK))
	if _, ok := pub["opds"]; ok {
		t.Errorf("/settings/public must not expose opds: %v", pub)
	}
}
