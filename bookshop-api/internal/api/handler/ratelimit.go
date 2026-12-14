package handler

import (
	"bytes"
	"container/list"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/clientip"
)

// Rate limiting for the credential endpoints (FR-E-07, architecture §9.4).
//
// Deliberately in-process: BookShop is a single-instance deployment, and the
// goal is to blunt credential stuffing, not to be a distributed quota system.

const (
	// maxBuckets bounds each keyed LRU (one for login IPs, one for login
	// usernames, one for refresh IPs). Under IP rotation the oldest bucket is
	// evicted, so memory stays O(maxBuckets) whatever an attacker does.
	maxBuckets = 10_000
	// sweepEvery is the minimum gap between idle-bucket sweeps.
	sweepEvery = time.Minute
	// maxLoginBody caps how much of the login body is peeked for the username.
	maxLoginBody = 64 << 10
)

// RateLimitConfig configures the login and refresh limiters (arch §9.4).
type RateLimitConfig struct {
	// Login bucket: both ip:<addr> and user:<lower(username)> must have a token.
	LoginPerMinute int // refill rate, tokens per minute (production: 10)
	LoginBurst     int // bucket size (production: 10)
	// Refresh bucket: ip:<addr> only.
	RefreshPerMinute int // production: 10
	RefreshBurst     int // production: 10
	// OPDS buckets: ip:<addr> and user:<lower(username)>, separate from login.
	// Only failed OPDS authentications consume a token (FR-023).
	OPDSPerMinute int // production: 10
	OPDSBurst     int // production: 10
	// TrustedProxies: X-Forwarded-For is honoured only when RemoteAddr is inside one of these.
	TrustedProxies []netip.Prefix
	// Now is the clock; nil means time.Now. Tests inject a fake one.
	Now func() time.Time
}

// RateLimits owns the keyed token buckets.
type RateLimits struct {
	trusted   []netip.Prefix
	loginIP   *keyedLimiter
	loginUser *keyedLimiter
	refreshIP *keyedLimiter
	opdsIP    *keyedLimiter
	opdsUser  *keyedLimiter
}

// NewRateLimits builds the limiters. Non-positive values fall back to the
// production defaults (10/min, burst 10).
func NewRateLimits(cfg RateLimitConfig) *RateLimits {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	pos := func(v int) int {
		if v <= 0 {
			return 10
		}
		return v
	}
	return &RateLimits{
		trusted:   cfg.TrustedProxies,
		loginIP:   newKeyedLimiter(pos(cfg.LoginPerMinute), pos(cfg.LoginBurst), maxBuckets, now),
		loginUser: newKeyedLimiter(pos(cfg.LoginPerMinute), pos(cfg.LoginBurst), maxBuckets, now),
		refreshIP: newKeyedLimiter(pos(cfg.RefreshPerMinute), pos(cfg.RefreshBurst), maxBuckets, now),
		opdsIP:    newKeyedLimiter(pos(cfg.OPDSPerMinute), pos(cfg.OPDSBurst), maxBuckets, now),
		opdsUser:  newKeyedLimiter(pos(cfg.OPDSPerMinute), pos(cfg.OPDSBurst), maxBuckets, now),
	}
}

// ParseTrustedProxies parses the TRUSTED_PROXIES value: comma-separated CIDRs
// or bare IPs, blank = none.
func ParseTrustedProxies(s string) ([]netip.Prefix, error) {
	return clientip.ParseTrustedProxies(s)
}

