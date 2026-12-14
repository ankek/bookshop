// Package middleware holds the per-client-class authentication stacks and the
// cross-cutting request middleware.
//
// The Java app defines nine ordered security chains, each matched to a distinct
// client class (reverse-engineering.md §4). That ordering is reproduced here;
// a route landing in the wrong chain is the most likely security regression in
// the rewrite (reverse-engineering.md §9.4).
package middleware

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/clientip"
	"github.com/bookshop-app/bookshop/internal/domain"
)

type contextKey string

const userKey contextKey = "user"

// UserFrom returns the authenticated user, if any.
func UserFrom(ctx context.Context) (*domain.User, bool) {
	u, ok := ctx.Value(userKey).(*domain.User)
	return u, ok
}

// WithUser returns ctx carrying u as the acting user. Handlers that establish
// identity themselves (login, setup) use it so audit() attributes the row to
// that user instead of "anonymous".
func WithUser(ctx context.Context, u *domain.User) context.Context {
	return context.WithValue(ctx, userKey, u)
}

// MustUser returns the authenticated user, panicking if the route was not
// wrapped in RequireAuth. The panic is a programming error, caught by Recover.
func MustUser(ctx context.Context) *domain.User {
	u, ok := UserFrom(ctx)
	if !ok {
		panic("route requires authentication but was not wrapped in RequireAuth")
	}
	return u
}

// UserLoader fetches a user by id for the auth middleware.
type UserLoader interface {
	ByID(ctx context.Context, id int64) (*domain.User, error)
}

// RequireAuth is chain 8: Bearer JWT for the browser and API clients.
//
// The user is reloaded from the database on every request rather than trusted
// from the token, so a permission change or a library revocation takes effect
// immediately instead of at the next token refresh.
func RequireAuth(signer *auth.Signer, users UserLoader) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header := r.Header.Get("Authorization")
			token, ok := strings.CutPrefix(header, "Bearer ")
			if !ok || token == "" {
				httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized, "Authentication required"))
				return
			}

			claims, err := signer.Verify(token, auth.AudienceAccess)
			if err != nil {
				code := httpx.ErrUnauthorized
				if errors.Is(err, auth.ErrTokenExpired) {
					// The client needs to tell "refresh me" from
					// "re-authenticate".
					code = httpx.ErrTokenExpired
				}
				httpx.WriteError(w, r, httpx.NewError(code, "Invalid or expired token"))
				return
			}

			user, err := users.ByID(r.Context(), claims.UserID)
			if err != nil {
				httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized, "Account no longer exists"))
				return
			}

			ctx := context.WithValue(r.Context(), userKey, user)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequirePermission gates a route on a capability.
//
// Permissions are individual capabilities, not roles. An administrator holds
// every capability implicitly.
func RequirePermission(perm domain.Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := UserFrom(r.Context())
			if !ok {
				httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized, "Authentication required"))
				return
			}
			if !user.Can(perm) {
				// A user without a capability must have no path to the action,
				// including by constructing a request by hand (input.md §2B).
				httpx.WriteError(w, r, httpx.NewError(httpx.ErrForbidden,
					"Missing permission "+string(perm)))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAdmin gates a route on the administrator flag.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFrom(r.Context())
		if !ok || !user.Admin {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrForbidden, "Administrator access required"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Recover turns a panic into a 500 rather than a dropped connection.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.ErrorContext(r.Context(), "panic serving request",
					"path", r.URL.Path, "method", r.Method,
					"panic", rec, "stack", string(debug.Stack()))
				httpx.WriteError(w, r, httpx.NewError(httpx.ErrInternal, "Internal server error"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// statusRecorder captures the status code for request logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

// RequestLog emits one structured line per request.
func RequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		next.ServeHTTP(rec, r)

		level := slog.LevelInfo
		if rec.status >= 500 {
			level = slog.LevelError
		}
		slog.Log(r.Context(), level, "request",
			"method", r.Method, "path", r.URL.Path, "status", rec.status,
			"bytes", rec.bytes, "duration_ms", time.Since(start).Milliseconds(),
			"remote", clientIP(r))
	})
}

// CORS applies the cross-origin policy.
//
// The default is SAME-ORIGIN: allowedOrigins empty means no CORS headers are
// emitted at all. The Java app defaulted ALLOWED_ORIGINS to "*" for backward
// compatibility and merely logged a warning; input.md §4 reverses that
// deliberately.
func CORS(allowedOrigins []string) func(http.Handler) http.Handler {
	exposed := strings.Join([]string{
		"Content-Disposition", "Content-Range", "Accept-Ranges", "ETag", "Content-Length",
	}, ", ")

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin != "" && slices.Contains(allowedOrigins, origin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Access-Control-Expose-Headers", exposed)
				w.Header().Add("Vary", "Origin")

				if r.Method == http.MethodOptions {
					w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
					w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
					w.Header().Set("Access-Control-Max-Age", "600")
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

type clientIPKey struct{}

// WithClientIP returns middleware that resolves the client address once per
// request (clientip.Resolve with the TRUSTED_PROXIES list) and stores it in the
// request context, so the request log, the audit trail and the rate limiter
// all see the same value.
func WithClientIP(trusted []netip.Prefix) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(ContextWithClientIP(r.Context(), clientip.Resolve(r, trusted))))
		})
	}
}

