package handler

import (
	"errors"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// errArchiveEntry is the sentinel removeFiles returns for a book file that is
// an archive entry: nothing inside a zip is ever deleted (FR-038).
var errArchiveEntry = errors.New("book file is an archive entry")

// guardNoArchiveEntry scans ALL of the book's files and returns errArchiveEntry
// if any is an archive entry. It runs before any removal or audit so the
// refusal is all-or-nothing (R3).
func guardNoArchiveEntry(book *domain.Book) error {
	if book.HasArchiveEntry() {
		return errArchiveEntry
	}
	return nil
}
