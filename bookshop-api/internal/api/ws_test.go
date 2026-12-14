package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/bookshop-app/bookshop/internal/api"
	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/settings"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestWebSocketThroughTheFullRouter is the regression guard for /ws behind the
// real middleware stack: a response-writer wrapper that hides http.Hijacker
// makes every upgrade fail with 501, which the push package's own tests (they
// serve the handler directly) cannot see.
func TestWebSocketThroughTheFullRouter(t *testing.T) {
	pool := postgres.TestPool(t)
	signer, err := auth.LoadSigner(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	users := postgres.NewUserStore(pool)
	appSettings := settings.New(postgres.NewSettingStore(pool))

	hub := push.NewHub(push.Options{Verifier: signer, Users: users})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hub.Shutdown(ctx)
	})

	h := api.New(api.Deps{
		Auth: &handler.Auth{
			Users: users, Refresh: postgres.NewRefreshStore(pool), Signer: signer,
			AccessTTL: 15 * time.Minute, RefreshTTL: time.Hour, BcryptCost: bcryptTestCost,
		},
		System:     &handler.System{Users: users, Settings: appSettings},
		Push:       hub.Handler(),
		Signer:     signer,
		UserLoader: users,
		Settings:   appSettings,
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	// Capture the request log for assertion (d).
	logs := &lockedBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	// First-run setup through the real router, then a token for the admin.
	post := func(path, body string) *http.Response {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := post("/api/v1/setup", `{"username":"admin","password":"adminpassword","email":null}`); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("setup = %d", resp.StatusCode)
	}
	resp := post("/api/v1/auth/login", `{"username":"admin","password":"adminpassword"}`)
	var tokens struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokens); err != nil || tokens.AccessToken == "" {
		t.Fatalf("login: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	// (a) same-origin upgrade succeeds with 101. coder/websocket treats an
	// absent Origin header as same-origin.
	c, httpResp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial /ws: %v", err)
	}
	if httpResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade status = %d, want 101", httpResp.StatusCode)
	}

	// (b) a valid auth frame is acknowledged.
	if err := wsjson.Write(ctx, c, push.ClientFrame{Type: push.FrameAuth, Token: tokens.AccessToken}); err != nil {
		t.Fatal(err)
	}
	var env push.Envelope
	if err := wsjson.Read(ctx, c, &env); err != nil {
		t.Fatal(err)
	}
	if env.Topic != push.TopicControlAuthed {
		t.Fatalf("first frame topic = %q, want %q", env.Topic, push.TopicControlAuthed)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")

	// (c) a foreign Origin is refused with 403.
	_, badResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example"}},
	})
	if err == nil {
		t.Fatal("cross-origin upgrade succeeded")
	}
	if badResp == nil || badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status = %v, want 403", badResp)
	}

	// (d) the request log still recorded the upgraded request, as 101. The
	// line is written when the handler returns, after the socket closes.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if out := logs.String(); strings.Contains(out, `"path":"/ws"`) && strings.Contains(out, `"status":101`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no request log line for the upgraded /ws request:\n%s", logs.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
}
