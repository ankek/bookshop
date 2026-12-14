package api_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Basic-auth middleware of chain 1 (spec 007 FR-2/FR-3; DEC-054 buckets,
// SC-007). The credential is the account's own username and password. The
// gate answers 200 "reached" for a request that passes authentication, so a
// refusal and a success are never confused with the 404 an unrouted path
// gives.

// FR-2/FR-3: a plain member with no special capability, presenting the login
// password, reaches the catalog. There is no master switch to turn on first.
func TestOPDSAuthLoginPasswordWithoutPermissionPasses(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	s.wantReached(s.get(login("reader")), "member with no capability, login password")
	s.wantAuditRows(actionOPDSAuthFailed, 0)
}

// A stored CAN_ACCESS_OPDS grant from an older build is neither required nor
// harmful, and is not on the wire.
func TestOPDSAuthLegacyPermissionIsTolerated(t *testing.T) {
	s := newOPDSServer(t)
	s.addUser("legacy", map[string]bool{"CAN_ACCESS_OPDS": true})

	s.wantReached(s.get(login("legacy")), "member created with the legacy capability")

	rec := s.expect(s.do(http.MethodGet, "/api/v1/users/"+itoa(s.userID("legacy")), nil), http.StatusOK)
	if strings.Contains(rec.Body.String(), "CAN_ACCESS_OPDS") {
		t.Errorf("user DTO still lists CAN_ACCESS_OPDS: %s", rec.Body)
	}
}

// A7: the first request of every client is unauthenticated; it earns a
// challenge and costs nothing.
func TestOPDSAuthMissingHeaderChallengesAtNoCost(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for range 25 {
		s.wantUnauthorized(s.getSame(""), "no Authorization")
	}
	s.wantAuditRows(actionOPDSAuthFailed, 0)
	s.wantAuditRows(actionOPDSRateLimited, 0)

	// No bucket was charged: a full burst of valid requests from the same
	// address still passes.
	for range 12 {
		s.wantReached(s.getSame(login("reader")), "valid request after missing headers")
	}
}

func TestOPDSAuthWrongPasswordIs401WithOneAuditRow(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	const wrong = "ZZZZ-not-the-password"
	s.wantUnauthorized(s.get(basic("reader", wrong)), "wrong password")

	row := s.onlyAuditRow(actionOPDSAuthFailed)
	if row.RemoteAddr == "" {
		t.Errorf("OPDS_AUTH_FAILED has no remote address: %+v", row)
	}
	if row.Actor == "" {
		t.Errorf("OPDS_AUTH_FAILED has an empty actor: %+v", row)
	}
	if len(row.Details) != 1 || row.Details["username"] != "reader" {
		t.Errorf("OPDS_AUTH_FAILED details = %v, want exactly username=reader", row.Details)
	}
	for k, v := range row.Details {
		if text, _ := v.(string); strings.Contains(text, "ZZZZ") || strings.Contains(strings.ToUpper(k), "PASSWORD") {
			t.Errorf("OPDS_AUTH_FAILED details leak the presented password: %s=%v", k, v)
		}
	}
}

// An unknown username is the same 401 and audit row as a wrong password, so
// the catalog cannot enumerate accounts. Another account's password does not
// open this one.
func TestOPDSAuthUnknownUserOrOtherPasswordIs401(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")
	s.opdsReader("other")

	s.wantUnauthorized(s.get(basic("nobody", passwordOf("reader"))), "unknown username")
	s.wantUnauthorized(s.get(basic("other", passwordOf("reader"))), "other with reader's password")
	s.wantAuditRows(actionOPDSAuthFailed, 2)

	// The username lookup ignores case, like the login itself.
	s.wantReached(s.get(basic("READER", passwordOf("reader"))), "reader's name in capitals")
}

// The administrator authenticates with the login password too.
func TestOPDSAuthAdministratorPasses(t *testing.T) {
	s := newOPDSServer(t)
	s.wantReached(s.get(login("admin")), "administrator")
}

// DEC-051: Bearer is not accepted on chain 1, valid or not.
func TestOPDSAuthBearerIsRejectedWithTheChallenge(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	s.wantUnauthorized(s.get("Bearer "+s.token), "a valid access token")
	s.wantUnauthorized(s.get("Bearer garbage"), "a garbage bearer value")
}

// A changed password takes effect on the next request, even though a verified
// credential is remembered between requests.
func TestOPDSAuthPasswordChangeFailsOnTheNextRequest(t *testing.T) {
	s := newOPDSServer(t)
	id := s.opdsReader("reader")
	s.wantReached(s.get(login("reader")), "before the change")

	s.expect(s.do(http.MethodPut, "/api/v1/users/"+itoa(id)+"/password",
		map[string]any{"newPassword": "a-brand-new-password", "currentPassword": passwordOf("reader")}),
		http.StatusNoContent)

	s.wantUnauthorized(s.get(login("reader")), "the old password after the change")
	s.wantReached(s.get(basic("reader", "a-brand-new-password")), "the new password")
}

func TestOPDSAuthDeletedUserIs401(t *testing.T) {
	s := newOPDSServer(t)
	id := s.opdsReader("reader")
	s.wantReached(s.get(login("reader")), "before deletion")

	s.expect(s.do(http.MethodDelete, "/api/v1/users/"+itoa(id), nil), http.StatusNoContent)
	s.wantUnauthorized(s.get(login("reader")), "after the account was deleted")
}

// A password containing a colon survives the Basic split (RFC 7617: the
// first colon separates the username).
func TestOPDSAuthPasswordWithColon(t *testing.T) {
	s := newOPDSServer(t)
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "colon", "password": "pass:word:1234", "email": nil,
		"admin": false, "permissions": map[string]bool{}, "libraryIds": []int64{},
	}), http.StatusNoContent)

	s.wantReached(s.get(basic("colon", "pass:word:1234")), "password with colons")
}

