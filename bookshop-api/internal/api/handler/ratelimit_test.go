package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// Tests for FR-E-07 (architecture §9.4). They pin this API for T109:
//
//	NewRateLimits(RateLimitConfig{...}) *RateLimits
//	(*RateLimits).LoginMiddleware()   func(http.Handler) http.Handler
//	(*RateLimits).RefreshMiddleware() func(http.Handler) http.Handler
//	ParseTrustedProxies(string) ([]netip.Prefix, error)
//
// The middleware writes the 429 and the audit row itself; the downstream
// handler is never called on refusal.

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

type rlHarness struct {
	clock *fakeClock
	store *fakeAuditStore
	login http.Handler
	refr  http.Handler
	// downstream records what the wrapped handler saw.
	seenUsernames []string
}

func newRLHarness(t *testing.T, trusted ...string) *rlHarness {
	t.Helper()
	var prefixes []netip.Prefix
	for _, c := range trusted {
		prefixes = append(prefixes, netip.MustParsePrefix(c))
	}
	h := &rlHarness{
		clock: &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)},
		store: &fakeAuditStore{},
	}
	rl := NewRateLimits(RateLimitConfig{
		LoginPerMinute: 10, LoginBurst: 10,
		RefreshPerMinute: 10, RefreshBurst: 10,
		TrustedProxies: prefixes,
		Now:            h.clock.now,
	})
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Username string `json:"username"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		h.seenUsernames = append(h.seenUsernames, body.Username)
		w.WriteHeader(http.StatusNoContent)
	})
	h.login = WithAuditStore(h.store)(rl.LoginMiddleware()(ok))
	h.refr = WithAuditStore(h.store)(rl.RefreshMiddleware()(ok))
	return h
}

func (h *rlHarness) do(handler http.Handler, path, remote, xff, username string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"username":%q,"password":"pw","refreshToken":"tok"}`, username)
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.RemoteAddr = remote
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, r)
	return rec
}

func (h *rlHarness) doLogin(remote, xff, username string) *httptest.ResponseRecorder {
	return h.do(h.login, "/api/v1/auth/login", remote, xff, username)
}

func (h *rlHarness) doRefresh(remote, xff string) *httptest.ResponseRecorder {
	return h.do(h.refr, "/api/v1/auth/refresh", remote, xff, "")
}

func wantStatus(t *testing.T, label string, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("%s: status = %d, want %d (body %s)", label, rec.Code, want, rec.Body)
	}
}

func (h *rlHarness) actions() []string {
	var out []string
	for _, e := range h.store.entries {
		out = append(out, e.Action)
	}
	return out
}

func TestRateLimitLoginSameUsernameRotatingIPs(t *testing.T) {
	h := newRLHarness(t)
	for i := 1; i <= 10; i++ {
		// Case differs per attempt: the key is lower(username).
		name := "Alice"
		if i%2 == 0 {
			name = "alice"
		}
		wantStatus(t, fmt.Sprintf("attempt %d", i),
			h.doLogin(fmt.Sprintf("10.0.0.%d:5000", i), "", name), http.StatusNoContent)
	}
	wantStatus(t, "11th from a fresh IP", h.doLogin("10.0.0.11:5000", "", "ALICE"), http.StatusTooManyRequests)
	// A different username from the same fresh IP is unaffected.
	wantStatus(t, "other user, fresh IP", h.doLogin("10.0.0.11:5000", "", "bob"), http.StatusNoContent)
}

func TestRateLimitLoginSameIPAcrossUsernames(t *testing.T) {
	h := newRLHarness(t)
	for i := 1; i <= 10; i++ {
		wantStatus(t, fmt.Sprintf("attempt %d", i),
			h.doLogin("192.0.2.50:4000", "", fmt.Sprintf("user%d", i)), http.StatusNoContent)
	}
	wantStatus(t, "11th, new username", h.doLogin("192.0.2.50:4001", "", "user11"), http.StatusTooManyRequests)
	// Another IP is unaffected.
	wantStatus(t, "other IP", h.doLogin("192.0.2.51:4000", "", "user11"), http.StatusNoContent)
}

