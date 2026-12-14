package api_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// seedAudit appends rows with fixed timestamps so the pages are deterministic.
func seedAudit(t *testing.T, s *server) {
	t.Helper()
	base := time.Date(2026, 9, 14, 21, 40, 0, 0, time.UTC)
	for i, e := range []auditlog.Entry{
		{Action: auditlog.ActionLoginFailure, Actor: "Golden", RemoteAddr: "192.0.2.10",
			Details: map[string]any{"username": "anton"}},
		{Action: auditlog.ActionSettingsUpdate, Actor: "Golden", RemoteAddr: "192.0.2.11",
			Details: map[string]any{"changed": "appName"}},
		{Action: auditlog.ActionLoginFailure, Actor: "Golden", RemoteAddr: "192.0.2.12"},
		{Action: auditlog.ActionLoginFailure, Actor: "other", RemoteAddr: "192.0.2.13"},
	} {
		e.OccurredAt = base.Add(time.Duration(i) * time.Minute)
		if _, err := s.audit.Append(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAuditLogsGolden(t *testing.T) {
	s := newServer(t).asAdmin()
	seedAudit(t, s)

	// Default sort (occurredAt desc), actor matched case-insensitively.
	rec := s.expect(s.do(http.MethodGet, "/api/v1/audit-logs?actor=golden", nil), http.StatusOK)
	assertGolden(t, "audit-logs", rec.Body.Bytes())

	q := url.Values{
		"action": {"LOGIN_FAILURE", "SETTINGS_UPDATE"}, "actor": {"GOLDEN"},
		"from": {"2026-09-14T21:41:00Z"}, "to": {"2026-09-14T21:43:00Z"},
		"sort": {"action,asc"}, "size": {"1"}, "page": {"1"},
	}
	rec = s.expect(s.do(http.MethodGet, "/api/v1/audit-logs?"+q.Encode(), nil), http.StatusOK)
	assertGolden(t, "audit-logs-filtered", rec.Body.Bytes())
}

func TestAuditLogsQueryValidation(t *testing.T) {
	s := newServer(t).asAdmin()
	seedAudit(t, s)

	for _, tc := range []struct {
		query string
		want  int
		code  string
	}{
		{"sort=hash,asc", 400, "INVALID_SORT_FIELD"},
		{"sort=occurredAt,asc&sort=actor,asc", 400, "VALIDATION_FAILED"},
		{"from=yesterday", 400, "VALIDATION_FAILED"},
		{"to=2026-09-14", 400, "VALIDATION_FAILED"},
		{"sort=actor,asc", 200, ""},
		{"sort=action,desc", 200, ""},
	} {
		rec := s.do(http.MethodGet, "/api/v1/audit-logs?"+tc.query, nil)
		if rec.Code != tc.want {
			t.Errorf("%s = %d, want %d: %s", tc.query, rec.Code, tc.want, rec.Body)
			continue
		}
		if tc.code != "" && s.raw(rec)["code"] != tc.code {
			t.Errorf("%s code = %v, want %s", tc.query, s.raw(rec)["code"], tc.code)
		}
	}

	// Items never expose the row hash.
	body := s.expect(s.do(http.MethodGet, "/api/v1/audit-logs", nil), http.StatusOK).Body.String()
	for _, k := range []string{"rowHash", "row_hash", "hash"} {
		if strings.Contains(body, `"`+k+`"`) {
			t.Errorf("response exposes %q", k)
		}
	}
}

func TestAuditVerifyGolden(t *testing.T) {
	s := newServer(t).asAdmin()
	rec := s.expect(s.do(http.MethodPost, "/api/v1/audit-logs/verify", nil), http.StatusAccepted)
	assertGolden(t, "audit-verify", rec.Body.Bytes())

	id := s.raw(rec)["id"].(string)
	waitForTask(t, s, id)
	task := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/tasks/"+id, nil), http.StatusOK))
	if task["type"] != "AUDIT_VERIFY" || task["status"] != "COMPLETED" {
		t.Errorf("verify task = %v/%v, want AUDIT_VERIFY/COMPLETED (error %v)",
			task["type"], task["status"], task["error"])
	}
}

func TestAuditLogsAdminOnly(t *testing.T) {
	s := newServer(t).asAdmin()
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "reader", "password": "readerpassword", "email": nil,
		"admin": false, "permissions": map[string]bool{},
	}), http.StatusNoContent)

	s.login("reader", "readerpassword")
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/audit-logs"},
		{http.MethodPost, "/api/v1/audit-logs/verify"},
	} {
		if rec := s.do(tc.method, tc.path, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as non-admin = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}
	if n := len(s.auditRows(auditlog.ActionAuditVerifyStart)); n != 0 {
		t.Errorf("forbidden verify wrote %d audit rows", n)
	}

	s.token = ""
	if rec := s.do(http.MethodGet, "/api/v1/audit-logs", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", rec.Code)
	}
}
