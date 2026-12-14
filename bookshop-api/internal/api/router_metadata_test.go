package api_test

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// The M2 router skeleton (T010, research.md R-3): every M2 route is
// registered behind chain 8 with its DEC-076 permission gate and answers with
// its real handler (T052 removed the last stub). The 401/403
// expectations must not change.

// metadataRoute is one M2 route. perm is the capability that unlocks it; the
// empty permission means administrators only.
type metadataRoute struct {
	group   string // T011 subtest group: PUT, Candidates, Cover, Bulk, Refresh, Proposals, Providers
	method  string
	path    string // concrete request path
	pattern string // the chi pattern the path must resolve to
	perm    domain.Permission
}

const adminOnly domain.Permission = ""

var metadataRoutes = []metadataRoute{
	{"PUT", http.MethodPut, "/api/v1/books/7/metadata", "/api/v1/books/{id}/metadata", domain.PermEditMetadata},
	{"Candidates", http.MethodPost, "/api/v1/books/7/metadata/candidates", "/api/v1/books/{id}/metadata/candidates", domain.PermEditMetadata},
	{"Cover", http.MethodPost, "/api/v1/books/7/cover", "/api/v1/books/{id}/cover", domain.PermEditMetadata},
	{"Cover", http.MethodPost, "/api/v1/books/7/cover/fetch", "/api/v1/books/{id}/cover/fetch", domain.PermEditMetadata},
	{"Cover", http.MethodPost, "/api/v1/books/7/cover/generate", "/api/v1/books/{id}/cover/generate", domain.PermEditMetadata},
	{"Bulk", http.MethodPost, "/api/v1/books/metadata/bulk-edit", "/api/v1/books/metadata/bulk-edit", domain.PermBulkEdit},
	{"Refresh", http.MethodPost, "/api/v1/metadata/refresh", "/api/v1/metadata/refresh", domain.PermBulkMetadataRefresh},
	{"Refresh", http.MethodGet, "/api/v1/metadata/refresh/abc-123/summary", "/api/v1/metadata/refresh/{taskId}/summary", domain.PermBulkMetadataRefresh},
	{"Proposals", http.MethodGet, "/api/v1/metadata/proposals", "/api/v1/metadata/proposals", domain.PermBulkMetadataRefresh},
	{"Proposals", http.MethodGet, "/api/v1/metadata/proposals/9", "/api/v1/metadata/proposals/{id}", domain.PermBulkMetadataRefresh},
	{"Proposals", http.MethodPost, "/api/v1/metadata/proposals/apply", "/api/v1/metadata/proposals/apply", domain.PermBulkMetadataRefresh},
	{"Proposals", http.MethodPost, "/api/v1/metadata/proposals/reject", "/api/v1/metadata/proposals/reject", domain.PermBulkMetadataRefresh},
	{"Providers", http.MethodGet, "/api/v1/metadata/providers", "/api/v1/metadata/providers", adminOnly},
}

func (r metadataRoute) name() string { return r.group + " " + r.method + " " + r.path }

// TestRouterMetadataRoutesResolve checks the routing table itself, with no
// database: every M2 path resolves to its own pattern (so the static
// bulk-edit route is never swallowed by /books/{id}, and /proposals/apply is
// never read as /proposals/{id}), and a router built with none of the M2
// handlers wired still registers every route (nil-safe Deps).
func TestRouterMetadataRoutesResolve(t *testing.T) {
	mux, ok := api.New(api.Deps{}).(*chi.Mux)
	if !ok {
		t.Fatal("api.New no longer returns a *chi.Mux; adapt this test")
	}
	for _, rt := range metadataRoutes {
		rctx := chi.NewRouteContext()
		if got := mux.Find(rctx, rt.method, rt.path); got != rt.pattern {
			t.Errorf("%s resolves to %q, want %q", rt.name(), got, rt.pattern)
		}
	}
}