func TestRateLimitLoginRefusalAuditsEachTime(t *testing.T) {
	h := newRLHarness(t)
	for i := range 10 {
		h.doLogin("192.0.2.60:1", "", fmt.Sprintf("u%d", i))
	}
	if n := len(h.store.entries); n != 0 {
		t.Fatalf("audit rows before any refusal = %d, want 0 (%v)", n, h.actions())
	}
	for i := range 3 {
		wantStatus(t, "refusal", h.doLogin("192.0.2.60:1", "", fmt.Sprintf("x%d", i)), http.StatusTooManyRequests)
	}
	want := []string{auditlog.ActionLoginRateLimited, auditlog.ActionLoginRateLimited, auditlog.ActionLoginRateLimited}
	if got := h.actions(); !reflect.DeepEqual(got, want) {
		t.Fatalf("audit actions = %v, want %v", got, want)
	}
	if h.store.entries[0].RemoteAddr == "" {
		t.Errorf("audit row has no remote address: %+v", h.store.entries[0])
	}
	// The refused request must not reach the wrapped handler.
	if got := len(h.seenUsernames); got != 10 {
		t.Errorf("downstream saw %d requests, want 10", got)
	}
}

func TestRateLimitRefreshPerIPBucketAudits(t *testing.T) {
	h := newRLHarness(t)
	for i := 1; i <= 10; i++ {
		wantStatus(t, fmt.Sprintf("refresh %d", i), h.doRefresh("198.51.100.7:9000", ""), http.StatusNoContent)
	}
	rec := h.doRefresh("198.51.100.7:9001", "")
	wantStatus(t, "11th refresh", rec, http.StatusTooManyRequests)
	if got, want := h.actions(), []string{auditlog.ActionRefreshRateLimited}; !reflect.DeepEqual(got, want) {
		t.Fatalf("audit actions = %v, want %v", got, want)
	}
	wantStatus(t, "refresh from another IP", h.doRefresh("198.51.100.8:9000", ""), http.StatusNoContent)
}

func TestRateLimitRefreshAndLoginBucketsAreIndependent(t *testing.T) {
	h := newRLHarness(t)
	for range 10 {
		h.doRefresh("203.0.113.5:1", "")
	}
	wantStatus(t, "refresh exhausted", h.doRefresh("203.0.113.5:1", ""), http.StatusTooManyRequests)
	wantStatus(t, "login from same IP still allowed", h.doLogin("203.0.113.5:1", "", "carol"), http.StatusNoContent)
}

func TestRateLimitIPv6RemoteAddrKeyedByAddress(t *testing.T) {
	h := newRLHarness(t)
	// Same address, varying source port: one key.
	for i := 1; i <= 10; i++ {
		wantStatus(t, fmt.Sprintf("attempt %d", i),
			h.doLogin(fmt.Sprintf("[2001:db8::1]:%d", 40000+i), "", fmt.Sprintf("v6user%d", i)), http.StatusNoContent)
	}
	wantStatus(t, "11th, same v6 address new port", h.doLogin("[2001:db8::1]:50000", "", "v6user11"), http.StatusTooManyRequests)
	// A different v6 address must not share the bucket (a first-colon split
	// would key every IPv6 client as "[2001").
	wantStatus(t, "different v6 address", h.doLogin("[2001:db8::2]:40001", "", "v6user12"), http.StatusNoContent)
}

func TestRateLimitXForwardedForIgnoredWithoutTrustedProxies(t *testing.T) {
	h := newRLHarness(t) // TRUSTED_PROXIES empty
	for i := 1; i <= 10; i++ {
		wantStatus(t, fmt.Sprintf("attempt %d", i),
			h.doLogin("192.0.2.70:1", fmt.Sprintf("198.51.100.%d", i), fmt.Sprintf("spoof%d", i)), http.StatusNoContent)
	}
	wantStatus(t, "11th with yet another spoofed XFF",
		h.doLogin("192.0.2.70:1", "198.51.100.200", "spoof11"), http.StatusTooManyRequests)
}

func TestRateLimitXForwardedForIgnoredFromUntrustedPeer(t *testing.T) {
	h := newRLHarness(t, "10.1.0.0/16") // trusted range does not contain the peer
	for i := 1; i <= 10; i++ {
		wantStatus(t, fmt.Sprintf("attempt %d", i),
			h.doLogin("192.0.2.71:1", fmt.Sprintf("198.51.100.%d", i), fmt.Sprintf("spoof%d", i)), http.StatusNoContent)
	}
	wantStatus(t, "11th", h.doLogin("192.0.2.71:1", "198.51.100.99", "spoof11"), http.StatusTooManyRequests)
}

