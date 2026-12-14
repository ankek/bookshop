package handler

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// A92: audit_log.remote_address must not be forgeable through X-Forwarded-For.
func TestAuditRemoteAddrHonoursXFFOnlyFromTrustedProxy(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}

	tests := []struct {
		name, remote, xff, want string
	}{
		{"spoofed XFF from untrusted peer is ignored", "203.0.113.9:5555", "1.2.3.4", "203.0.113.9"},
		{"spoofed chain from untrusted peer is ignored", "203.0.113.9:5555", "1.2.3.4, 10.0.0.2", "203.0.113.9"},
		{"trusted proxy XFF is honoured", "10.0.0.1:5555", "198.51.100.7", "198.51.100.7"},
		{"forged left entry behind trusted proxy is skipped", "10.0.0.1:5555", "6.6.6.6, 198.51.100.7", "198.51.100.7"},
		{"IPv6 peer, port stripped", "[2001:db8::5]:443", "", "2001:db8::5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeAuditStore{}
			h := middleware.WithClientIP(trusted)(WithAuditStore(store)(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					audit(r, auditlog.ActionLogout)
					w.WriteHeader(http.StatusNoContent)
				})))
			r := httptest.NewRequest(http.MethodPost, "/x", nil)
			r.RemoteAddr = tt.remote
			if tt.xff != "" {
				r.Header.Set("X-Forwarded-For", tt.xff)
			}
			h.ServeHTTP(httptest.NewRecorder(), r)

			if len(store.entries) != 1 || store.entries[0].RemoteAddr != tt.want {
				t.Fatalf("audit rows = %+v, want one with RemoteAddr %q", store.entries, tt.want)
			}
		})
	}
}

// Without the router middleware (and so without TRUSTED_PROXIES) the header is
// never trusted.
func TestAuditRemoteAddrIgnoresXFFWithoutMiddleware(t *testing.T) {
	store := &fakeAuditStore{}
	h := WithAuditStore(store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		audit(r, auditlog.ActionLogout)
	}))
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	r.RemoteAddr = "203.0.113.9:1"
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if got := store.entries[0].RemoteAddr; got != "203.0.113.9" {
		t.Fatalf("RemoteAddr = %q, want 203.0.113.9", got)
	}
}