// The static-vs-param precedence that matters most: bulk-edit lives under
// /books, beside a dozen /books/{id}/… routes. "metadata" must never be
// parsed as a book id, for any method.
func TestRouterMetadataBulkEditNotSwallowedByBookID(t *testing.T) {
	mux := api.New(api.Deps{}).(*chi.Mux)

	rctx := chi.NewRouteContext()
	if got := mux.Find(rctx, http.MethodPost, "/api/v1/books/metadata/bulk-edit"); got != "/api/v1/books/metadata/bulk-edit" {
		t.Fatalf("bulk-edit resolves to %q", got)
	}
	if id := rctx.URLParam("id"); id != "" {
		t.Errorf("bulk-edit bound {id}=%q; the static route must win", id)
	}

	// The neighbouring param routes still bind a real id.
	rctx = chi.NewRouteContext()
	if got := mux.Find(rctx, http.MethodPut, "/api/v1/books/42/metadata"); got != "/api/v1/books/{id}/metadata" {
		t.Fatalf("PUT metadata resolves to %q", got)
	}
	if id := rctx.URLParam("id"); id != "42" {
		t.Errorf("PUT /books/42/metadata bound {id}=%q, want 42", id)
	}
}

// Over the fully wired application: the bulk-edit request reaches the bulk
// handler (its own gate and its own 501), not a /books/{id} handler that
// would answer 400/404 for the id "metadata".
func TestRouterMetadataBulkEditPrecedence(t *testing.T) {
	admin := newServer(t).asAdmin()
	addPermUser(t, admin, "editor", domain.PermEditMetadata)

	rec := admin.do(http.MethodPost, "/api/v1/books/metadata/bulk-edit", map[string]any{"bookIds": []int64{1, 2}})
	wantMetadataError(t, admin, rec, http.StatusBadRequest, "VALIDATION_FAILED", "admin bulk-edit")

	// CAN_EDIT_METADATA alone does not open bulk edit: the refusal names
	// CAN_BULK_EDIT, so the request met the bulk route's own gate.
	editor := admin.as("editor")
	rec = editor.do(http.MethodPost, "/api/v1/books/metadata/bulk-edit", map[string]any{"bookIds": []int64{1}})
	body := wantMetadataError(t, editor, rec, http.StatusForbidden, "FORBIDDEN", "editor bulk-edit")
	if msg, _ := body["message"].(string); !strings.Contains(msg, string(domain.PermBulkEdit)) {
		t.Errorf("editor bulk-edit message = %q, want it to name %s", msg, domain.PermBulkEdit)
	}
}

// Every M2 route is behind chain 8: no credential, or a forged one, is the
// JSON 401 and never reaches the permission gate or the stub.
func TestRouterMetadataRequiresAuth(t *testing.T) {
	s := newServer(t)
	for _, rt := range metadataRoutes {
		t.Run(rt.name(), func(t *testing.T) {
			for what, header := range map[string]string{
				"no token":     "",
				"forged token": "Bearer not.a.jwt",
				"basic":        "Basic YWRtaW46YWRtaW5wYXNzd29yZA==",
			} {
				req := httptest.NewRequest(rt.method, rt.path, nil)
				if header != "" {
					req.Header.Set("Authorization", header)
				}
				rec := httptest.NewRecorder()
				s.handler.ServeHTTP(rec, req)
				wantMetadataError(t, s, rec, http.StatusUnauthorized, "UNAUTHORIZED", what)
			}
		})
	}
}

