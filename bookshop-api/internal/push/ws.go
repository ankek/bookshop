package push

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/bookshop-app/bookshop/internal/auth"
)

// maxClientFrame bounds an inbound frame; client frames are tiny (auth token,
// subscribe), so anything larger is a protocol violation (closes with 1009).
const maxClientFrame = 16 << 10

// wsSocket adapts *websocket.Conn to Socket.
type wsSocket struct{ c *websocket.Conn }

func (s wsSocket) WriteText(ctx context.Context, data []byte) error {
	return s.c.Write(ctx, websocket.MessageText, data)
}

func (s wsSocket) Ping(ctx context.Context) error { return s.c.Ping(ctx) }

func (s wsSocket) Close(code int, reason string) error {
	if len(reason) > 120 {
		reason = reason[:120]
	}
	return s.c.Close(websocket.StatusCode(code), reason)
}

// originAllowed implements the upgrade origin policy: a request without an
// Origin header (non-browser client) is allowed, an Origin whose host equals
// the request Host is same-origin, anything else must match an entry of
// allowed exactly (scheme://host[:port], case-insensitive).
func originAllowed(r *http.Request, allowed []string) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimRight(a, "/"), origin) {
			return true
		}
	}
	return false
}

// Handler serves `GET /ws` (contracts/ws-push.md). It is mounted outside the
// bearer-auth chain: authentication is the first frame, not a header.
func (h *Hub) Handler() http.Handler {
	return http.HandlerFunc(h.serveWS)
}

func (h *Hub) serveWS(w http.ResponseWriter, r *http.Request) {
	if !originAllowed(r, h.opts.AllowedOrigins) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	// Origin was verified above with the stricter scheme-aware policy.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return // Accept already wrote the HTTP error
	}
	ws.SetReadLimit(maxClientFrame)
	h.session(r.Context(), ws)
}

func (h *Hub) authTimeout() time.Duration {
	if h.opts.AuthTimeout > 0 {
		return h.opts.AuthTimeout
	}
	return DefaultAuthTimeout
}

// verify checks an auth frame and returns the claims, or false when the
// socket must be closed with 4401.
func (h *Hub) verify(ctx context.Context, token string) (*auth.Claims, bool) {
	if h.opts.Verifier == nil || token == "" {
		return nil, false
	}
	claims, err := h.opts.Verifier.Verify(token, auth.AudienceAccess)
	if err != nil || claims == nil {
		return nil, false
	}
	if _, err := h.User(ctx, claims.UserID); err != nil {
		return nil, false // deleted user
	}
	return claims, true
}

func readFrame(ctx context.Context, ws *websocket.Conn) (ClientFrame, error) {
	typ, data, err := ws.Read(ctx)
	if err != nil {
		return ClientFrame{}, err
	}
	var f ClientFrame
	if typ != websocket.MessageText || json.Unmarshal(data, &f) != nil {
		return ClientFrame{}, errBadFrame
	}
	return f, nil
}

var errBadFrame = errors.New("push: bad frame")

