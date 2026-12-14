package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// A92 end to end: through the real router and the real audit table, a spoofed
// X-Forwarded-For from an untrusted peer (no TRUSTED_PROXIES) never becomes
// audit_log.remote_address, for failures and for rate-limit refusals alike.
func TestAuditRemoteAddressIgnoresSpoofedXFF(t *testing.T) {
	s := newServer(t)

	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Forwarded-For", "6.6.6.6")
		r.RemoteAddr = "198.51.100.23:40000"
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, r)
		return rec
	}

	for range 10 {
		post("/api/v1/auth/login", `{"username":"ghost","password":"nope-nope"}`)
	}
	if rec := post("/api/v1/auth/login", `{"username":"ghost","password":"nope-nope"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("11th login = %d, want 429", rec.Code)
	}

	for _, action := range []string{auditlog.ActionLoginFailure, auditlog.ActionLoginRateLimited} {
		rows := s.auditRows(action)
		if len(rows) == 0 {
			t.Fatalf("no %s rows", action)
		}
		for _, row := range rows {
			if row.RemoteAddr != "198.51.100.23" {
				t.Errorf("%s remote_address = %q, want 198.51.100.23 (XFF must not reach the audit row)", action, row.RemoteAddr)
			}
		}
	}

	// One row, actor, remote address, UTC time.
	row := s.onlyAuditRow(auditlog.ActionLoginRateLimited)
	if row.Actor != "anonymous" || row.OccurredAt.IsZero() || row.OccurredAt.Location().String() != "UTC" {
		t.Errorf("LOGIN_RATE_LIMITED row = %+v", row)
	}
}
