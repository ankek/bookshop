package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The real router's chain ordering for OPDS (D12, SC-006, FR-025, NFR-07):
// chain 1 takes /opds/** with Basic only, chain 8 keeps Bearer only,
// and the two never accept each other's credential. These tests drive
// s.handler, the fully wired router, not the isolated gate.

// routerReq sends one request through the whole router with an explicit
// Authorization header (empty means none), from a fixed client address.
func (s *opdsServer) routerReq(method, path, authorization string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "192.0.2.77:4000"
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func wantPlainText(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("%s Content-Type = %q, want text/plain", what, ct)
	}
	if strings.HasPrefix(strings.TrimSpace(rec.Body.String()), "{") {
		t.Errorf("%s body = %q, want plain text, not the JSON error shape", what, rec.Body)
	}
}

func wantAPIError(t *testing.T, s *opdsServer, rec *httptest.ResponseRecorder, status int, what string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s = %d %q, want %d", what, rec.Code, rec.Body, status)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "json") {
		t.Errorf("%s Content-Type = %q, want JSON", what, ct)
	}
	body := s.raw(rec)
	if body["code"] == nil || body["status"] != float64(status) {
		t.Errorf("%s body = %v, want an ApiError with code and status %d", what, body, status)
	}
}

// A Bearer token is chain 8's credential; chain 1 refuses it with the Basic
// challenge and plain text.
func TestOPDSRouterBearerOnOPDSIsBasicChallenge(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	rec := s.routerReq(http.MethodGet, opdsPath, "Bearer "+s.token)
	s.wantUnauthorized(rec, "valid Bearer on /opds")
	wantPlainText(t, rec, "valid Bearer on /opds")
}

// A valid Basic login is chain 1's credential; chain 8 refuses it with the
// ordinary JSON 401 and no Basic challenge.
func TestOPDSRouterBasicOnBooksIsJSON401(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	rec := s.routerReq(http.MethodGet, "/api/v1/books", login("reader"))
	wantAPIError(t, s, rec, http.StatusUnauthorized, "valid Basic on /api/v1/books")
	if got := rec.Header().Get("WWW-Authenticate"); strings.HasPrefix(strings.ToLower(got), "basic") {
		t.Errorf("chain 8 sent a Basic challenge %q", got)
	}
}

func TestOPDSRouterUnknownPathIsPlainText404(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := s.routerReq(method, opdsPath+"/nope", login("reader"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s /opds/nope = %d %q, want 404", method, rec.Code, rec.Body)
		}
		wantPlainText(t, rec, method+" /opds/nope")
	}
}

func TestOPDSRouterPostIs405PlainTextWithAllow(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	rec := s.routerReq(http.MethodPost, opdsPath, login("reader"))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /opds = %d %q, want 405", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q, want %q", got, "GET, HEAD")
	}
	wantPlainText(t, rec, "POST /opds")
}

// /api/v2/opds is reserved for OPDS 2.0 and not mounted: it falls to the
// API's JSON 404, not to chain 1, and it never asks for credentials.
func TestOPDSRouterV2IsNotMounted(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for name, header := range map[string]string{
		"no credentials": "",
		"valid Basic":    login("reader"),
	} {
		rec := s.routerReq(http.MethodGet, "/api/v2/opds", header)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: GET /api/v2/opds = %d %q, want 404", name, rec.Code, rec.Body)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "" {
			t.Errorf("%s: GET /api/v2/opds sent a challenge %q", name, got)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
			t.Errorf("%s: GET /api/v2/opds Content-Type = text/plain; want the JSON 404", name)
		}
	}
	wantAPIError(t, s, s.routerReq(http.MethodGet, "/api/v2/opds", ""), http.StatusNotFound, "GET /api/v2/opds")
}

// Spec 007 A1: the old /api/v1/opds mount is gone, not redirected. Even with
// a valid Basic login it is the API's JSON 404, never a feed or a challenge.
func TestOPDSRouterOldAPIPathIsGone(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for _, path := range []string{"/api/v1/opds", "/api/v1/opds/", "/api/v1/opds/books", "/api/v1/opds/search.xml"} {
		for name, header := range map[string]string{"no credentials": "", "valid Basic": login("reader")} {
			rec := s.routerReq(http.MethodGet, path, header)
			wantAPIError(t, s, rec, http.StatusNotFound, name+": GET "+path)
			if got := rec.Header().Get("WWW-Authenticate"); got != "" {
				t.Errorf("%s: GET %s sent a challenge %q", name, path, got)
			}
		}
	}
	for _, path := range []string{"/api/v1/opds-credentials", "/api/v1/opds-credentials/1"} {
		wantAPIError(t, s, s.routerReq(http.MethodGet, path, "Bearer "+s.token), http.StatusNotFound, "GET "+path)
	}
}

// FR-1: /opds/ (and /opds) serve the root navigation feed on the real router,
// and every link in it is under /opds.
func TestOPDSRouterRootFeedAtTopLevel(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for _, path := range []string{"/opds/", "/opds"} {
		rec := s.routerReq(http.MethodGet, path, login("reader"))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q, want 200", path, rec.Code, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "atom+xml") {
			t.Errorf("GET %s Content-Type = %q, want Atom", path, ct)
		}
		body := rec.Body.String()
		if strings.Contains(body, "/api/v1/") {
			t.Errorf("GET %s feed still links under /api/v1: %s", path, body)
		}
		for _, want := range []string{`href="/opds"`, `href="/opds/recent"`, `href="/opds/search.xml"`} {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s feed lacks %s:\n%s", path, want, body)
			}
		}
	}
}

// Chain 4 stays ahead of chain 8 and clear of chain 1: a cover token still
// opens its own book's cover with no Authorization header.
func TestOPDSRouterCoverTokenRouteStillWorks(t *testing.T) {
	s := newOPDSServer(t)
	writeEPUBWithCover(t, s.root, "Dune.epub", "Dune")
	s.scan(s.createLibrary("Fiction"))

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	bookID := int64(page["content"].([]any)[0].(map[string]any)["id"].(float64))
	minted := s.raw(s.expect(s.do(http.MethodGet,
		fmt.Sprintf("/api/v1/books/%d/cover-token", bookID), nil), http.StatusOK))
	token, _ := minted["token"].(string)
	if token == "" {
		t.Fatalf("no token in %v", minted)
	}

	rec := s.routerReq(http.MethodGet, fmt.Sprintf("/api/v1/media/book/%d/cover?token=%s", bookID, token), "")
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("cover with token = %d (%d bytes), want 200 with an image", rec.Code, rec.Body.Len())
	}
}
