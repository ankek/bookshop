// Package enrich holds the metadata write services: the single-book edit
// (this file and edit.go), and later the refresh and proposal workers. It
// composes the pure engine in internal/metadata with the Postgres store and
// owns the transaction boundary and the post-commit announcements.
package enrich

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Store is the metadata storage the services use. *postgres.BookStore
// satisfies it.
type Store interface {
	ReadMetadataState(ctx context.Context, tx pgx.Tx, bookID int64) (metadata.State, error)
	ApplyMetadataPatch(ctx context.Context, tx pgx.Tx, bookID int64, p metadata.Patch, opts postgres.PatchOptions) error
	SetMetadataLocks(ctx context.Context, tx pgx.Tx, bookID int64, locks map[metadata.Group]bool) error
}

// Transactor runs a unit of work in one database transaction with
// post-commit hooks. *postgres.DB satisfies it.
type Transactor interface {
	WithTx(ctx context.Context, fn func(postgres.Tx) error) error
}

// BookEvents announces committed book changes to push clients.
// *push.BookEvents satisfies it.
type BookEvents interface {
	BooksUpdated(ctx context.Context, libraryID int64, ids ...int64)
}

// Service is the metadata write service.
type Service struct {
	DB    Transactor
	Store Store
	// Events is optional; nil disables the /queue/book-update announcement.
	Events BookEvents

	// Cover support (cover.go). Covers is required for the cover actions.
	Covers CoverFiles
	// CoverRecords defaults to Store when it implements CoverRecorder.
	CoverRecords CoverRecorder
	// Fetcher is the SSRF-guarded fetch-by-URL client; nil builds
	// safehttp.NewClient with the production resolver and dialer.
	Fetcher CoverFetcher
	// Providers yields the provider registry for candidates, candidate apply and
	// the cover fetch by {provider, externalId}. Nil behaves as a registry with
	// no providers: candidates are empty and every named provider is not found.
	Providers CoverProviders

	// Bulk refresh and proposals (refresh.go, proposals.go). Queue and Ledger
	// are required by StartRefresh; Ledger and Proposals by ProcessItem;
	// Proposals by ApplyProposals and RejectProposals.
	Queue     RefreshQueue
	Ledger    RefreshLedgerStore
	Proposals ProposalRepo

	// AutoQueue enqueues METADATA_AUTO_ENRICH (QueueAutoEnrich, FR-036).
	AutoQueue AutoEnrichQueue
}
