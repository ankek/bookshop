package handler

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	// opdsChallenge is the WWW-Authenticate value of every chain-1 401.
	opdsChallenge = `Basic realm="BookShop OPDS", charset="UTF-8"`
	// opdsRetryAfter is the Retry-After value of a rate-limit refusal, seconds.
	opdsRetryAfter = "60"

	// opdsVerifiedTTL is how long a bcrypt-verified Basic credential is
	// remembered. An OPDS reader sends the same credential on every feed,
	// cover and download request; re-running bcrypt for each would cost tens
	// of milliseconds per thumbnail.
	opdsVerifiedTTL = 5 * time.Minute
	// opdsVerifiedMax bounds the cache: past it, expired entries are swept
	// and, if that is not enough, the whole cache is dropped.
	opdsVerifiedMax = 1024
)

// OPDSUserLookup is the account lookup chain 1 needs: the same by-username
// read POST /auth/login uses.
type OPDSUserLookup interface {
	ByUsername(ctx context.Context, username string) (*domain.User, error)
}

// OPDSAuth authenticates chain 1 (/opds/**) with HTTP Basic carrying the
// account's own username and password, verified exactly as /auth/login
// verifies them (spec 007 FR-2). Every registered user may use the catalog:
// there is no permission gate and no master switch (FR-3). It never reads a
// Bearer header.
type OPDSAuth struct {
	// Users resolves the presented username on every request, so a deleted
	// account or a changed password takes effect immediately.
	Users OPDSUserLookup
	// Limits holds the OPDS failure buckets, separate from the login ones.
	Limits *RateLimits

	verified verifiedCache
}

// Middleware authenticates a chain-1 request, in order: a missing or
// non-Basic Authorization header is a bare challenge that costs nothing; a
// limited address or username is refused; the presented credential is
// verified. Only a presented-but-wrong credential consumes rate-limit tokens.
func (a *OPDSAuth) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.serve(w, r, next)
		})
	}
}

func (a *OPDSAuth) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	encoded, ok := basicToken(r.Header.Get("Authorization"))
	if !ok {
		opdsChallengeResponse(w)
		return
	}

	r = a.Limits.withClientIP(r)
	ip := "ip:" + middleware.ClientIP(r)

	username, password, parsed := decodeBasic(encoded)
	userKey := ""
	if username != "" {
		userKey = "user:" + strings.ToLower(username)
	}

	if !a.Limits.opdsIP.peek(ip) || (userKey != "" && !a.Limits.opdsUser.peek(userKey)) {
		audit(r, auditlog.ActionOPDSRateLimited)
		w.Header().Set("Retry-After", opdsRetryAfter)
		opdsError(w, http.StatusTooManyRequests, "Too Many Requests")
		return
	}

	fail := func() {
		// Every presented-but-wrong credential costs both buckets (DEC-054).
		a.Limits.opdsIP.allow(ip)
		if userKey != "" {
			a.Limits.opdsUser.allow(userKey)
		}
		audit(r, auditlog.ActionOPDSAuthFailed, "username", username)
		opdsChallengeResponse(w)
	}

	if !parsed || username == "" || password == "" {
		fail()
		return
	}

	// An unknown username and a wrong password are the same 401, as on
	// /auth/login, so the catalog cannot be used to enumerate accounts.
	user, err := a.Users.ByUsername(r.Context(), username)
	if errors.Is(err, postgres.ErrNotFound) {
		fail()
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "opds: user lookup failed", "error", err)
		opdsError(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}

	if !a.verified.hit(username, password, user, time.Now()) {
		if err := auth.VerifyPassword(user.PasswordHash, password); err != nil {
			fail()
			return
		}
		a.verified.store(username, password, user, time.Now())
	}

	r = r.WithContext(middleware.WithUser(r.Context(), user))
	next.ServeHTTP(w, r)
}

// verifiedCache remembers credentials bcrypt has already accepted. An entry
// is keyed by an HMAC of username and password under a per-process random
// key (the password itself is never held), and is valid only while the
// account's stored hash is unchanged: a password change or reset invalidates
// it at once, and a deleted account never reaches the cache because the user
// is looked up first.
type verifiedCache struct {
	once    sync.Once
	key     []byte
	mu      sync.Mutex
	entries map[[sha256.Size]byte]verifiedEntry
}

type verifiedEntry struct {
	userID  int64
	hash    string
	expires time.Time
}

func (c *verifiedCache) mac(username, password string) [sha256.Size]byte {
	c.once.Do(func() {
		c.key = make([]byte, 32)
		if _, err := rand.Read(c.key); err != nil {
			// Without a key the cache is unsafe; an empty key disables it.
			c.key = nil
		}
		c.entries = make(map[[sha256.Size]byte]verifiedEntry)
	})
	m := hmac.New(sha256.New, c.key)
	m.Write([]byte(strings.ToLower(username)))
	m.Write([]byte{0})
	m.Write([]byte(password))
	var out [sha256.Size]byte
	copy(out[:], m.Sum(nil))
	return out
}

func (c *verifiedCache) hit(username, password string, u *domain.User, now time.Time) bool {
	k := c.mac(username, password)
	if c.key == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[k]
	if !ok {
		return false
	}
	if now.After(e.expires) || e.userID != u.ID || e.hash != u.PasswordHash {
		delete(c.entries, k)
		return false
	}
	return true
}

func (c *verifiedCache) store(username, password string, u *domain.User, now time.Time) {
	k := c.mac(username, password)
	if c.key == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= opdsVerifiedMax {
		for key, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, key)
			}
		}
		if len(c.entries) >= opdsVerifiedMax {
			clear(c.entries)
		}
	}
	c.entries[k] = verifiedEntry{userID: u.ID, hash: u.PasswordHash, expires: now.Add(opdsVerifiedTTL)}
}

// opdsChallengeResponse is the 401 that invites credentials.
func opdsChallengeResponse(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", opdsChallenge)
	opdsError(w, http.StatusUnauthorized, "Unauthorized")
}

// basicToken returns the base64 part of a Basic Authorization header. Any
// other scheme (Bearer included, DEC-051), an absent header or an empty token
// is not a presented credential.
func basicToken(header string) (string, bool) {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

// decodeBasic splits a Basic token into username and password. ok is false
// when the token is not base64 or has no colon. The password may itself
// contain colons (RFC 7617).
func decodeBasic(token string) (username, password string, ok bool) {
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return "", "", false
	}
	username, password, ok = strings.Cut(string(raw), ":")
	return username, password, ok
}
