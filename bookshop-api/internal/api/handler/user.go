package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// UserAdminRepo is the account storage the user handler needs.
type UserAdminRepo interface {
	UserRepo
	List(ctx context.Context, limit, offset int32) ([]*domain.User, int64, error)
	Update(ctx context.Context, id int64, p postgres.UpdateParams) error
	Delete(ctx context.Context, id int64) error
	SetPassword(ctx context.Context, userID int64, hash string) error
	AdminCount(ctx context.Context) (int64, error)
}

// User serves account management.
//
// Two rules run through every handler here. Reading or editing another
// account requires the administrator flag; editing your own does not. And a
// non-administrator may never change permissions, library assignments, or the
// admin flag — including on their own account, which would otherwise be a
// one-request privilege escalation.
type User struct {
	Users      UserAdminRepo
	BcryptCost int
	// Sessions ends push sockets and drops cached authorization after account
	// changes. Optional: nil means no push hub is wired.
	Sessions push.SessionNotifier
}

// revoke ends the user's sockets. Callers invoke it only after the store call
// returned, i.e. after the change committed; a push failure never fails the
// request.
func (h *User) revoke(r *http.Request, userID int64, reason string) {
	if h.Sessions == nil {
		return
	}
	err := h.Sessions.Revoke(userID, reason)
	if err != nil {
		slog.WarnContext(r.Context(), "session revoke failed", "userId", userID, "reason", reason, "err", err)
	}
	audit(r, auditlog.ActionSessionRevoke, "userId", userID, "reason", reason, "delivered", err == nil)
}

// invalidate drops the user's cached authorization (A3).
func (h *User) invalidate(userID int64) {
	if h.Sessions != nil {
		h.Sessions.Invalidate(userID)
	}
}

// List is GET /api/v1/users.
func (h *User) List(w http.ResponseWriter, r *http.Request) {
	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	users, total, err := h.Users.List(r.Context(), page.Limit(), page.Offset())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out := make([]dto.User, 0, len(users))
	for _, u := range users {
		out = append(out, userToDTO(u))
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// Get is GET /api/v1/users/{id} — self or administrator.
func (h *User) Get(w http.ResponseWriter, r *http.Request) {
	target, err := h.loadTarget(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, userToDTO(target))
}

// Create is POST /api/v1/users.
//
// Responds 204 with no body, not 201 (reverse-engineering.md §15.1 point 6).
// A client expecting a body would break on a 201, so this is not a detail to
// "improve".
func (h *User) Create(w http.ResponseWriter, r *http.Request) {
	var req dto.CreateUserRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	if err := validateCredentials(req.Username, req.Password); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	perms, err := permissionsFromDTO(req.Permissions)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	hash, err := auth.HashPassword(req.Password, h.BcryptCost)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	id, err := h.Users.Create(r.Context(), postgres.CreateParams{
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: hash,
		Admin:        req.Admin,
		Permissions:  perms,
		LibraryIDs:   req.LibraryIDs,
	})
	if err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrUsernameTaken, "Username is taken"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}

	audit(r, auditlog.ActionUserCreate, "userId", id, "username", req.Username, "admin", req.Admin)
	httpx.WriteNoContent(w)
}

// Update is PUT /api/v1/users/{id}.
func (h *User) Update(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUser(r.Context())

	target, err := h.loadTarget(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req dto.UpdateUserRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	privileged := req.Admin != nil || req.Permissions != nil || req.LibraryIDs != nil
	if privileged && !caller.Admin {
		// Editing your own profile is allowed; granting yourself capabilities
		// is not.
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrForbidden,
			"Only an administrator may change permissions, libraries, or the admin flag"))
		return
	}

	params := postgres.UpdateParams{
		Email:        req.Email,
		EmailSet:     req.Email != nil,
		Admin:        req.Admin,
		LibraryIDs:   req.LibraryIDs,
		LibrariesSet: req.LibraryIDs != nil,
	}
	if req.Permissions != nil {
		perms, err := permissionsFromDTO(req.Permissions)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		params.Permissions = perms
		params.PermissionsSet = true
	}

	// Demoting the last administrator leaves an installation nobody can
	// administer — recoverable only by editing the database by hand.
	if target.Admin && req.Admin != nil && !*req.Admin {
		if err := h.refuseIfLastAdmin(r.Context()); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}

	if err := h.Users.Update(r.Context(), target.ID, params); err != nil {
		httpx.WriteError(w, r, userError(err))
		return
	}

	if privileged {
		h.invalidate(target.ID)
		audit(r, auditlog.ActionUserPermissionsChange, "userId", target.ID, "username", target.Username)
	}

	updated, err := h.Users.ByID(r.Context(), target.ID)
	if err != nil {
		httpx.WriteError(w, r, userError(err))
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, userToDTO(updated))
}

