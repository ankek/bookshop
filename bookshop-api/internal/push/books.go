package push

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// BookLoader reads books for event payloads. The store's BookStore satisfies
// it; the events layer calls it with an admin identity because visibility is
// decided per recipient afterwards.
type BookLoader interface {
	ByID(ctx context.Context, user *domain.User, id int64) (*domain.Book, error)
}

// BookRenderer renders books as the JSON book resource for one recipient. It
// takes the recipient so per-user fields (readStatus) can be added later; the
// result is aligned index-for-index with books.
type BookRenderer interface {
	RenderBooks(ctx context.Context, recipient *domain.User, books []*domain.Book) ([]json.RawMessage, error)
}

// BookEvents emits book-add, book-update, books-remove and book-cover-update.
// Recipients are the connected users assigned the library, plus admins.
// Methods are best-effort (failures are logged) and must be called after the
// owning transaction committed (use inside tx.AfterCommit when a Tx exists).
// A nil *BookEvents is a no-op.
type BookEvents struct {
	Hub    *Hub
	Books  BookLoader
	Render BookRenderer
}

var adminReader = &domain.User{Admin: true}

// BooksAdded announces new (or restored) books.
func (e *BookEvents) BooksAdded(ctx context.Context, libraryID int64, ids ...int64) {
	e.books(ctx, TopicBookAdd, libraryID, ids)
}

// BooksUpdated announces changed books.
func (e *BookEvents) BooksUpdated(ctx context.Context, libraryID int64, ids ...int64) {
	e.books(ctx, TopicBookUpdate, libraryID, ids)
}

// BooksRemoved announces hidden or purged books. Delivered directly (not
// coalesced).
func (e *BookEvents) BooksRemoved(_ context.Context, libraryID int64, ids ...int64) {
	if e == nil || e.Hub == nil || len(ids) == 0 {
		return
	}
	// Purge queued add/update frames for these ids first, so nothing stale
	// (rendered while the book was still visible) is flushed after the remove.
	_ = e.Hub.EmitCoalesced(TopicBooksRemove, func(u *domain.User, co *Coalescer) bool {
		if u.CanAccessLibrary(libraryID) {
			co.DropBooks(ids...)
		}
		return false
	})
	if err := e.Hub.EmitLibrary(TopicBooksRemove, libraryID,
		BooksRemovePayload{BookIDs: ids, LibraryID: libraryID}); err != nil {
		slog.Debug("push books-remove failed", "error", err)
	}
}

// CoverUpdated announces a replaced cover. Delivered directly.
func (e *BookEvents) CoverUpdated(_ context.Context, libraryID, bookID int64, at time.Time) {
	if e == nil || e.Hub == nil {
		return
	}
	if err := e.Hub.EmitLibrary(TopicBookCoverUpdate, libraryID, BookCoverUpdatePayload{
		BookID:         bookID,
		CoverUpdatedAt: at.UTC().Format("2006-01-02T15:04:05.000Z"),
	}); err != nil {
		slog.Debug("push book-cover-update failed", "error", err)
	}
}

func (e *BookEvents) books(ctx context.Context, topic string, libraryID int64, ids []int64) {
	if e == nil || e.Hub == nil || e.Books == nil || e.Render == nil || len(ids) == 0 {
		return
	}
	loaded := make([]*domain.Book, 0, len(ids))
	for _, id := range ids {
		b, err := e.Books.ByID(ctx, adminReader, id)
		if err != nil {
			continue // vanished or hidden since: nothing to announce
		}
		loaded = append(loaded, b)
	}
	if err := e.sendBooks(ctx, topic, libraryID, loaded); err != nil {
		slog.Debug("push book event failed", "topic", topic, "error", err)
	}
}

// sendBooks queues the books on every authorized connection's coalescer
// (A72): ids merge within the 500 ms window and frames are capped at
// MaxBooksPerFrame by the coalescer itself. Rendering is per recipient.
func (e *BookEvents) sendBooks(ctx context.Context, topic string, libraryID int64, books []*domain.Book) error {
	if len(books) == 0 {
		return nil
	}
	return e.Hub.EmitCoalesced(topic, func(u *domain.User, co *Coalescer) bool {
		if !u.CanAccessLibrary(libraryID) {
			return false
		}
		raw, err := e.Render.RenderBooks(ctx, u, books)
		if err != nil || len(raw) != len(books) {
			return false
		}
		for i, b := range books {
			if co.AddBook(topic, b.ID, raw[i]) != nil {
				return false
			}
		}
		return true
	})
}
