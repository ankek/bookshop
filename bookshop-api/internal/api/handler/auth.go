package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// UserRepo is the account storage the auth handler needs.
type UserRepo interface {
	Count(ctx context.Context) (int64, error)
	ByUsername(ctx context.Context, username string) (*domain.User, error)
	ByID(ctx context.Context, id int64) (*domain.User, error)
	Create(ctx context.Context, p postgres.CreateParams) (int64, error)
}

// RefreshRepo is the refresh-token storage the auth handler needs.
type RefreshRepo interface {
	Issue(ctx context.Context, userID int64, ttl time.Duration) (string, error)
	Consume(ctx context.Context, token string) (int64, error)
	Revoke(ctx context.Context, token string) error
}

// Auth serves first-run setup, login, refresh, and logout.
type Auth struct {
	Users      UserRepo
	Refresh    RefreshRepo
	Signer     *auth.Signer
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	BcryptCost int
}

// SetupStatus is GET /api/v1/setup/status.
func (h *Auth) SetupStatus(w http.ResponseWriter, r *http.Request) {
	n, err := h.Users.Count(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, dto.SetupStatus{Completed: n > 0})
}

// Setup is POST /api/v1/setup: the guided first run that creates the
// administrator.
//
// No default credentials exist at any point (input.md §2B), so this is the only
// way an account comes into being on a fresh installation, and it closes as
// soon as one exists.
func (h *Auth) Setup(w http.ResponseWriter, r *http.Request) {
	var req dto.SetupRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	if err := validateCredentials(req.Username, req.Password); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	n, err := h.Users.Count(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if n > 0 {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrSetupAlreadyCompleted,
			"Setup has already been completed"))
		return
	}

	hash, err := auth.HashPassword(req.Password, h.BcryptCost)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	// The first account is an administrator; permissions are implicit for
	// admins, so none are granted explicitly.
	id, err := h.Users.Create(r.Context(), postgres.CreateParams{
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: hash,
		Admin:        true,
	})
	if err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrUsernameTaken, "Username is taken"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}

	// The request is anonymous, but the row belongs to the account it made.
	ar := r.WithContext(middleware.WithUser(r.Context(), &domain.User{ID: id, Username: req.Username}))
	audit(ar, auditlog.ActionSetupCompleted, "username", req.Username)

	httpx.WriteNoContent(w)
}

// Login is POST /api/v1/auth/login. Rate limiting is RateLimits.LoginMiddleware,
// mounted on the route.
func (h *Auth) Login(w http.ResponseWriter, r *http.Request) {
	var req dto.LoginRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	// A username lookup miss and a password mismatch produce the same error,
	// so the endpoint cannot be used to enumerate accounts.
	user, err := h.Users.ByUsername(r.Context(), req.Username)
	if err != nil {
		audit(r, auditlog.ActionLoginFailure, "username", req.Username)
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized, "Invalid username or password"))
		return
	}
	if err := auth.VerifyPassword(user.PasswordHash, req.Password); err != nil {
		audit(r, auditlog.ActionLoginFailure, "username", req.Username)
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized, "Invalid username or password"))
		return
	}

	if h.issueTokens(w, r, user.ID) {
		ar := r.WithContext(middleware.WithUser(r.Context(), user))
		audit(ar, auditlog.ActionLoginSuccess)
	}
}

// RefreshToken is POST /api/v1/auth/refresh. Rate limiting is
// RateLimits.RefreshMiddleware, mounted on the route.
func (h *Auth) RefreshToken(w http.ResponseWriter, r *http.Request) {
	var req dto.RefreshRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	userID, err := h.Refresh.Consume(r.Context(), req.RefreshToken)
	if err != nil {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrRefreshTokenInvalid,
			"Refresh token is invalid or expired"))
		return
	}

	h.issueTokens(w, r, userID)
}

// Logout is POST /api/v1/auth/logout. Idempotent.
func (h *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	var req dto.RefreshRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Refresh.Revoke(r.Context(), req.RefreshToken); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	audit(r, auditlog.ActionLogout)
	httpx.WriteNoContent(w)
}

// Me is GET /api/v1/auth/me.
func (h *Auth) Me(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, r, http.StatusOK, userToDTO(middleware.MustUser(r.Context())))
}

// issueTokens writes the token response and reports whether it succeeded.
func (h *Auth) issueTokens(w http.ResponseWriter, r *http.Request, userID int64) bool {
	access, err := h.Signer.Issue(userID, auth.AudienceAccess, "", h.AccessTTL)
	if err != nil {
		httpx.WriteError(w, r, err)
		return false
	}
	refresh, err := h.Refresh.Issue(r.Context(), userID, h.RefreshTTL)
	if err != nil {
		httpx.WriteError(w, r, err)
		return false
	}

	httpx.WriteJSON(w, r, http.StatusOK, dto.TokenResponse{
		AccessToken:  access,
		RefreshToken: refresh,
		TokenType:    "Bearer",
		ExpiresIn:    int64(h.AccessTTL.Seconds()),
	})
	return true
}

// minPasswordLength is defined once so that setup, user creation, and a
// password change cannot drift into enforcing different minimums.
const minPasswordLength = 8

func validateCredentials(username, password string) error {
	var details []string
	if len(strings.TrimSpace(username)) < 3 {
		details = append(details, "username must be at least 3 characters")
	}
	if len(password) < minPasswordLength {
		details = append(details, passwordTooShort)
	}
	if len(details) > 0 {
		return httpx.NewError(httpx.ErrValidationFailed, "Invalid credentials").
			WithDetails(details)
	}
	return nil
}

const passwordTooShort = "password must be at least 8 characters"

func validatePassword(password string) error {
	if len(password) < minPasswordLength {
		return httpx.NewError(httpx.ErrValidationFailed, "Invalid password").
			WithDetails([]string{passwordTooShort})
	}
	return nil
}
