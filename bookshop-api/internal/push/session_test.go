package push_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// AC-W2-9: deleting a user or an administrator resetting their password
// emits `/queue/session-revoked` and closes the user's sockets; a permission
// change drops the cached authorization (A3).

type revokeCall struct {
	userID int64
	reason string
}

type fakeNotifier struct {
	mu          sync.Mutex
	revokes     []revokeCall
	invalidated []int64
}

func (f *fakeNotifier) Revoke(userID int64, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokes = append(f.revokes, revokeCall{userID, reason})
	return nil
}

func (f *fakeNotifier) Invalidate(userID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidated = append(f.invalidated, userID)
}

type sessionEnv struct {
	t      *testing.T
	users  *postgres.UserStore
	router http.Handler
	admin  int64
	token  string
}

func newSessionEnv(t *testing.T, sessions push.SessionNotifier) *sessionEnv {
	t.Helper()
	pool := postgres.TestPool(t)
	signer, err := auth.LoadSigner(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	users := postgres.NewUserStore(pool)
	e := &sessionEnv{t: t, users: users}
	e.admin = e.create("adm", true)
	e.token, err = signer.Issue(e.admin, auth.AudienceAccess, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	h := &handler.User{Users: users, BcryptCost: 4, Sessions: sessions}
	r := chi.NewRouter()
	r.Use(middleware.RequireAuth(signer, users))
	r.Put("/users/{id}", h.Update)
	r.Delete("/users/{id}", h.Delete)
	r.Put("/users/{id}/password", h.ChangePassword)
	e.router = r
	t.Cleanup(func() {
		_ = users.Delete(context.Background(), e.admin)
	})
	return e
}

func (e *sessionEnv) create(prefix string, admin bool) int64 {
	e.t.Helper()
	id, err := e.users.Create(context.Background(), postgres.CreateParams{
		Username:     fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()),
		PasswordHash: "x",
		Admin:        admin,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *sessionEnv) do(method, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestSessionNotifier_DeleteRevokes(t *testing.T) {
	n := &fakeNotifier{}
	e := newSessionEnv(t, n)
	victim := e.create("victim", false)

	if rec := e.do(http.MethodDelete, fmt.Sprintf("/users/%d", victim), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d: %s", rec.Code, rec.Body)
	}
	if len(n.revokes) != 1 || n.revokes[0] != (revokeCall{victim, "USER_DELETED"}) {
		t.Fatalf("revokes = %+v, want one USER_DELETED for %d", n.revokes, victim)
	}
}

func TestSessionNotifier_FailedDeleteDoesNotRevoke(t *testing.T) {
	n := &fakeNotifier{}
	e := newSessionEnv(t, n)

	// Deleting your own account is refused; nothing committed, nothing pushed.
	if rec := e.do(http.MethodDelete, fmt.Sprintf("/users/%d", e.admin), nil); rec.Code == http.StatusNoContent {
		t.Fatalf("self delete unexpectedly succeeded")
	}
	if len(n.revokes) != 0 {
		t.Fatalf("revokes = %+v, want none", n.revokes)
	}
}

func TestSessionNotifier_AdminPasswordResetRevokes(t *testing.T) {
	n := &fakeNotifier{}
	e := newSessionEnv(t, n)
	target := e.create("target", false)
	defer func() { _ = e.users.Delete(context.Background(), target) }()

	rec := e.do(http.MethodPut, fmt.Sprintf("/users/%d/password", target), map[string]any{"newPassword": "a-long-enough-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("reset status = %d: %s", rec.Code, rec.Body)
	}
	if len(n.revokes) != 1 || n.revokes[0] != (revokeCall{target, "PASSWORD_RESET"}) {
		t.Fatalf("revokes = %+v, want one PASSWORD_RESET for %d", n.revokes, target)
	}
}

func TestSessionNotifier_SelfPasswordChangeKeepsSockets(t *testing.T) {
	n := &fakeNotifier{}
	e := newSessionEnv(t, n)
	hash, err := auth.HashPassword("current-password-123", 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.users.SetPassword(context.Background(), e.admin, hash); err != nil {
		t.Fatal(err)
	}

	rec := e.do(http.MethodPut, fmt.Sprintf("/users/%d/password", e.admin),
		map[string]any{"currentPassword": "current-password-123", "newPassword": "another-long-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("change status = %d: %s", rec.Code, rec.Body)
	}
	if len(n.revokes) != 0 {
		t.Fatalf("revokes = %+v, want none for a self-service change", n.revokes)
	}
}

func TestSessionNotifier_PermissionChangeInvalidates(t *testing.T) {
	n := &fakeNotifier{}
	e := newSessionEnv(t, n)
	target := e.create("target", false)
	defer func() { _ = e.users.Delete(context.Background(), target) }()

	rec := e.do(http.MethodPut, fmt.Sprintf("/users/%d", target), map[string]any{"libraryIds": []int64{}})
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", rec.Code, rec.Body)
	}
	if len(n.invalidated) != 1 || n.invalidated[0] != target {
		t.Fatalf("invalidated = %v, want [%d]", n.invalidated, target)
	}
	if len(n.revokes) != 0 {
		t.Fatalf("revokes = %+v, want none on a permission change", n.revokes)
	}

	// An email-only edit changes nothing the authorization cache holds.
	n.invalidated = nil
	if rec := e.do(http.MethodPut, fmt.Sprintf("/users/%d", target), map[string]any{"email": "t@example.com"}); rec.Code != http.StatusOK {
		t.Fatalf("email update status = %d: %s", rec.Code, rec.Body)
	}
	if len(n.invalidated) != 0 {
		t.Fatalf("invalidated = %v, want none for email-only edit", n.invalidated)
	}
}

func TestSessionNotifier_NilNotifier(t *testing.T) {
	e := newSessionEnv(t, nil)
	victim := e.create("victim", false)
	if rec := e.do(http.MethodDelete, fmt.Sprintf("/users/%d", victim), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete without a notifier = %d: %s", rec.Code, rec.Body)
	}
}

// With a real hub, the deleted user's socket receives session-revoked with the
// reason and is closed with 4401.
func TestSessionNotifier_HubClosesSockets(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		act          func(e *sessionEnv, id int64) *httptest.ResponseRecorder
	}{
		{"delete", "USER_DELETED", func(e *sessionEnv, id int64) *httptest.ResponseRecorder {
			return e.do(http.MethodDelete, fmt.Sprintf("/users/%d", id), nil)
		}},
		{"reset", "PASSWORD_RESET", func(e *sessionEnv, id int64) *httptest.ResponseRecorder {
			return e.do(http.MethodPut, fmt.Sprintf("/users/%d/password", id), map[string]any{"newPassword": "a-long-enough-password"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := postgres.TestPool(t)
			hub := push.NewHub(push.Options{Users: postgres.NewUserStore(pool)})
			e := newSessionEnv(t, hub)
			target := e.create("target", false)
			defer func() { _ = e.users.Delete(context.Background(), target) }()

			sock := newFakeSock()
			conn, err := hub.Attach(context.Background(), sock, target)
			if err != nil {
				t.Fatal(err)
			}
			other := newFakeSock()
			otherID := e.create("other", false)
			defer func() { _ = e.users.Delete(context.Background(), otherID) }()
			otherConn, err := hub.Attach(context.Background(), other, otherID)
			if err != nil {
				t.Fatal(err)
			}

			if rec := tc.act(e, target); rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			select {
			case <-conn.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("socket not closed")
			}
			if got := conn.CloseCode(); got != push.CloseUnauthorized {
				t.Fatalf("close code = %d, want %d", got, push.CloseUnauthorized)
			}
			sock.mu.Lock()
			defer sock.mu.Unlock()
			if len(sock.frames) != 1 || sock.frames[0].Topic != "/queue/session-revoked" {
				t.Fatalf("frames = %+v, want one session-revoked", sock.frames)
			}
			var p struct {
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(sock.frames[0].Payload, &p); err != nil || p.Reason != tc.reason {
				t.Fatalf("payload = %s (err %v), want reason %s", sock.frames[0].Payload, err, tc.reason)
			}
			select {
			case <-otherConn.Done():
				t.Fatal("another user's socket was closed")
			default:
			}
			otherConn.Close(push.CloseUnauthorized, "test cleanup")
		})
	}
}