// session runs the whole life of one upgraded socket.
func (h *Hub) session(ctx context.Context, ws *websocket.Conn) {
	// Phase 1: first frame must be a valid auth frame within the deadline.
	// A context deadline would make the library drop the TCP connection
	// without a close frame, so the deadline is a timer that performs the
	// 4401 close handshake while the read is still pending.
	late := time.AfterFunc(h.authTimeout(), func() {
		_ = ws.Close(websocket.StatusCode(CloseUnauthorized), "auth timeout")
	})
	f, err := readFrame(ctx, ws)
	if !late.Stop() {
		return // the timer already closed the socket
	}
	if err != nil || f.Type != FrameAuth {
		_ = ws.Close(websocket.StatusCode(CloseUnauthorized), "auth required")
		return
	}
	claims, ok := h.verify(ctx, f.Token)
	if !ok {
		_ = ws.Close(websocket.StatusCode(CloseUnauthorized), "invalid token")
		return
	}

	rctx, rcancel := context.WithCancel(ctx)
	defer rcancel()
	conn, err := h.Attach(rctx, wsSocket{ws}, claims.UserID)
	if err != nil {
		_ = ws.Close(websocket.StatusGoingAway, "server shutdown")
		return
	}
	defer conn.Close(int(websocket.StatusNormalClosure), "bye")

	exp := newExpiry(conn)
	defer exp.stop()
	h.acknowledge(conn, exp, claims)

	// The connection may end for reasons other than a read error (queue
	// overflow, revoke, shutdown); unblock the read loop when it does.
	go func() {
		select {
		case <-conn.Done():
			rcancel()
		case <-rctx.Done():
		}
	}()

	for {
		f, err := readFrame(rctx, ws)
		if errors.Is(err, errBadFrame) {
			h.sendError(conn, ErrCodeBadFrame)
			continue
		}
		if err != nil {
			return
		}
		switch f.Type {
		case FrameAuth:
			c2, ok := h.verify(rctx, f.Token)
			if !ok || c2.UserID != conn.UserID() {
				conn.Close(CloseUnauthorized, "re-auth rejected")
				return
			}
			h.acknowledge(conn, exp, c2)
		case FrameSubscribe:
			if !h.subscribe(rctx, conn, f.Topic) {
				return
			}
		case FrameUnsubscribe:
			if e, ok := DefaultRegistry.Lookup(f.Topic); ok && e.Subscribable {
				conn.Unsubscribe(f.Topic)
			} else {
				h.sendError(conn, ErrCodeBadFrame)
			}
		default:
			h.sendError(conn, ErrCodeBadFrame)
		}
	}
}

// acknowledge (re)arms the expiry close and confirms the authentication.
func (h *Hub) acknowledge(conn *Conn, exp *expiry, claims *auth.Claims) {
	var left time.Duration
	if claims.ExpiresAt != nil {
		left = time.Until(claims.ExpiresAt.Time)
	}
	if left < 0 {
		left = 0
	}
	exp.arm(left + expiryGrace)
	if env, err := NewEnvelope(TopicControlAuthed, AuthenticatedPayload{ExpiresIn: int64(math.Ceil(left.Seconds()))}); err == nil {
		conn.SendEnvelope(env)
	}
}

// subscribe handles a subscribe frame; it reports false when the socket was
// closed as a result.
func (h *Hub) subscribe(ctx context.Context, conn *Conn, topic string) bool {
	e, known := DefaultRegistry.Lookup(topic)
	if !known {
		h.sendError(conn, ErrCodeBadFrame)
		return true
	}
	if !e.Subscribable {
		conn.Close(CloseForbidden, "not subscribable")
		return false
	}
	u, err := h.User(ctx, conn.UserID())
	if err != nil {
		conn.Close(CloseUnauthorized, "user gone")
		return false
	}
	if e.Scope == ScopeSubscribedAdmin && !u.Admin {
		conn.Close(CloseForbidden, "forbidden")
		return false
	}
	conn.Subscribe(topic)
	if h.opts.OnSubscribe != nil {
		h.opts.OnSubscribe(conn, topic)
	}
	return true
}

func (h *Hub) sendError(conn *Conn, code string) {
	if env, err := NewEnvelope(TopicControlError, ControlErrorPayload{Code: code}); err == nil {
		if !conn.SendEnvelope(env) {
			slog.Debug("push: control error dropped", "code", code)
		}
	}
}

// expiryGrace absorbs the one-second precision of JWT NumericDate and clock
// jitter so a client that re-auths right at expiry is not cut off.
const expiryGrace = time.Second

// expiry closes a connection with 4401 when its access token lapses without
// a re-auth frame.
type expiry struct {
	mu   sync.Mutex
	conn *Conn
	t    *time.Timer
}

func newExpiry(c *Conn) *expiry { return &expiry{conn: c} }

func (e *expiry) arm(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.t != nil {
		e.t.Stop()
	}
	e.t = time.AfterFunc(d, func() { e.conn.Close(CloseUnauthorized, "token expired") })
}

func (e *expiry) stop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.t != nil {
		e.t.Stop()
	}
}