// Delete is DELETE /api/v1/users/{id}.
func (h *User) Delete(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUser(r.Context())

	target, err := h.loadTarget(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if target.ID == caller.ID {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed,
			"You cannot delete your own account"))
		return
	}
	if target.Admin {
		if err := h.refuseIfLastAdmin(r.Context()); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}

	if err := h.Users.Delete(r.Context(), target.ID); err != nil {
		httpx.WriteError(w, r, userError(err))
		return
	}

	h.revoke(r, target.ID, push.ReasonUserDeleted)
	audit(r, auditlog.ActionUserDelete, "userId", target.ID, "username", target.Username)
	httpx.WriteNoContent(w)
}

// ChangePassword is PUT /api/v1/users/{id}/password.
//
// A user changing their own password must prove the current one; an
// administrator resetting another user's does not, which is what makes a
// forgotten password recoverable without email.
func (h *User) ChangePassword(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUser(r.Context())

	target, err := h.loadTarget(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req dto.ChangePasswordRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := validatePassword(req.NewPassword); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	if target.ID == caller.ID {
		if req.CurrentPassword == nil ||
			auth.VerifyPassword(target.PasswordHash, *req.CurrentPassword) != nil {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrUnauthorized,
				"Current password is incorrect"))
			return
		}
	} else if !caller.Admin {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrForbidden,
			"Only an administrator may reset another user's password"))
		return
	}

	hash, err := auth.HashPassword(req.NewPassword, h.BcryptCost)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Users.SetPassword(r.Context(), target.ID, hash); err != nil {
		httpx.WriteError(w, r, userError(err))
		return
	}

	if target.ID != caller.ID {
		// Admin reset: the target's sessions must not outlive the old password.
		// A self-service change keeps the caller's own socket.
		h.revoke(r, target.ID, push.ReasonPasswordReset)
	}
	audit(r, auditlog.ActionUserPasswordChange, "userId", target.ID, "self", target.ID == caller.ID)
	httpx.WriteNoContent(w)
}

// loadTarget reads the account named by the URL and checks the caller may act
// on it.
func (h *User) loadTarget(r *http.Request) (*domain.User, error) {
	caller := middleware.MustUser(r.Context())

	id, err := int64Param(r, "id", httpx.ErrUserNotFound)
	if err != nil {
		return nil, err
	}
	if id != caller.ID && !caller.Admin {
		// Not 404: an authenticated user learning that account ids exist is
		// not a disclosure, and a distinct code is diagnosable.
		return nil, httpx.NewError(httpx.ErrForbidden, "Administrator access required")
	}

	user, err := h.Users.ByID(r.Context(), id)
	if err != nil {
		return nil, userError(err)
	}
	return user, nil
}

func (h *User) refuseIfLastAdmin(ctx context.Context) error {
	n, err := h.Users.AdminCount(ctx)
	if err != nil {
		return err
	}
	if n <= 1 {
		return httpx.NewError(httpx.ErrValidationFailed,
			"The last administrator cannot be removed or demoted")
	}
	return nil
}

func userError(err error) error {
	switch {
	case errors.Is(err, postgres.ErrNotFound):
		return httpx.NewError(httpx.ErrUserNotFound, "No such user")
	case errors.Is(err, postgres.ErrConflict):
		return httpx.NewError(httpx.ErrUsernameTaken, "Username or email is taken")
	default:
		return err
	}
}