// A presented credential that cannot be parsed or is empty is a bad credential
// (it costs and is audited), unlike an absent header.
func TestOPDSAuthMalformedOrEmptyCredentialsAreBadCredentials(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	b64 := func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }
	cases := map[string]string{
		"not base64":         "Basic !!!not-base64!!!",
		"no colon":           "Basic " + b64("readeronly"),
		"empty username":     basic("", passwordOf("reader")),
		"empty password":     basic("reader", ""),
		"both empty":         "Basic " + b64(":"),
		"empty Basic token":  "Basic ",
		"wrong scheme":       "Digest username=\"reader\"",
		"Basic without sep.": "Basicabc",
	}
	want := 0
	for name, header := range cases {
		rec := s.get(header)
		s.wantUnauthorized(rec, name)
		if header == "Basic " || header == "Basicabc" || strings.HasPrefix(header, "Digest") {
			// An unusable header may be treated as absent or as bad; either
			// way it is never accepted. Only the parseable-but-wrong ones are
			// required to be audited below.
			continue
		}
		want++
	}
	if got := len(s.auditRows(actionOPDSAuthFailed)); got < want {
		t.Errorf("OPDS_AUTH_FAILED rows = %d, want at least %d (one per malformed or empty credential)", got, want)
	}
}

// FR-023 / A4: 10 failures from one address, then the address is refused.
func TestOPDSAuthTenFailuresFromOneAddressRateLimit(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for range 10 {
		s.wantUnauthorized(s.getSame(basic("reader", "WRONG")), "failure before the limit")
	}
	s.wantAuditRows(actionOPDSAuthFailed, 10)
	s.wantAuditRows(actionOPDSRateLimited, 0)

	for i := 1; i <= 3; i++ {
		// Even the right password is refused once the address is limited.
		rec := s.getSame(login("reader"))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("refusal %d = %d %q, want 429", i, rec.Code, rec.Body)
		}
		if got := rec.Header().Get("Retry-After"); got != "60" {
			t.Errorf("Retry-After = %q, want 60", got)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Errorf("429 Content-Type = %q, want text/plain", ct)
		}
		s.wantAuditRows(actionOPDSRateLimited, i)
	}
	s.wantAuditRows(actionOPDSAuthFailed, 10)

	// A refused request is audited with the client address.
	rows := s.auditRows(actionOPDSRateLimited)
	if rows[0].RemoteAddr == "" || rows[0].Actor == "" {
		t.Errorf("OPDS_RATE_LIMITED row = %+v, want actor and remote address", rows[0])
	}

	// A request with no header is still only a challenge: it never reaches the
	// bucket check.
	s.wantUnauthorized(s.getSame(""), "no Authorization from a limited address")

	// The ten failures also spent reader's username bucket (DEC-054), so reader
	// is refused from every address until it refills.
	if rec := s.getFrom("198.51.100.7:5000", login("reader")); rec.Code != http.StatusTooManyRequests {
		t.Errorf("reader from another address = %d %q, want 429 (username bucket spent)", rec.Code, rec.Body)
	}

	// Another address with another account is unaffected: the address bucket is per address.
	s.opdsReader("other")
	s.wantReached(s.getFrom("198.51.100.8:5000", login("other")), "an unrelated address and account")
}

// The username bucket holds across addresses, so a botnet cannot spread one
// account's guesses.
func TestOPDSAuthTenFailuresForOneUsernameRateLimit(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for range 10 {
		s.wantUnauthorized(s.get(basic("Reader", "WRONG")), "failure from a fresh address")
	}
	rec := s.get(login("reader"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("11th attempt for the account = %d %q, want 429", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Errorf("Retry-After = %q, want 60", got)
	}
	s.wantAuditRows(actionOPDSRateLimited, 1)
}

// SC-007: successful use is never limited.
func TestOPDSAuthHundredSuccessfulRequestsAreNeverLimited(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for i := range 100 {
		rec := s.getSame(login("reader"))
		if rec.Code != http.StatusOK || rec.Body.String() != opdsReached {
			t.Fatalf("request %d = %d %q, want to reach the handler", i+1, rec.Code, rec.Body)
		}
	}
	s.wantAuditRows(actionOPDSRateLimited, 0)
}

// FR-024: OPDS failures live in their own buckets; the web login keeps working.
func TestOPDSAuthFailuresDoNotAffectWebLogin(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for range 10 {
		s.getSame(basic("reader", "WRONG"))
	}
	if rec := s.getSame(login("reader")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("OPDS not limited = %d, want 429 (precondition)", rec.Code)
	}

	// Same username, and the address the OPDS requests came from.
	for _, name := range []string{"reader", "admin"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			strings.NewReader(`{"username":"`+name+`","password":"`+passwordOf(name)+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "192.0.2.200:4000"
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("web login as %s after OPDS failures = %d %q, want 200", name, rec.Code, rec.Body)
		}
	}
}

// The real router puts the middleware in front of /opds, with and without
// the trailing slash.
func TestOPDSAuthIsMountedOnTheRouter(t *testing.T) {
	s := newOPDSServer(t)
	s.opdsReader("reader")

	for _, path := range []string{opdsPath, opdsPath + "/"} {
		rec := s.routerReq(http.MethodGet, path, "")
		s.wantUnauthorized(rec, "GET "+path+" with no Authorization on the real router")

		rec = s.routerReq(http.MethodGet, path, "Bearer "+s.token)
		s.wantUnauthorized(rec, "GET "+path+" with a valid Bearer on the real router")
	}
}