func TestRateLimitXForwardedForHonouredFromTrustedProxy(t *testing.T) {
	h := newRLHarness(t, "192.0.2.0/24")
	const proxy = "192.0.2.10:3000"
	for i := 1; i <= 10; i++ {
		wantStatus(t, fmt.Sprintf("attempt %d", i),
			h.doLogin(proxy, "198.51.100.1", fmt.Sprintf("tp%d", i)), http.StatusNoContent)
	}
	wantStatus(t, "11th for the same forwarded client", h.doLogin(proxy, "198.51.100.1", "tp11"), http.StatusTooManyRequests)
	// A different forwarded client behind the same proxy has its own bucket.
	wantStatus(t, "other forwarded client", h.doLogin(proxy, "198.51.100.2", "tp12"), http.StatusNoContent)
	// A multi-hop chain ending in another trusted proxy resolves to the client.
	for i := 1; i <= 10; i++ {
		wantStatus(t, fmt.Sprintf("chain attempt %d", i),
			h.doLogin(proxy, "198.51.100.3, 192.0.2.11", fmt.Sprintf("ch%d", i)), http.StatusNoContent)
	}
	wantStatus(t, "chain 11th", h.doLogin(proxy, "198.51.100.3, 192.0.2.11", "ch11"), http.StatusTooManyRequests)
}

func TestRateLimitRefillsWithClock(t *testing.T) {
	h := newRLHarness(t)
	for range 10 {
		wantStatus(t, "burst", h.doLogin("192.0.2.80:1", "", "dave"), http.StatusNoContent)
	}
	wantStatus(t, "exhausted", h.doLogin("192.0.2.80:1", "", "dave"), http.StatusTooManyRequests)
	h.clock.advance(7 * time.Second) // 10/min refills one token per 6s
	wantStatus(t, "one token back", h.doLogin("192.0.2.80:1", "", "dave"), http.StatusNoContent)
	wantStatus(t, "and only one", h.doLogin("192.0.2.80:1", "", "dave"), http.StatusTooManyRequests)
	h.clock.advance(time.Minute)
	wantStatus(t, "full refill", h.doLogin("192.0.2.80:1", "", "dave"), http.StatusNoContent)
}

func TestRateLimitPassesBodyToNextHandler(t *testing.T) {
	h := newRLHarness(t)
	wantStatus(t, "login", h.doLogin("192.0.2.90:1", "", "erin"), http.StatusNoContent)
	if len(h.seenUsernames) != 1 || h.seenUsernames[0] != "erin" {
		t.Fatalf("downstream username = %v, want [erin]: the limiter must restore the request body", h.seenUsernames)
	}
}

func TestRateLimitMalformedLoginBodyStillIPLimited(t *testing.T) {
	h := newRLHarness(t)
	send := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("{not json"))
		r.RemoteAddr = "192.0.2.91:1"
		rec := httptest.NewRecorder()
		h.login.ServeHTTP(rec, r)
		return rec
	}
	for range 10 {
		wantStatus(t, "malformed", send(), http.StatusNoContent) // handler (not limiter) owns the 400
	}
	wantStatus(t, "11th malformed", send(), http.StatusTooManyRequests)
}