// DEC-076 wiring: each route opens to exactly its own capability. A user
// holding one capability reaches that capability's routes and gets 403
// everywhere else; a user with none gets 403 everywhere; provider status is
// administrators only; an administrator reaches every handler.
func TestRouterMetadataPermissions(t *testing.T) {
	admin := newServer(t).asAdmin()

	users := map[string]domain.Permission{
		"nocaps":    "",
		"editor":    domain.PermEditMetadata,
		"bulkedit":  domain.PermBulkEdit,
		"refresher": domain.PermBulkMetadataRefresh,
	}
	clients := map[string]*server{"admin": admin}
	names := []string{"admin"}
	for name, perm := range users {
		addPermUser(t, admin, name, perm)
		clients[name] = admin.as(name)
		names = append(names, name)
	}
	sort.Strings(names)

	for _, rt := range metadataRoutes {
		t.Run(rt.name(), func(t *testing.T) {
			for _, name := range names {
				c := clients[name]
				allowed := name == "admin" || (rt.perm != adminOnly && users[name] == rt.perm)
				rec := c.do(rt.method, rt.path, nil)
				if allowed && (rt.group == "PUT" || rt.group == "Candidates" || rt.group == "Cover") {
					// T013, T028, T020: the PUT, candidates and cover handlers
					// are live; book 7 does not exist, so the visibility check
					// answers first.
					wantMetadataError(t, c, rec, http.StatusNotFound, "BOOK_NOT_FOUND", name)
				} else if allowed && rt.group == "Refresh" && rt.method == http.MethodPost {
					// T036: the refresh handler is live; an empty body is a
					// validation failure.
					wantMetadataError(t, c, rec, http.StatusBadRequest, "VALIDATION_FAILED", name)
				} else if allowed && rt.group == "Refresh" {
					// T036: the summary of an unknown task.
					wantMetadataError(t, c, rec, http.StatusNotFound, "TASK_NOT_FOUND", name)
				} else if allowed && rt.group == "Proposals" && rt.method == http.MethodPost {
					// T037: the proposals handlers are live; an empty body is a
					// validation failure.
					wantMetadataError(t, c, rec, http.StatusBadRequest, "VALIDATION_FAILED", name)
				} else if allowed && rt.group == "Proposals" && strings.HasSuffix(rt.path, "/9") {
					// T037: an unknown proposal.
					wantMetadataError(t, c, rec, http.StatusNotFound, "PROPOSAL_NOT_FOUND", name)
				} else if allowed && rt.group == "Proposals" {
					// T037: the list is live and empty.
					if rec.Code != http.StatusOK {
						t.Errorf("%s: proposals list = %d %s, want 200", name, rec.Code, rec.Body)
					}
				} else if allowed && rt.group == "Bulk" {
					// T043: the bulk handler is live; an empty body is a
					// validation failure.
					wantMetadataError(t, c, rec, http.StatusBadRequest, "VALIDATION_FAILED", name)
				} else if allowed {
					// T052: provider status is live (administrators only).
					if rec.Code != http.StatusOK {
						t.Errorf("%s: provider status = %d %s, want 200", name, rec.Code, rec.Body)
					}
				} else {
					wantMetadataError(t, c, rec, http.StatusForbidden, "FORBIDDEN", name)
				}
			}
		})
	}
}

// addPermUser creates a non-admin user holding at most one capability, with
// the password convention of server.as.
func addPermUser(t *testing.T, admin *server, name string, perm domain.Permission) {
	t.Helper()
	perms := map[string]bool{}
	if perm != "" {
		perms[string(perm)] = true
	}
	admin.expect(admin.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": name, "password": name + "password", "email": nil,
		"admin": false, "permissions": perms, "libraryIds": []int64{},
	}), http.StatusNoContent)
}

// wantMetadataError asserts the frozen ApiError body: exactly the six keys,
// the code, the status mirrored in the body, and the request path.
func wantMetadataError(t *testing.T, s *server, rec *httptest.ResponseRecorder, status int, code, what string) map[string]any {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s: status = %d %s, want %d %s", what, rec.Code, rec.Body, status, code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "json") {
		t.Errorf("%s: Content-Type = %q, want JSON", what, ct)
	}
	body := s.raw(rec)
	if body["code"] != code {
		t.Errorf("%s: code = %v, want %s", what, body["code"], code)
	}
	if body["status"] != float64(status) {
		t.Errorf("%s: body status = %v, want %d", what, body["status"], status)
	}
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if got, want := strings.Join(keys, ","), "code,details,message,path,status,timestamp"; got != want {
		t.Errorf("%s: body keys = %s, want %s", what, got, want)
	}
	return body
}
