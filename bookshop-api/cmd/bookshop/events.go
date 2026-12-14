package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/bookshop-app/bookshop/internal/scanner"
)

// autoEnrichTimeout bounds the ledger append made from a scan, so a slow
// database never stalls the scanner for long.
const autoEnrichTimeout = 10 * time.Second

// autoEnrichEvents decorates the scanner's Events (R-11): every call is
// forwarded to the push emitter, and BooksAdded additionally queues the new
// books for auto-enrichment, but only while the autoEnrichNewBooks setting is
// on (read per call). Off: nothing is queued and no provider is touched (NFR-03).
type autoEnrichEvents struct {
	scanner.Events
	// enabled reports the autoEnrichNewBooks setting; run.go passes
	// settings.Service.AutoEnrichNewBooks (A85).
	enabled func(ctx context.Context) bool
	// queue is enrich.Service.QueueAutoEnrich.
	queue func(ctx context.Context, ids []int64) error
}

var _ scanner.Events = (*autoEnrichEvents)(nil)

// BooksAdded forwards the push first, then queues the ids. A queue failure is
// logged and never reaches the scan.
func (e *autoEnrichEvents) BooksAdded(ctx context.Context, libraryID int64, bookIDs ...int64) {
	e.Events.BooksAdded(ctx, libraryID, bookIDs...)
	if len(bookIDs) == 0 || e.enabled == nil || e.queue == nil || !e.enabled(ctx) {
		return
	}
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoEnrichTimeout)
	defer cancel()
	if err := e.queue(qctx, bookIDs); err != nil {
		slog.Warn("queue auto-enrich", "library_id", libraryID, "books", len(bookIDs), "error", err)
	}
}
