package api_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

const (
	opdsPath = "/opds"
	// opdsChallenge is the exact WWW-Authenticate value chain 1 sends with 401.
	opdsChallenge = `Basic realm="BookShop OPDS", charset="UTF-8"`

	actionOPDSAuthFailed  = auditlog.ActionOPDSAuthFailed
	actionOPDSRateLimited = auditlog.ActionOPDSRateLimited
)

// opdsReached marks a request that got past the middleware. The gate below
// answers it so a test can tell "authenticated" from every refusal, including
// the 404 the real chain gives an unrouted path.
const opdsReached = "reached"

// opdsGate is the server's chain-1 middleware in front of a handler that
// answers 200 "reached". It shares the server's stores, buckets and
// audit store with the real router, so it exercises the same OPDSAuth value.
func (s *server) opdsGate() http.Handler {
	s.t.Helper()

	r := chi.NewRouter()
	r.Use(middleware.WithClientIP(nil))
	r.Use(handler.WithAuditStore(s.audit))
	r.Route(opdsPath, func(r chi.Router) {
		r.Use(s.opdsAuth.Middleware())
		r.Get("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(opdsReached))
		})
	})
	return r
}

// opdsServer is a signed-in-as-admin server with the OPDS gate attached.
type opdsServer struct {
	*server
	gate http.Handler
	addr int
}

func newOPDSServer(t *testing.T) *opdsServer {
	t.Helper()
	s := newServer(t).asAdmin()
	return &opdsServer{server: s, gate: s.opdsGate()}
}

// addUser creates an account through the API and returns its id. The account
// password is "<name>-account-pw".
func (s *opdsServer) addUser(name string, perms map[string]bool) int64 {
	s.t.Helper()
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": name, "password": name + "-account-pw", "email": nil,
		"admin": false, "permissions": perms, "libraryIds": []int64{},
	}), http.StatusNoContent)
	return s.userID(name)
}

func (s *opdsServer) userID(name string) int64 {
	s.t.Helper()
	var id int64
	if err := s.pool.QueryRow(context.Background(),
		`SELECT id FROM users WHERE username = $1`, name).Scan(&id); err != nil {
		s.t.Fatal(err)
	}
	return id
}

// opdsReader is the usual subject: a member with no special capability.
// Every registered account may use the catalog with its own login (spec 007).
func (s *opdsServer) opdsReader(name string) int64 {
	s.t.Helper()
	return s.addUser(name, map[string]bool{})
}

// login is the HTTP Basic value an OPDS reader sends for the account: its
// username and account password.
func login(name string) string { return basic(name, passwordOf(name)) }

// basic builds the Authorization header value for the given pair.
func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// get drives GET /opds through the gate with the given Authorization
// header (empty means none) from the next client address.
func (s *opdsServer) get(authorization string) *httptest.ResponseRecorder {
	s.t.Helper()
	s.addr++
	return s.getFrom(fmt.Sprintf("192.0.2.%d:4000", 1+s.addr%250), authorization)
}

// getSame is get from a fixed client address, so one IP bucket is shared.
func (s *opdsServer) getSame(authorization string) *httptest.ResponseRecorder {
	s.t.Helper()
	return s.getFrom("192.0.2.200:4000", authorization)
}

func (s *opdsServer) getFrom(remote, authorization string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(http.MethodGet, opdsPath, nil)
	req.RemoteAddr = remote
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	s.gate.ServeHTTP(rec, req)
	return rec
}

// wantReached asserts the request passed authentication.
func (s *opdsServer) wantReached(rec *httptest.ResponseRecorder, what string) {
	s.t.Helper()
	if rec.Code != http.StatusOK || rec.Body.String() != opdsReached {
		s.t.Errorf("%s = %d %q, want to reach the handler (200 %q)", what, rec.Code, rec.Body, opdsReached)
	}
}

// wantUnauthorized asserts a 401 text/plain response carrying the challenge.
func (s *opdsServer) wantUnauthorized(rec *httptest.ResponseRecorder, what string) {
	s.t.Helper()
	if rec.Code != http.StatusUnauthorized {
		s.t.Errorf("%s = %d %q, want 401", what, rec.Code, rec.Body)
		return
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != opdsChallenge {
		s.t.Errorf("%s WWW-Authenticate = %q, want %q", what, got, opdsChallenge)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		s.t.Errorf("%s Content-Type = %q, want text/plain", what, ct)
	}
}

// wantAuditRows asserts how many audit rows carry the action.
func (s *opdsServer) wantAuditRows(action string, want int) {
	s.t.Helper()
	if got := len(s.auditRows(action)); got != want {
		s.t.Errorf("%s rows = %d, want %d", action, got, want)
	}
}

func itoa(v int64) string { return fmt.Sprintf("%d", v) }

// passwordOf is the account password addUser and asAdmin assign.
func passwordOf(name string) string {
	if name == "admin" {
		return "adminpassword"
	}
	return name + "-account-pw"
}
