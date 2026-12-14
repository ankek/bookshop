// Package push implements the authenticated WebSocket push channel
// (contracts/ws-push.md, FR-P-01..14): a per-recipient-authorized hub, the
// topic registry (8 emitted, 4 reserved, plus the library-scan-progress
// alias) and the `/ws` handler.
//
// This file holds the shared types and Options; the handler is in ws.go.
package push

import (
	"context"
	"errors"
	"time"

	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// ErrReservedTopic is returned when a caller tries to emit a reserved
// destination (FR-P-06). Reserved names exist in the registry and are never
// emitted.
var ErrReservedTopic = errors.New("push: reserved topic")

// Close codes (contracts/ws-push.md).
const (
	CloseUnauthorized = 4401
	CloseForbidden    = 4403
	CloseSlowConsumer = 4408
)

// DefaultAuthTimeout is how long a new socket has to send its auth frame.
const DefaultAuthTimeout = 10 * time.Second

// TokenVerifier is satisfied by *auth.Signer.
type TokenVerifier interface {
	Verify(token string, want auth.Audience) (*auth.Claims, error)
}

// UserDirectory resolves the current state of a user (library assignments,
// admin flag). A missing user means the socket must be treated as revoked.
type UserDirectory interface {
	ByID(ctx context.Context, id int64) (*domain.User, error)
}

// Options configures a Hub.
type Options struct {
	Verifier TokenVerifier
	Users    UserDirectory
	// AuthTimeout bounds the wait for the first auth frame; zero means
	// DefaultAuthTimeout.
	AuthTimeout time.Duration
	// AllowedOrigins extends the same-origin upgrade policy.
	AllowedOrigins []string
	// AuthzTTL bounds how long a user's library/admin state is cached for
	// delivery decisions; zero or anything above MaxAuthzTTL means MaxAuthzTTL.
	AuthzTTL time.Duration
	// PingInterval is the server ping period; zero means DefaultPingInterval.
	PingInterval time.Duration
	// QueueSize is the per-connection buffer; zero means QueueSize (256).
	QueueSize int
	// Clock is injectable for tests; nil means the wall clock.
	Clock Clock
	// NewTicker builds the ping ticker; nil means time.NewTicker.
	NewTicker NewTickerFunc
	// OnSubscribe, when set, runs after a connection successfully subscribes
	// to a topic (e.g. to replay the /queue/log ring snapshot).
	OnSubscribe func(c *Conn, topic string)
}