// ContextWithClientIP stores an already resolved client address.
func ContextWithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}

// ClientIP returns the resolved source address for audit entries and logs.
//
// It is the value WithClientIP stored. Without it (a handler mounted outside
// the router) it falls back to the RemoteAddr host only: X-Forwarded-For is
// client-controlled and is never trusted without an explicit TRUSTED_PROXIES.
func ClientIP(r *http.Request) string { return clientIP(r) }

func clientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(clientIPKey{}).(string); ok && ip != "" {
		return ip
	}
	return clientip.Resolve(r, nil)
}

// RequireCoverToken is chain 4: the cover media route.
//
// An <img> element cannot send an Authorization header, so the token travels
// in the query string. That is only safe because the token is scoped: it
// carries the cover audience and is bound to one book id, and it expires in
// minutes, so a URL leaked through a proxy log or a referrer header grants one
// book's cover for a few minutes and nothing else (input.md §4, HTTP LAYER).
//
// A Bearer header is still accepted, for clients that can send one.
func RequireCoverToken(signer *auth.Signer, users UserLoader, resourceParam func(*http.Request) string) func(http.Handler) http.Handler {
	bearer := RequireAuth(signer, users)

	return func(next http.Handler) http.Handler {
		scoped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := r.URL.Query().Get("token")
			if token == "" {
				// No scoped token: fall back to the ordinary bearer chain,
				// which produces the right 401 when there is no credential at
				// all.
				bearer(next).ServeHTTP(w, r)
				return
			}

			claims, err := signer.VerifyResource(token, auth.AudienceCover, resourceParam(r))
			if err != nil {
				httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized,
					"Invalid or expired media token"))
				return
			}

			user, err := users.ByID(r.Context(), claims.UserID)
			if err != nil {
				httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized,
					"Account no longer exists"))
				return
			}

			ctx := context.WithValue(r.Context(), userKey, user)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
		return scoped
	}
}

// SettingsReader supplies the administrator-configured settings.
type SettingsReader interface {
	Get(ctx context.Context) (domain.Settings, error)
}

// PageDefaults puts the configured default page size into the request context
// so every list endpoint honors it without carrying a settings dependency of
// its own (httpx.WithDefaultPageSize).
//
// A settings read failure is logged and the request continues on the built-in
// default. This is a display preference, not a safety property: refusing to
// serve a book list because the page size could not be read would turn a
// cosmetic setting into an outage. Contrast RequireAuth, where a failed load
// must reject.
func PageDefaults(settings SettingsReader) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s, err := settings.Get(r.Context())
			if err != nil {
				slog.WarnContext(r.Context(), "settings unavailable, using built-in page size",
					"error", err)
				next.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r.WithContext(httpx.WithDefaultPageSize(r.Context(), s.DefaultPageSize)))
		})
	}
}

// Unwrap lets http.ResponseController reach the underlying writer's Flush and
// Hijack. Without it the request-log wrapper hides http.Hijacker and every
// WebSocket upgrade fails with 501.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Hijack implements http.Hijacker for code that type-asserts the writer
// (such as WebSocket libraries) rather than using http.ResponseController. A
// successful hijack is an upgrade, so it is logged as 101.
func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, rw, err := hj.Hijack()
	if err == nil {
		s.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

// Flush implements http.Flusher for streaming responses.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