// LoginMiddleware limits POST /auth/login. Both the client address and the
// (lower-cased) username need a token. The body is peeked and restored; a
// malformed body is limited by address only and left for the handler's 400.
func (l *RateLimits) LoginMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r = l.withClientIP(r)
			ip := middleware.ClientIP(r)

			ok := l.loginIP.allow("ip:" + ip)
			if ok {
				if name := peekUsername(r); name != "" {
					ok = l.loginUser.allow("user:" + strings.ToLower(name))
				}
			}
			if !ok {
				audit(r, auditlog.ActionLoginRateLimited)
				refuse(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RefreshMiddleware limits POST /auth/refresh by client address only.
func (l *RateLimits) RefreshMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r = l.withClientIP(r)
			if !l.refreshIP.allow("ip:" + middleware.ClientIP(r)) {
				audit(r, auditlog.ActionRefreshRateLimited)
				refuse(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// withClientIP resolves the client address with this limiter's trusted-proxy
// list through the shared resolver, so the bucket key and the audit row agree.
func (l *RateLimits) withClientIP(r *http.Request) *http.Request {
	ctx := middleware.ContextWithClientIP(r.Context(), clientip.Resolve(r, l.trusted))
	return r.WithContext(ctx)
}

// refuse writes the frozen 429 envelope. The caller has already written the one
// audit row (the action is passed to audit() as a constant, which the AST test
// requires); it carries the actor ("anonymous"), the resolved remote address
// and a UTC occurred-at stamped by the audit store.
func refuse(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(w, r, httpx.NewError(httpx.ErrRateLimited, "Too many attempts; try again shortly"))
}

// peekUsername reads the JSON body's username and puts the body back.
func peekUsername(r *http.Request) string {
	if r.Body == nil || r.Body == http.NoBody {
		return ""
	}
	orig := r.Body
	b, _ := io.ReadAll(io.LimitReader(orig, maxLoginBody))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(b), orig), orig}

	var req struct {
		Username string `json:"username"`
	}
	if json.Unmarshal(b, &req) != nil {
		return ""
	}
	return req.Username
}

// keyedLimiter is a token-bucket-per-key map with LRU eviction and an idle
// sweep.
//
// Bound: at most max entries. Inserting into a full map evicts the least
// recently used key, so a client rotating through millions of addresses can
// neither grow memory nor (beyond its own churn) disturb other keys' buckets.
//
// Sweep: at most once per sweepEvery, on the next call, every bucket idle for
// at least a full refill (burst/rate) is dropped. Such a bucket is full again,
// so deleting it is indistinguishable from keeping it.
type keyedLimiter struct {
	mu        sync.Mutex
	limit     rate.Limit
	burst     int
	max       int
	idle      time.Duration
	now       func() time.Time
	lastSweep time.Time
	order     *list.List // front = most recently used
	items     map[string]*list.Element
}

type bucket struct {
	key      string
	lim      *rate.Limiter
	lastUsed time.Time
}

func newKeyedLimiter(perMinute, burst, max int, now func() time.Time) *keyedLimiter {
	per := rate.Limit(float64(perMinute) / 60.0)
	return &keyedLimiter{
		limit: per,
		burst: burst,
		max:   max,
		idle:  time.Duration(float64(burst) / float64(per) * float64(time.Second)),
		now:   now,
		order: list.New(),
		items: make(map[string]*list.Element),
	}
}

// allow takes one token from key's bucket, creating it on first use.
func (k *keyedLimiter) allow(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()

	now := k.now()
	k.sweepLocked(now)

	var b *bucket
	if el, ok := k.items[key]; ok {
		k.order.MoveToFront(el)
		b = el.Value.(*bucket)
	} else {
		if k.order.Len() >= k.max {
			k.evictLocked(k.order.Back())
		}
		b = &bucket{key: key, lim: rate.NewLimiter(k.limit, k.burst)}
		k.items[key] = k.order.PushFront(b)
	}
	b.lastUsed = now
	return b.lim.AllowN(now, 1)
}

// peek reports whether key currently has a token, without consuming one or
// creating a bucket. A key never seen has a full bucket.
func (k *keyedLimiter) peek(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()

	now := k.now()
	k.sweepLocked(now)

	el, ok := k.items[key]
	if !ok {
		return true
	}
	return el.Value.(*bucket).lim.TokensAt(now) >= 1
}

func (k *keyedLimiter) sweepLocked(now time.Time) {
	if now.Sub(k.lastSweep) < sweepEvery {
		return
	}
	k.lastSweep = now
	// The list is ordered by recency, so idle buckets are a suffix.
	for el := k.order.Back(); el != nil; {
		prev := el.Prev()
		if now.Sub(el.Value.(*bucket).lastUsed) < k.idle {
			break
		}
		k.evictLocked(el)
		el = prev
	}
}

func (k *keyedLimiter) evictLocked(el *list.Element) {
	if el == nil {
		return
	}
	delete(k.items, el.Value.(*bucket).key)
	k.order.Remove(el)
}

func (k *keyedLimiter) len() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.order.Len()
}
