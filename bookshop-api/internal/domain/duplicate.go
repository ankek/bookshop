package domain

import "time"

// DuplicateDismissal records that a pair of books was judged "not a duplicate".
// BookA is always the smaller ID (FR-003).
type DuplicateDismissal struct {
	BookA     int64
	BookB     int64
	LibraryID int64
	CreatedBy *int64
	CreatedAt time.Time
}

// NewDuplicateDismissal orders the pair so BookA < BookB.
func NewDuplicateDismissal(libraryID, a, b int64) DuplicateDismissal {
	if a > b {
		a, b = b, a
	}
	return DuplicateDismissal{BookA: a, BookB: b, LibraryID: libraryID}
}

// BookCopy is a hidden, non-deleted copy of a keeper book, with its files.
type BookCopy struct {
	Book        Book
	DuplicateOf int64
	HiddenAt    time.Time
}
