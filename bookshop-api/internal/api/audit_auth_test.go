package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// auditRows returns every stored row with the given action, oldest first.
func (s *server) auditRows(action string) []auditlog.Entry {
	s.t.Helper()
	rows, _, err := s.audit.List(context.Background(),
		auditlog.Filter{Action: action}, auditlog.Page{Limit: 100, Direction: "asc"})
	if err != nil {
		s.t.Fatal(err)
	}
	return rows
}

func (s *server) onlyAuditRow(action string) auditlog.Entry {
	s.t.Helper()
	rows := s.auditRows(action)
	if len(rows) != 1 {
		s.t.Fatalf("%s rows = %d, want 1: %+v", action, len(rows), rows)
	}
	return rows[0]
}

// The password must appear in no stored row and no log line, for success and
// failure alike.
func TestAuthAndSettingsAuditCoverage(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	const pw = "adminpassword"
	const wrongPw = "totally-wrong-pw-9271"

	s := newServer(t)
	anon := &server{t: t, handler: s.handler, root: s.root, audit: s.audit}

	// Setup.
	anon.expect(anon.do(http.MethodPost, "/api/v1/setup", map[string]any{
		"username": "admin", "password": pw, "email": nil,
	}), http.StatusNoContent)
	setup := s.onlyAuditRow(auditlog.ActionSetupCompleted)
	if setup.Actor != "admin" || setup.ActorID == nil || setup.Details["username"] != "admin" {
		t.Errorf("SETUP_COMPLETED = %+v", setup)
	}

	// Failed logins: wrong password, and an unknown user.
	anon.expect(anon.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "admin", "password": wrongPw,
	}), http.StatusUnauthorized)
	anon.expect(anon.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "ghost", "password": wrongPw,
	}), http.StatusUnauthorized)
	fails := s.auditRows(auditlog.ActionLoginFailure)
	if len(fails) != 2 {
		t.Fatalf("LOGIN_FAILURE rows = %d, want 2", len(fails))
	}
	for i, want := range []string{"admin", "ghost"} {
		f := fails[i]
		if f.Actor != "anonymous" || f.ActorID != nil || f.Details["username"] != want || len(f.Details) != 1 {
			t.Errorf("LOGIN_FAILURE[%d] = %+v", i, f)
		}
	}
	if n := len(s.auditRows(auditlog.ActionLoginSuccess)); n != 0 {
		t.Fatalf("LOGIN_SUCCESS rows after failures = %d, want 0", n)
	}

	// Successful login.
	rec := anon.expect(anon.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "admin", "password": pw,
	}), http.StatusOK)
	var tokens struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
	}
	anon.decode(rec, &tokens)
	ok := s.onlyAuditRow(auditlog.ActionLoginSuccess)
	if ok.Actor != "admin" || ok.ActorID == nil {
		t.Errorf("LOGIN_SUCCESS = %+v", ok)
	}
	s.token = tokens.AccessToken

	// Settings update names only the keys that changed.
	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"appName": "My Shelf", "defaultPageSize": 25,
	}), http.StatusOK)
	su := s.onlyAuditRow(auditlog.ActionSettingsUpdate)
	if su.Actor != "admin" || su.Details["changed"] != "appName,defaultPageSize" {
		t.Errorf("SETTINGS_UPDATE = %+v", su)
	}
	// An invalid update is not audited.
	s.expect(s.do(http.MethodPut, "/api/v1/settings", map[string]any{"defaultPageSize": 0}), http.StatusBadRequest)
	if n := len(s.auditRows(auditlog.ActionSettingsUpdate)); n != 1 {
		t.Errorf("SETTINGS_UPDATE rows after rejected update = %d, want 1", n)
	}

	// Logout.
	s.expect(s.do(http.MethodPost, "/api/v1/auth/logout", map[string]any{
		"refreshToken": tokens.RefreshToken,
	}), http.StatusNoContent)
	lo := s.onlyAuditRow(auditlog.ActionLogout)
	if lo.Actor != "admin" || lo.ActorID == nil {
		t.Errorf("LOGOUT = %+v", lo)
	}

	// Secrets: none of the passwords or tokens in any row or log line.
	all, _, err := s.audit.List(context.Background(), auditlog.Filter{}, auditlog.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(all)
	for _, secret := range []string{pw, wrongPw, tokens.AccessToken, tokens.RefreshToken} {
		if bytes.Contains(blob, []byte(secret)) {
			t.Errorf("audit rows contain a secret %q", secret[:4])
		}
		if strings.Contains(logs.String(), secret) {
			t.Errorf("log output contains a secret %q", secret[:4])
		}
	}
}
