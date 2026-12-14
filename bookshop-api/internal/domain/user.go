package domain

import "slices"

import "time"

// User is an account.
type User struct {
	ID           int64
	Username     string
	Email        *string
	PasswordHash string
	// Admin is a separate axis from Permissions: an administrator is not
	// restricted by the capability set.
	Admin       bool
	Permissions Permissions
	// LibraryIDs is the set of libraries assigned to this user. A user cannot
	// see, search, or address a book in a library they were not granted
	// (input.md §2B).
	LibraryIDs []int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// CanAccessLibrary reports whether the user may address the given library.
func (u *User) CanAccessLibrary(libraryID int64) bool {
	if u.Admin {
		return true
	}
	return slices.Contains(u.LibraryIDs, libraryID)
}

// Can reports whether the user holds a capability.
func (u *User) Can(p Permission) bool {
	if u.Admin {
		return true
	}
	return u.Permissions.Has(p)
}
