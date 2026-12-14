package push

import (
	"context"
	"log/slog"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// LibraryHealthEvents emits /queue/library-health when the watcher reports a
// health transition. Build returns the REST health resource for a library
// (handler.Library.HealthByID), so the pushed payload is the document
// GET /libraries/{id}/health serves. A nil receiver or nil Hub is a no-op.
type LibraryHealthEvents struct {
	Hub   *Hub
	Build func(ctx context.Context, libraryID int64) (any, error)
}

// Sink adapts the events to watcher.ManagerConfig.Sink. Delivery is
// best-effort: failures are logged and never block the watcher.
func (e *LibraryHealthEvents) Sink() watcher.LibraryHealthSink {
	return func(libraryID int64, _ watcher.LibraryHealth) {
		e.LibraryHealthChanged(context.Background(), libraryID)
	}
}

// LibraryHealthChanged rebuilds the library's health document and emits it on
// /queue/library-health. The duplicate mutations call it after commit so the
// duplicates block stays current. Best-effort; a nil receiver is a no-op.
func (e *LibraryHealthEvents) LibraryHealthChanged(ctx context.Context, libraryID int64) {
	if e == nil || e.Hub == nil || e.Build == nil {
		return
	}
	payload, err := e.Build(ctx, libraryID)
	if err != nil {
		slog.Debug("push library-health build failed", "libraryId", libraryID, "error", err)
		return
	}
	payload = withArchivesBlock(payload)
	if err := e.Hub.EmitLibrary(TopicLibraryHealth, libraryID, payload); err != nil {
		slog.Debug("push library-health failed", "libraryId", libraryID, "error", err)
	}
}

// withArchivesBlock is a safety net (the real builder already returns a non-nil list): it guarantees the always-present archives block carries an
// empty items array rather than null when the builder left it zero (A12).
func withArchivesBlock(payload any) any {
	switch h := payload.(type) {
	case dto.LibraryHealth:
		if h.Archives.Items == nil {
			h.Archives.Items = []dto.ArchiveHealthItem{}
		}
		return h
	case *dto.LibraryHealth:
		if h != nil && h.Archives.Items == nil {
			h.Archives.Items = []dto.ArchiveHealthItem{}
		}
	}
	return payload
}
