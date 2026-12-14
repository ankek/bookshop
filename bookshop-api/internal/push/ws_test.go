package push_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/coder/websocket"

	"github.com/bookshop-app/bookshop/internal/push"
)

func originServer(t *testing.T, allowed []string) string {
	t.Helper()
	hub := push.NewHub(push.Options{Verifier: fakeVerifier{}, Users: newUsers(), AllowedOrigins: allowed})
	mux := http.NewServeMux()
	mux.Handle("/ws", hub.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
}

func dialOrigin(url, origin string) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	return websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: h})
}

func TestWSOriginPolicy(t *testing.T) {
	url := originServer(t, []string{"https://books.example.com"})
	host := strings.TrimPrefix(url, "ws://")
	host = host[:strings.Index(host, "/")]

	cases := []struct {
		name   string
		origin string
		ok     bool
	}{
		{"no origin header (non-browser)", "", true},
		{"same origin", "http://" + host, true},
		{"allowed origin", "https://books.example.com", true},
		{"allowed origin case-insensitive", "https://Books.Example.com", true},
		{"cross origin refused", "https://evil.example.org", false},
		{"allowed host wrong scheme refused", "http://books.example.com", false},
		{"garbage origin refused", "::not a url", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, resp, err := dialOrigin(url, tc.origin)
			if tc.ok {
				if err != nil {
					t.Fatalf("dial: %v", err)
				}
				_ = c.CloseNow()
				return
			}
			if err == nil {
				_ = c.CloseNow()
				t.Fatal("cross-origin upgrade accepted")
			}
			if resp == nil || resp.StatusCode != http.StatusForbidden {
				t.Fatalf("response = %v, want 403", resp)
			}
		})
	}
}

func TestWSOriginDefaultIsSameOriginOnly(t *testing.T) {
	url := originServer(t, nil)
	if c, _, err := dialOrigin(url, "https://books.example.com"); err == nil {
		_ = c.CloseNow()
		t.Fatal("foreign origin accepted with ALLOWED_ORIGINS unset")
	}
}

func TestWSReauthAsDifferentUserCloses4401(t *testing.T) {
	_, url := startHub(t, 0)
	c := connect(t, url, idAlice, time.Minute)
	sendJSON(t, c, map[string]string{"type": "auth", "token": tokenFor(idBob, time.Minute)})
	expectClose(t, c, push.CloseUnauthorized, 2*time.Second)
}

func TestWSMalformedFrameGetsControlError(t *testing.T) {
	_, url := startHub(t, 0)
	c := connect(t, url, idAlice, time.Minute)
	for _, frame := range []string{`not json`, `{"type":"bogus"}`, `{"type":"subscribe","topic":"/queue/nope"}`} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := c.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatal(err)
		}
		cancel()
		env, err := readEnvelope(c, 2*time.Second)
		if err != nil || env.Topic != push.TopicControlError {
			t.Fatalf("frame %q: got %+v err %v, want %s", frame, env, err, push.TopicControlError)
		}
	}
}

func TestWSFirstFrameMustBeAuth(t *testing.T) {
	_, url := startHub(t, 0)
	c := dial(t, url)
	sendJSON(t, c, map[string]string{"type": "subscribe", "topic": push.TopicLog})
	expectClose(t, c, push.CloseUnauthorized, 2*time.Second)
}

func TestWSUnsubscribeStopsLogDelivery(t *testing.T) {
	hub, url := startHub(t, 0)
	admin := connect(t, url, idAdmin, time.Minute)
	sendJSON(t, admin, map[string]string{"type": "subscribe", "topic": push.TopicLog})
	time.Sleep(100 * time.Millisecond)
	emit := func() {
		_ = hub.Emit(push.TopicLog, func(*domain.User) (any, bool) { return push.LogPayload{}, true })
	}
	emit()
	if env, err := readEnvelope(admin, 2*time.Second); err != nil || env.Topic != push.TopicLog {
		t.Fatalf("subscribed admin: %+v %v", env, err)
	}
	sendJSON(t, admin, map[string]string{"type": "unsubscribe", "topic": push.TopicLog})
	time.Sleep(100 * time.Millisecond)
	emit()
	if env, err := readEnvelope(admin, 500*time.Millisecond); err == nil {
		t.Fatalf("frame after unsubscribe: %+v", env)
	}
}
