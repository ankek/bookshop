package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned on a unique-constraint violation.
var ErrConflict = errors.New("conflict")

// uniqueViolation is PostgreSQL's SQLSTATE for a unique-constraint breach.
const uniqueViolation = "23505"

// UserStore reads and writes accounts.
type UserStore struct{ pool *pgxpool.Pool }

// NewUserStore builds a UserStore.
func NewUserStore(pool *pgxpool.Pool) *UserStore { return &UserStore{pool: pool} }

const userColumns = `u.id, u.username, u.email, u.password_hash, u.admin, u.created_at, u.updated_at`

// Count returns the number of accounts, used to decide whether first-run setup
// has completed.
func (s *UserStore) Count(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

// ByUsername looks a user up for login.
//
// The comparison is case-insensitive because username is citext: a mixed-case
// login must succeed, as it did under MariaDB.
func (s *UserStore) ByUsername(ctx context.Context, username string) (*domain.User, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users u WHERE u.username = $1`, username)
	return s.scanUser(ctx, row)
}

// ByID looks a user up by id.
func (s *UserStore) ByID(ctx context.Context, id int64) (*domain.User, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users u WHERE u.id = $1`, id)
	return s.scanUser(ctx, row)
}

func (s *UserStore) scanUser(ctx context.Context, row pgx.Row) (*domain.User, error) {
	var u domain.User
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.Admin, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan user: %w", err)
	}

	if u.Permissions, err = s.permissions(ctx, u.ID); err != nil {
		return nil, err
	}
	if u.LibraryIDs, err = s.libraryIDs(ctx, u.ID); err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *UserStore) permissions(ctx context.Context, userID int64) (domain.Permissions, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT permission FROM user_permissions WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("read permissions: %w", err)
	}
	defer rows.Close()

	perms := domain.Permissions{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		perms[domain.Permission(p)] = true
	}
	return perms, rows.Err()
}

func (s *UserStore) libraryIDs(ctx context.Context, userID int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT library_id FROM user_libraries WHERE user_id = $1 ORDER BY library_id`, userID)
	if err != nil {
		return nil, fmt.Errorf("read library assignments: %w", err)
	}
	defer rows.Close()

	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// List returns a page of accounts.
func (s *UserStore) List(ctx context.Context, limit, offset int32) ([]*domain.User, int64, error) {
	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := s.pool.Query(ctx,
		`SELECT `+userColumns+` FROM users u ORDER BY u.id LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var ids []int64
	users := []*domain.User{}
	for rows.Next() {
		var u domain.User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash,
			&u.Admin, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, 0, err
		}
		users = append(users, &u)
		ids = append(ids, u.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	// Fill permissions and assignments per user rather than in the main query:
	// joining across two multi-valued associations multiplies rows and makes
	// the page count wrong.
	for _, u := range users {
		if u.Permissions, err = s.permissions(ctx, u.ID); err != nil {
			return nil, 0, err
		}
		if u.LibraryIDs, err = s.libraryIDs(ctx, u.ID); err != nil {
			return nil, 0, err
		}
	}
	return users, total, nil
}

// CreateParams describes a new account.
type CreateParams struct {
	Username     string
	Email        *string
	PasswordHash string
	Admin        bool
	Permissions  []domain.Permission
	LibraryIDs   []int64
}

// Create inserts an account with its permissions and library assignments in
// one transaction.
func (s *UserStore) Create(ctx context.Context, p CreateParams) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var id int64
	err = tx.QueryRow(ctx,
		`INSERT INTO users (username, email, password_hash, admin)
		 VALUES ($1, $2, $3, $4) RETURNING id`,
		p.Username, p.Email, p.PasswordHash, p.Admin).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return 0, ErrConflict
		}
		return 0, fmt.Errorf("insert user: %w", err)
	}

	if err := replacePermissions(ctx, tx, id, p.Permissions); err != nil {
		return 0, err
	}
	if err := replaceLibraries(ctx, tx, id, p.LibraryIDs); err != nil {
		return 0, err
	}

	return id, tx.Commit(ctx)
}

// SetPassword replaces a stored password hash.
func (s *UserStore) SetPassword(ctx context.Context, userID int64, hash string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`, userID, hash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func replacePermissions(ctx context.Context, tx pgx.Tx, userID int64, perms []domain.Permission) error {
	if _, err := tx.Exec(ctx, `DELETE FROM user_permissions WHERE user_id = $1`, userID); err != nil {
		return err
	}
	for _, p := range perms {
		if domain.LegacyPermission(p) {
			// Retired capability: dropped, so the next save removes any
			// legacy row instead of failing the whole update.
			continue
		}
		if !domain.ValidPermission(p) {
			return fmt.Errorf("%w: unknown permission %q", ErrConflict, p)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO user_permissions (user_id, permission) VALUES ($1, $2)`,
			userID, string(p)); err != nil {
			return err
		}
	}
	return nil
}

func replaceLibraries(ctx context.Context, tx pgx.Tx, userID int64, libraryIDs []int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM user_libraries WHERE user_id = $1`, userID); err != nil {
		return err
	}
	for _, id := range libraryIDs {
		if _, err := tx.Exec(ctx,
			`INSERT INTO user_libraries (user_id, library_id) VALUES ($1, $2)`,
			userID, id); err != nil {
			return err
		}
	}
	return nil
}

// UpdateParams edits an account. A nil field is left unchanged.
type UpdateParams struct {
	Email       *string
	EmailSet    bool
	Admin       *bool
	Permissions []domain.Permission
	// PermissionsSet distinguishes "grant nothing" from "leave alone": both
	// arrive as an empty slice, and treating them the same would silently
	// revoke every capability on any edit that only changed an email.
	PermissionsSet bool
	LibraryIDs     []int64
	LibrariesSet   bool
}

// Update edits an account and its assignments in one transaction.
func (s *UserStore) Update(ctx context.Context, id int64, p UpdateParams) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx,
		`UPDATE users
		    SET email = CASE WHEN $2 THEN $3 ELSE email END,
		        admin = coalesce($4, admin),
		        updated_at = now()
		  WHERE id = $1`, id, p.EmailSet, p.Email, p.Admin)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return ErrConflict
		}
		return fmt.Errorf("update user: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	if p.PermissionsSet {
		if err := replacePermissions(ctx, tx, id, p.Permissions); err != nil {
			return err
		}
	}
	if p.LibrariesSet {
		if err := replaceLibraries(ctx, tx, id, p.LibraryIDs); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Delete removes an account. Permissions, assignments, and refresh tokens
// cascade, so the deleted user's sessions stop working immediately.
func (s *UserStore) Delete(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AdminCount returns how many administrators exist.
//
// Used to refuse the edit or deletion that would leave the installation with
// no administrator — an unrecoverable state short of editing the database by
// hand.
func (s *UserStore) AdminCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE admin`).Scan(&n)
	return n, err
}
