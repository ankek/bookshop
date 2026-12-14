// Package auth issues and verifies tokens and hashes passwords.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Audience separates token classes so a token minted for one purpose cannot be
// replayed against another.
//
// This is what makes the query-parameter media tokens safe: AudienceCover is
// bound to a single book and expires in minutes, and is never the caller's
// session token (input.md §4, HTTP LAYER).
type Audience string

const (
	AudienceAccess  Audience = "access"
	AudienceRefresh Audience = "refresh"
	AudienceCover   Audience = "cover"
)

// Claims is the JWT payload.
type Claims struct {
	jwt.RegisteredClaims
	UserID int64    `json:"uid"`
	Aud    Audience `json:"aud_kind"`
	// Resource binds a scoped token to one object, e.g. the book id for a
	// cover token. Empty for session tokens.
	Resource string `json:"res,omitempty"`
}

// ErrTokenExpired distinguishes an expired token from a malformed one so the
// client knows to refresh rather than to re-authenticate.
var ErrTokenExpired = errors.New("token expired")

// ErrTokenInvalid covers every other verification failure.
var ErrTokenInvalid = errors.New("token invalid")

// Signer mints and verifies tokens with the persisted secret.
type Signer struct {
	secret []byte
}

// LoadSigner reads the signing secret, generating and persisting it on first
// run.
//
// input.md §4 (SECURITY): generate and persist the token signing secret on
// first run; never ship a default. A default secret in a self-hosted product
// means every installation shares forgeable tokens.
func LoadSigner(ctx context.Context, pool *pgxpool.Pool) (*Signer, error) {
	var secret []byte
	err := pool.QueryRow(ctx, `SELECT secret FROM jwt_secret WHERE id = 1`).Scan(&secret)
	if err == nil {
		return &Signer{secret: secret}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read jwt secret: %w", err)
	}

	secret = make([]byte, 64)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("generate jwt secret: %w", err)
	}

	// ON CONFLICT DO NOTHING then re-read: two processes starting together
	// must converge on one secret rather than each installing its own.
	if _, err := pool.Exec(ctx,
		`INSERT INTO jwt_secret (id, secret) VALUES (1, $1) ON CONFLICT (id) DO NOTHING`,
		secret); err != nil {
		return nil, fmt.Errorf("persist jwt secret: %w", err)
	}
	if err := pool.QueryRow(ctx, `SELECT secret FROM jwt_secret WHERE id = 1`).Scan(&secret); err != nil {
		return nil, fmt.Errorf("re-read jwt secret: %w", err)
	}

	return &Signer{secret: secret}, nil
}

// Issue mints a token.
func (s *Signer) Issue(userID int64, aud Audience, resource string, ttl time.Duration) (string, error) {
	now := time.Now().UTC()
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   fmt.Sprintf("%d", userID),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			NotBefore: jwt.NewNumericDate(now),
		},
		UserID:   userID,
		Aud:      aud,
		Resource: resource,
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.secret)
}

// Verify parses a token and checks that it carries the expected audience.
//
// The audience check is the important half: without it a cover token, which
// travels in a URL and therefore lands in proxy and browser logs, would be
// accepted as a session token.
func (s *Signer) Verify(token string, want Audience) (*Claims, error) {
	claims := &Claims{}
	_, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method %v", t.Header["alg"])
		}
		return s.secret, nil
	}, jwt.WithValidMethods([]string{"HS256"}))

	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, ErrTokenExpired
		}
		return nil, fmt.Errorf("%w: %v", ErrTokenInvalid, err)
	}

	if claims.Aud != want {
		return nil, fmt.Errorf("%w: token is for %q, not %q", ErrTokenInvalid, claims.Aud, want)
	}
	return claims, nil
}

// VerifyResource verifies a scoped token and checks it was minted for exactly
// this resource.
func (s *Signer) VerifyResource(token string, want Audience, resource string) (*Claims, error) {
	claims, err := s.Verify(token, want)
	if err != nil {
		return nil, err
	}
	if claims.Resource != resource {
		return nil, fmt.Errorf("%w: token is scoped to %q, not %q", ErrTokenInvalid, claims.Resource, resource)
	}
	return claims, nil
}

// HashRefreshToken hashes a refresh token for storage.
//
// A database read must not yield usable credentials, so the token itself is
// never stored.
func HashRefreshToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
