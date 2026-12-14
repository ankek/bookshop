package postgres

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/auth"
)

// RefreshStore persists refresh tokens so sessions can be revoked centrally.
type RefreshStore struct{ pool *pgxpool.Pool }

// NewRefreshStore builds a RefreshStore.
func NewRefreshStore(pool *pgxpool.Pool) *RefreshStore { return &RefreshStore{pool: pool} }

// Issue mints an opaque refresh token, stores its hash, and returns the raw
// value. Only the hash is persisted: a database read must not yield usable
// credentials.
func (s *RefreshStore) Issue(ctx context.Context, userID int64, ttl time.Duration) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate refresh token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)

	_, err := s.pool.Exec(ctx,
		`INSERT INTO refresh_tokens (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		userID, auth.HashRefreshToken(token), time.Now().UTC().Add(ttl))
	if err != nil {
		return "", fmt.Errorf("persist refresh token: %w", err)
	}
	return token, nil
}

// ErrRefreshInvalid covers an unknown, expired, or revoked refresh token.
var ErrRefreshInvalid = errors.New("refresh token invalid")

// Consume validates a refresh token and revokes it, returning the user id.
//
// Rotation on every use means a stolen token is usable at most once, and the
// legitimate client's next refresh fails visibly rather than silently sharing
// the session.
func (s *RefreshStore) Consume(ctx context.Context, token string) (int64, error) {
	var userID int64
	err := s.pool.QueryRow(ctx,
		`UPDATE refresh_tokens SET revoked_at = now()
		 WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > now()
		 RETURNING user_id`,
		auth.HashRefreshToken(token)).Scan(&userID)

	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrRefreshInvalid
	}
	if err != nil {
		return 0, fmt.Errorf("consume refresh token: %w", err)
	}
	return userID, nil
}

// Revoke marks a single token revoked. Revoking an already-revoked or unknown
// token is not an error: logout must be idempotent.
func (s *RefreshStore) Revoke(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE refresh_tokens SET revoked_at = now()
		 WHERE token_hash = $1 AND revoked_at IS NULL`,
		auth.HashRefreshToken(token))
	return err
}

// RevokeAllForUser signs a user out everywhere.
func (s *RefreshStore) RevokeAllForUser(ctx context.Context, userID int64) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE refresh_tokens SET revoked_at = now()
		 WHERE user_id = $1 AND revoked_at IS NULL`, userID)
	return err
}
