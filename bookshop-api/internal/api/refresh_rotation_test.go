package api_test

import (
	"net/http"
	"testing"
)

// A refresh token is single use: refreshing rotates it, and presenting the old
// one again is refused with the frozen REFRESH_TOKEN_INVALID error (401) — not
// RATE_LIMITED, so the T109 refresh limiter is not what rejects the reuse. The
// rotated token keeps working.
func TestRefreshRotatesAndReuseFails(t *testing.T) {
	s := newServer(t)
	s.expect(s.do(http.MethodPost, "/api/v1/setup", map[string]any{
		"username": "admin", "password": "adminpassword", "email": nil,
	}), http.StatusNoContent)

	type tokens struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
	}
	refresh := func(token string) *tokenResult {
		rec := s.do(http.MethodPost, "/api/v1/auth/refresh", map[string]any{"refreshToken": token})
		return &tokenResult{code: rec.Code, body: s.raw(rec)}
	}

	var r1 tokens
	s.decode(s.expect(s.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "admin", "password": "adminpassword",
	}), http.StatusOK), &r1)
	if r1.RefreshToken == "" {
		t.Fatal("login returned no refresh token")
	}

	// R1 -> R2.
	res := refresh(r1.RefreshToken)
	if res.code != http.StatusOK {
		t.Fatalf("first refresh = %d: %v", res.code, res.body)
	}
	r2, _ := res.body["refreshToken"].(string)
	if r2 == "" || r2 == r1.RefreshToken {
		t.Fatalf("refresh did not rotate the token: %q", r2)
	}

	// R1 again: refused as an invalid refresh token, not rate limited.
	res = refresh(r1.RefreshToken)
	if res.code != http.StatusUnauthorized || res.body["code"] != "REFRESH_TOKEN_INVALID" {
		t.Fatalf("reuse of rotated token = %d %v, want 401 REFRESH_TOKEN_INVALID", res.code, res.body["code"])
	}
	if res.body["code"] == "RATE_LIMITED" {
		t.Fatal("reuse was rejected by the limiter, not by single-use rotation")
	}

	// R2 still works (three refresh requests so far, well under 10/min).
	res = refresh(r2)
	if res.code != http.StatusOK {
		t.Fatalf("refresh with the rotated token = %d: %v", res.code, res.body)
	}
}

type tokenResult struct {
	code int
	body map[string]any
}
