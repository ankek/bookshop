package scanner

import (
	"context"
	"time"
)

// Events announces library changes to connected clients. It is a small
// interface so the scanner does not depend on the push package; *push.BookEvents
// implements it. All methods are best-effort and are called only after the
// corresponding database write has committed (each store call commits on its
// own).
type Events interface {
	BooksAdded(ctx context.Context, libraryID int64, bookIDs ...int64)
	BooksUpdated(ctx context.Context, libraryID int64, bookIDs ...int64)
	BooksRemoved(ctx context.Context, libraryID int64, bookIDs ...int64)
	CoverUpdated(ctx context.Context, libraryID, bookID int64, at time.Time)
}

// HealthEvents refreshes the library-health frame after a change that moves its
// counts. *push.LibraryHealthEvents implements it.
type HealthEvents interface {
	LibraryHealthChanged(ctx context.Context, libraryID int64)
}