func TestRateLimitResponseIsFrozenRateLimitedEnvelope(t *testing.T) {
	h := newRLHarness(t)
	for i := range 10 {
		h.doLogin("192.0.2.95:1", "", fmt.Sprintf("g%d", i))
	}
	rec := h.doLogin("192.0.2.95:1", "", "g10")
	wantStatus(t, "refusal", rec, http.StatusTooManyRequests)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}

	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, rec.Body)
	}
	if _, ok := got["timestamp"].(string); !ok {
		t.Errorf("timestamp missing or not a string: %v", got["timestamp"])
	}
	got["timestamp"] = "<timestamp>" // same placeholder the api goldens use

	raw, err := os.ReadFile(filepath.Join("..", "testdata", "golden", "error-rate-limited.json"))
	if err != nil {
		t.Fatalf("reading golden: %v", err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("golden is not JSON: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("429 body drifted from golden error-rate-limited.json\n got: %v\nwant: %v", got, want)
	}
}

func TestRateLimitParseTrustedProxies(t *testing.T) {
	got, err := ParseTrustedProxies(" 10.0.0.0/8, 192.0.2.1 ,2001:db8::/32 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("192.0.2.1/32"),
		netip.MustParsePrefix("2001:db8::/32"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("prefixes = %v, want %v", got, want)
	}
	if got, err := ParseTrustedProxies(""); err != nil || len(got) != 0 {
		t.Errorf("empty = %v, %v; want none, nil", got, err)
	}
	if _, err := ParseTrustedProxies("not-a-cidr"); err == nil {
		t.Error("invalid entry must be an error")
	}
}

func newOPDSLimits(clock *fakeClock) *RateLimits {
	return NewRateLimits(RateLimitConfig{
		LoginPerMinute: 10, LoginBurst: 10,
		RefreshPerMinute: 10, RefreshBurst: 10,
		OPDSPerMinute: 10, OPDSBurst: 10,
		Now: clock.now,
	})
}

func TestKeyedLimiterPeekNeverConsumes(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	rl := newOPDSLimits(clock)

	for i := range 100 {
		if !rl.opdsIP.peek("ip:203.0.113.5") {
			t.Fatalf("peek %d refused on an untouched bucket", i)
		}
	}
	if got := rl.opdsIP.len(); got != 0 {
		t.Errorf("peek created %d buckets, want 0", got)
	}
	for i := range 10 {
		if !rl.opdsIP.allow("ip:203.0.113.5") {
			t.Fatalf("allow %d refused: peeks must not have consumed tokens", i)
		}
	}
	if rl.opdsIP.peek("ip:203.0.113.5") {
		t.Error("peek true on an exhausted bucket")
	}
	if rl.opdsIP.allow("ip:203.0.113.5") {
		t.Error("allow succeeded on an exhausted bucket")
	}
}

func TestKeyedLimiterPeekRecoversWithClock(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	rl := newOPDSLimits(clock)
	for range 10 {
		rl.opdsUser.allow("user:alice")
	}
	if rl.opdsUser.peek("user:alice") {
		t.Fatal("peek true on an exhausted bucket")
	}
	clock.advance(7 * time.Second)
	if !rl.opdsUser.peek("user:alice") {
		t.Error("peek still false after a token refilled")
	}
}

func TestOPDSLimiterOnlyFailuresConsume(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	rl := newOPDSLimits(clock)
	key := "user:alice"

	// Successful authentications only peek: any number of them leaves the
	// bucket untouched.
	for i := range 50 {
		if !rl.opdsUser.peek(key) {
			t.Fatalf("peek %d refused although no failure was recorded", i)
		}
	}
	// Failures consume, and after burst failures the key is blocked.
	for i := range 10 {
		if !rl.opdsUser.peek(key) {
			t.Fatalf("blocked after only %d failures", i)
		}
		rl.opdsUser.allow(key)
	}
	if rl.opdsUser.peek(key) {
		t.Error("key still allowed after burst failures")
	}
	if !rl.opdsUser.peek("user:bob") {
		t.Error("another user's bucket was affected")
	}
}

func TestOPDSAndLoginBucketsAreIndependent(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	rl := newOPDSLimits(clock)

	for range 10 {
		rl.opdsIP.allow("ip:203.0.113.5")
		rl.opdsUser.allow("user:alice")
	}
	if rl.opdsIP.peek("ip:203.0.113.5") || rl.opdsUser.peek("user:alice") {
		t.Fatal("OPDS buckets not exhausted")
	}
	if !rl.loginIP.peek("ip:203.0.113.5") || !rl.loginUser.peek("user:alice") || !rl.refreshIP.peek("ip:203.0.113.5") {
		t.Error("exhausting OPDS buckets leaked into login/refresh buckets")
	}

	for range 10 {
		rl.loginIP.allow("ip:198.51.100.7")
	}
	if !rl.opdsIP.peek("ip:198.51.100.7") {
		t.Error("exhausting the login bucket leaked into the OPDS bucket")
	}
}

func TestOPDSLimiterIsLRUBounded(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	rl := newOPDSLimits(clock)
	for i := range maxBuckets + 50 {
		rl.opdsIP.allow(fmt.Sprintf("ip:10.%d.%d.%d", i>>16&255, i>>8&255, i&255))
	}
	if got := rl.opdsIP.len(); got != maxBuckets {
		t.Errorf("opdsIP buckets = %d, want %d", got, maxBuckets)
	}
}
