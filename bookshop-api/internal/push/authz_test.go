package push_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/golang-jwt/jwt/v5"
)

// Shared test harness for the push package (authz, after-commit, reserved).

const (
	idAlice = 1 // reader assigned library 1
	idBob   = 2 // reader assigned library 2
	idAdmin = 3 // administrator
)

// fakeVerifier accepts tokens of the form "uid=<id>;ttl=<duration>" and
// reports expiry the way auth.Signer does.
type fakeVerifier struct{}

func (fakeVerifier) Verify(token string, want auth.Audience) (*auth.Claims, error) {
	if want != auth.AudienceAccess {
		return nil, fmt.Errorf("%w: wrong audience", auth.ErrTokenInvalid)
	}
	var uid int64
	var ttl time.Duration
	parts := strings.Split(token, ";")
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "uid=") || !strings.HasPrefix(parts[1], "ttl=") {
		return nil, auth.ErrTokenInvalid
	}
	uid, err := strconv.ParseInt(strings.TrimPrefix(parts[0], "uid="), 10, 64)
	if err != nil {
		return nil, auth.ErrTokenInvalid
	}
	ttl, err = time.ParseDuration(strings.TrimPrefix(parts[1], "ttl="))
	if err != nil {
		return nil, auth.ErrTokenInvalid
	}
	if ttl <= 0 {
		return nil, auth.ErrTokenExpired
	}
	return &auth.Claims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl))},
		UserID:           uid,
		Aud:              auth.AudienceAccess,
	}, nil
}

func tokenFor(uid int64, ttl time.Duration) string {
	return fmt.Sprintf("uid=%d;ttl=%s", uid, ttl)
}

// fakeUsers is an in-memory directory; a deleted user is simply absent.
type fakeUsers struct{ users map[int64]*domain.User }

func newUsers() *fakeUsers {
	return &fakeUsers{users: map[int64]*domain.User{
		idAlice: {ID: idAlice, Username: "alice", LibraryIDs: []int64{1}},
		idBob:   {ID: idBob, Username: "bob", LibraryIDs: []int64{2}},
		idAdmin: {ID: idAdmin, Username: "root", Admin: true},
	}}
}

func (f *fakeUsers) ByID(_ context.Context, id int64) (*domain.User, error) {
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return nil, errors.New("user not found")
}

// startHub serves the hub's /ws handler on an httptest server.
func startHub(t *testing.T, authTimeout time.Duration) (*push.Hub, string) {
	t.Helper()
	hub := push.NewHub(push.Options{
		Verifier:    fakeVerifier{},
		Users:       newUsers(),
		AuthTimeout: authTimeout,
	})
	mux := http.NewServeMux()
	mux.Handle("/ws", hub.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return hub, "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
}

// dial opens a socket without authenticating.
func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		body := ""
		if resp != nil {
			b, _ := io.ReadAll(resp.Body)
			body = fmt.Sprintf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
		}
		t.Fatalf("dial /ws: %v (%s)", err, body)
	}
	c.SetReadLimit(1 << 20)
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func sendJSON(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

// readEnvelope reads the next frame within d.
func readEnvelope(c *websocket.Conn, d time.Duration) (push.Envelope, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, data, err := c.Read(ctx)
	if err != nil {
		return push.Envelope{}, err
	}
	var env push.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return push.Envelope{}, fmt.Errorf("decode %q: %w", data, err)
	}
	return env, nil
}

// connect dials, authenticates and waits for /control/authenticated.
func connect(t *testing.T, url string, uid int64, ttl time.Duration) *websocket.Conn {
	t.Helper()
	c := dial(t, url)
	sendJSON(t, c, map[string]string{"type": "auth", "token": tokenFor(uid, ttl)})
	env, err := readEnvelope(c, 2*time.Second)
	if err != nil {
		t.Fatalf("user %d: waiting for %s: %v", uid, push.TopicControlAuthed, err)
	}
	if env.Topic != push.TopicControlAuthed {
		t.Fatalf("user %d: first frame topic = %q, want %q", uid, env.Topic, push.TopicControlAuthed)
	}
	return c
}

// libraryOf extracts payload.libraryId from a frame.
func libraryOf(t *testing.T, env push.Envelope) int64 {
	t.Helper()
	var p struct {
		LibraryID int64 `json:"libraryId"`
	}
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatalf("decode payload %s: %v", env.Payload, err)
	}
	return p.LibraryID
}

// expectClose asserts the next read ends with the given close code.
func expectClose(t *testing.T, c *websocket.Conn, want websocket.StatusCode, within time.Duration) {
	t.Helper()
	env, err := readEnvelope(c, within)
	if err == nil {
		t.Fatalf("got frame %s %s, want close %d", env.Topic, env.Payload, want)
	}
	if got := websocket.CloseStatus(err); got != want {
		t.Fatalf("close status = %d (err %v), want %d", got, err, want)
	}
}

func TestAuthzDefaultAuthTimeoutIsTenSeconds(t *testing.T) {
	if push.DefaultAuthTimeout != 10*time.Second {
		t.Fatalf("DefaultAuthTimeout = %v, want 10s (FR-P-02)", push.DefaultAuthTimeout)
	}
}

