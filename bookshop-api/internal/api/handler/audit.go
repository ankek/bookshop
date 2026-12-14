package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/logtail"
)

// auditAppendTimeout bounds one Append so a stuck database cannot hold a
// request open.
const auditAppendTimeout = 5 * time.Second

type auditStoreKey struct{}

// WithAuditStore returns middleware that makes store available to audit().
// The router installs it once for every route (api.Deps.Audit, wired in
// main.go). A nil store is tolerated: audit() then only logs.
func WithAuditStore(store auditlog.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if store == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), auditStoreKey{}, store)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// extraDeniedAuditKeys extends logtail's key denylist with the hash-bearing
// names that must never be persisted in an audit row (FR-A-08). Compared
// after lower-casing and removing '_', '-' and '.'.
//
// apiKey and url (DEC-077, FR-044): a metadata provider key never reaches an
// audit row, and a cover URL fetch records its host only, never the full URL
// with its path and query. Matching is exact, so "host" or "coverUrl" are kept.
var extraDeniedAuditKeys = map[string]struct{}{
	"hash": {}, "passwordhash": {}, "tokenhash": {}, "refreshtokenhash": {},
	"secret": {}, "secrethash": {},
	"apikey": {}, "url": {},
}

func deniedAuditKey(k string) bool {
	if logtail.IsDeniedKey(k) {
		return true
	}
	n := strings.NewReplacer("_", "", "-", "", ".", "").Replace(strings.ToLower(k))
	_, ok := extraDeniedAuditKeys[n]
	return ok
}

// auditDetails turns the alternating key/value attrs into the stored details
// map. Denylisted keys are dropped entirely and secret-looking substrings in
// values are masked.
func auditDetails(attrs []any) map[string]any {
	d := make(map[string]any, len(attrs)/2)
	for i := 0; i+1 < len(attrs); i += 2 {
		k, ok := attrs[i].(string)
		if !ok || k == "" || deniedAuditKey(k) {
			continue
		}
		d[k] = logtail.RedactValue(attrs[i+1])
	}
	return d
}

// audit records a security-relevant action.
//
// input.md §4 (SECURITY): record an audit entry with source address for every
// authentication event, permission change, administrative action, and
// destructive operation. The structured log line is always emitted; when a
// store was injected (WithAuditStore) the same fields are also appended to the
// tamper-evident audit table.
//
// An append failure is logged at error level and never fails the request.
func audit(r *http.Request, action string, attrs ...any) {
	actor := "anonymous"
	var actorID *int64
	if u, ok := middleware.UserFrom(r.Context()); ok {
		actor = u.Username
		id := u.ID
		actorID = &id
	}
	remote := middleware.ClientIP(r)

	args := make([]any, 0, len(attrs)+6)
	args = append(args, "audit", true, "action", action,
		"actor", actor, "remote", remote)
	args = append(args, attrs...)

	slog.InfoContext(r.Context(), "audit", args...)

	store, _ := r.Context().Value(auditStoreKey{}).(auditlog.Store)
	if store == nil {
		return
	}
	appendAudit(r.Context(), store, auditlog.Entry{
		Action:     action,
		ActorID:    actorID,
		Actor:      actor,
		RemoteAddr: remote,
		Details:    auditDetails(attrs),
	})
}

// appendAudit writes e. System actors have no request, so they use a
// background context; request actors keep the request's values but not its
// cancellation, so a client disconnect cannot drop the row.
func appendAudit(ctx context.Context, store auditlog.Store, e auditlog.Entry) {
	if e.Actor == "system" {
		ctx = context.Background()
	} else {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, auditAppendTimeout)
	defer cancel()
	if _, err := store.Append(ctx, e); err != nil {
		slog.ErrorContext(ctx, "audit append failed", "action", e.Action, "actor", e.Actor, "error", err)
	}
}