// A user not assigned library L gets no book-add/update/remove/cover/health
// for L, while an assigned user and an admin do.
func TestAuthzLibraryScopedTopics(t *testing.T) {
	topics := []string{
		push.TopicBookAdd, push.TopicBookUpdate, push.TopicBooksRemove,
		push.TopicBookCoverUpdate, push.TopicLibraryHealth,
	}
	for _, topic := range topics {
		t.Run(topic, func(t *testing.T) {
			hub, url := startHub(t, 0)
			alice := connect(t, url, idAlice, time.Minute)
			bob := connect(t, url, idBob, time.Minute)
			admin := connect(t, url, idAdmin, time.Minute)

			// Library 1 first, then library 2 as a sentinel: bob's very
			// next frame must be the library 2 one, proving library 1 was
			// never queued for him.
			if err := hub.EmitLibrary(topic, 1, map[string]any{"libraryId": 1}); err != nil {
				t.Fatalf("EmitLibrary(%s, 1): %v", topic, err)
			}
			if err := hub.EmitLibrary(topic, 2, map[string]any{"libraryId": 2}); err != nil {
				t.Fatalf("EmitLibrary(%s, 2): %v", topic, err)
			}

			env, err := readEnvelope(alice, 2*time.Second)
			if err != nil || env.Topic != topic || libraryOf(t, env) != 1 {
				t.Fatalf("alice (assigned lib 1): got %+v err %v, want %s for lib 1", env, err, topic)
			}
			env, err = readEnvelope(bob, 2*time.Second)
			if err != nil || libraryOf(t, env) != 2 {
				t.Fatalf("bob (not assigned lib 1): first frame %+v err %v, want only the lib 2 event", env, err)
			}
			env, err = readEnvelope(admin, 2*time.Second)
			if err != nil || libraryOf(t, env) != 1 {
				t.Fatalf("admin: got %+v err %v, want lib 1 event", env, err)
			}
		})
	}
}

// Non-admin `subscribe /queue/log` closes with 4403; an admin stays open.
func TestAuthzLogSubscribeRequiresAdmin(t *testing.T) {
	_, url := startHub(t, 0)

	reader := connect(t, url, idAlice, time.Minute)
	sendJSON(t, reader, map[string]string{"type": "subscribe", "topic": push.TopicLog})
	expectClose(t, reader, push.CloseForbidden, 2*time.Second)

	admin := connect(t, url, idAdmin, time.Minute)
	sendJSON(t, admin, map[string]string{"type": "subscribe", "topic": push.TopicLog})
	if _, err := readEnvelope(admin, 500*time.Millisecond); websocket.CloseStatus(err) != -1 {
		t.Fatalf("admin subscribe closed the socket: %v", err)
	}
}

// No auth frame within the deadline closes with 4401.
func TestAuthzNoAuthFrameClosesWith4401(t *testing.T) {
	_, url := startHub(t, 200*time.Millisecond)
	c := dial(t, url)
	expectClose(t, c, push.CloseUnauthorized, 3*time.Second)
}

func TestAuthzInvalidTokenClosesWith4401(t *testing.T) {
	_, url := startHub(t, 0)
	for name, tok := range map[string]string{
		"garbage": "not-a-token",
		"expired": tokenFor(idAlice, -time.Second),
		"empty":   "",
	} {
		t.Run(name, func(t *testing.T) {
			c := dial(t, url)
			sendJSON(t, c, map[string]string{"type": "auth", "token": tok})
			expectClose(t, c, push.CloseUnauthorized, 2*time.Second)
		})
	}
}

// A token that expires on an open socket without re-auth closes with 4401;
// re-authenticating before expiry keeps the socket open.
func TestAuthzExpiryWithoutReauthClosesWith4401(t *testing.T) {
	_, url := startHub(t, 0)

	lapsed := connect(t, url, idAlice, 300*time.Millisecond)
	expectClose(t, lapsed, push.CloseUnauthorized, 3*time.Second)

	renewed := connect(t, url, idAlice, 300*time.Millisecond)
	sendJSON(t, renewed, map[string]string{"type": "auth", "token": tokenFor(idAlice, time.Minute)})
	env, err := readEnvelope(renewed, 2*time.Second)
	if err != nil || env.Topic != push.TopicControlAuthed {
		t.Fatalf("re-auth: got %+v err %v, want %s", env, err, push.TopicControlAuthed)
	}
	if _, err := readEnvelope(renewed, 700*time.Millisecond); websocket.CloseStatus(err) != -1 {
		t.Fatalf("socket closed after re-auth despite fresh token: %v", err)
	}
}

// A deleted user receives session-revoked and then the socket closes; other
// users are unaffected.
func TestAuthzDeletedUserReceivesSessionRevokedThenClose(t *testing.T) {
	hub, url := startHub(t, 0)
	alice := connect(t, url, idAlice, time.Minute)
	bob := connect(t, url, idBob, time.Minute)

	if err := hub.Revoke(idAlice, "USER_DELETED"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	env, err := readEnvelope(alice, 2*time.Second)
	if err != nil || env.Topic != push.TopicSessionRevoked {
		t.Fatalf("alice: got %+v err %v, want %s", env, err, push.TopicSessionRevoked)
	}
	var p struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(env.Payload, &p); err != nil || p.Reason != "USER_DELETED" {
		t.Fatalf("session-revoked payload = %s (err %v), want reason USER_DELETED", env.Payload, err)
	}
	if _, err := readEnvelope(alice, 2*time.Second); websocket.CloseStatus(err) == -1 {
		t.Fatalf("alice socket not closed after session-revoked: %v", err)
	}

	if _, err := readEnvelope(bob, 300*time.Millisecond); websocket.CloseStatus(err) != -1 {
		t.Fatalf("bob was closed by alice's revocation: %v", err)
	}
}
