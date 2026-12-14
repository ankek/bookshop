package enrich

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/safehttp"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

var (
	// ErrProviderNotFound: the provider id is unknown or disabled
	// (PROVIDER_NOT_FOUND).
	ErrProviderNotFound = errors.New("enrich: provider not found")
	// ErrCoverFetchFailed: the provider could not supply the cover (unknown
	// record, no cover, unavailable, refused host). Maps to COVER_FETCH_FAILED.
	ErrCoverFetchFailed = errors.New("enrich: provider cover fetch failed")
	// ErrCoverUnavailable: the service has no cover storage wired.
	ErrCoverUnavailable = errors.New("enrich: cover storage not configured")
)

// MaxCoverURLLen bounds the fetch-by-URL input.
const MaxCoverURLLen = 2048

// decodeSlots is the process-wide cover decode semaphore (A52): a valid
// 10,000 x 10,000 px image allocates ~400 MB while decoding, so at most two
// cover.Validate calls run at once; the rest wait on their request context.
var decodeSlots = make(chan struct{}, 2)

// CoverFiles stores cover bytes under DATA_DIR. *cover.Store satisfies it.
type CoverFiles interface {
	Put(bookID int64, data []byte) (cover.Info, error)
}

// CoverRecorder records a replaced cover row in the caller's transaction.
// *postgres.BookStore satisfies it.
type CoverRecorder interface {
	UpsertCoverTx(ctx context.Context, tx pgx.Tx, bookID int64, hash string, width, height int32) (time.Time, error)
}

// CoverFetcher fetches a remote image for fetch-by-URL. *safehttp.Client
// satisfies it; tests inject one built with a stub resolver and dialer.
type CoverFetcher interface {
	Fetch(ctx context.Context, rawURL string) ([]byte, error)
}

// CoverProviders yields the provider registry for the cover fetch by
// {provider, externalId}. *provider.Manager satisfies it.
type CoverProviders interface {
	Registry(ctx context.Context) (*provider.Registry, error)
}

// CoverEvents announces a replaced cover. *push.BookEvents satisfies it; the
// service looks for it on Service.Events.
type CoverEvents interface {
	CoverUpdated(ctx context.Context, libraryID, bookID int64, at time.Time)
}

// CoverTarget names the book a cover action applies to.
type CoverTarget struct {
	BookID    int64
	LibraryID int64 // for the push announcement
}

// CoverResult is the outcome of a cover action.
type CoverResult struct {
	CoverUpdatedAt time.Time
	// Source is the provenance written (MANUAL or PROVIDER:<id>).
	Source metadata.Provenance
	// Locked is the cover lock state after the action.
	Locked bool
}

var (
	defaultFetcherOnce sync.Once
	defaultFetcher     CoverFetcher
)

func (s *Service) fetcher() CoverFetcher {
	if s.Fetcher != nil {
		return s.Fetcher
	}
	defaultFetcherOnce.Do(func() { defaultFetcher = safehttp.NewClient(safehttp.Options{}) })
	return defaultFetcher
}

func (s *Service) recorder() CoverRecorder {
	if s.CoverRecords != nil {
		return s.CoverRecords
	}
	if r, ok := s.Store.(CoverRecorder); ok {
		return r
	}
	return nil
}

// validate runs cover.Validate on data under the decode semaphore.
func validateCover(ctx context.Context, data []byte) (cover.Validated, error) {
	select {
	case decodeSlots <- struct{}{}:
	case <-ctx.Done():
		return cover.Validated{}, ctx.Err()
	}
	defer func() { <-decodeSlots }()
	return cover.Validate(bytes.NewReader(data), cover.MaxBytes)
}

// readBounded reads at most cover.MaxBytes+1 bytes: the caller's slow client
// never holds a decode slot, and an oversize stream is stopped early.
func readBounded(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, cover.MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read cover: %w", err)
	}
	return data, nil
}

// UploadCover validates the image streamed from r and installs it as a MANUAL,
// locked cover.
func (s *Service) UploadCover(ctx context.Context, t CoverTarget, r io.Reader) (CoverResult, error) {
	if s.Covers == nil {
		return CoverResult{}, ErrCoverUnavailable
	}
	data, err := readBounded(r)
	if err != nil {
		return CoverResult{}, err
	}
	v, err := validateCover(ctx, data)
	if err != nil {
		return CoverResult{}, err
	}
	return s.setCover(ctx, t, metadata.Manual, lockSet, v.Data)
}

// FetchCoverURL fetches rawURL through the SSRF-guarded client and installs
// the image as a MANUAL, locked cover.
func (s *Service) FetchCoverURL(ctx context.Context, t CoverTarget, rawURL string) (CoverResult, error) {
	if s.Covers == nil {
		return CoverResult{}, ErrCoverUnavailable
	}
	body, err := s.fetcher().Fetch(ctx, rawURL)
	if err != nil {
		return CoverResult{}, err
	}
	v, err := validateCover(ctx, body)
	if err != nil {
		return CoverResult{}, err
	}
	return s.setCover(ctx, t, metadata.Manual, lockSet, v.Data)
}

// FetchProviderCover re-fetches the candidate's cover server-side through the
// provider adapter (its own host allowlist applies; no client URL is ever
// used) and installs it as PROVIDER:<id>. The cover lock is not set (A28); an
// existing lock is left as it was.
func (s *Service) FetchProviderCover(ctx context.Context, t CoverTarget, providerID, externalID string) (CoverResult, error) {
	if s.Covers == nil {
		return CoverResult{}, ErrCoverUnavailable
	}
	data, err := s.providerCoverImage(ctx, providerID, externalID)
	if err != nil {
		return CoverResult{}, err
	}
	return s.setCover(ctx, t, metadata.Provider(providerID), lockKeep, data)
}

// providerCoverImage re-fetches the record and its cover through the provider
// adapter and returns the validated image bytes.
func (s *Service) providerCoverImage(ctx context.Context, providerID, externalID string) ([]byte, error) {
	if s.Providers == nil {
		return nil, ErrProviderNotFound
	}
	reg, err := s.Providers.Registry(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: registry", ErrCoverFetchFailed)
	}
	p, ok := reg.Get(providerID)
	if !ok {
		return nil, ErrProviderNotFound
	}
	cand, err := p.Fetch(ctx, externalID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrCoverFetchFailed, err)
	}
	rc, err := p.FetchCover(ctx, cand)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrCoverFetchFailed, err)
	}
	data, err := readBounded(rc)
	_ = rc.Close()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: body", ErrCoverFetchFailed)
	}
	v, err := validateCover(ctx, data)
	if err != nil {
		return nil, err
	}
	return v.Data, nil
}

// GenerateCover renders the deterministic placeholder from the book's stored
// title and authors and installs it as a MANUAL, locked cover.
func (s *Service) GenerateCover(ctx context.Context, t CoverTarget) (CoverResult, error) {
	if s.Covers == nil {
		return CoverResult{}, ErrCoverUnavailable
	}
	return s.setCover(ctx, t, metadata.Manual, lockSet, nil)
}

type lockMode int

const (
	lockSet  lockMode = iota // lock the cover (manual actions)
	lockKeep                 // leave the lock as it is (provider apply, A28)
)

// setCover stores img (nil: generate from the stored title/authors) and
// records the cover, its provenance and lock in one transaction, announcing
// it after commit. The file is written after the book row is locked, so two
// concurrent replacements serialize.
func (s *Service) setCover(ctx context.Context, t CoverTarget, src metadata.Provenance, lm lockMode, img []byte) (CoverResult, error) {
	return s.setCoverIf(ctx, t, src, lm, img, nil)
}

// errCoverGuard: setCoverIf's guard refused the replacement (nothing written).
var errCoverGuard = errors.New("enrich: cover replacement refused by guard")

// setCoverIf is setCover with a precondition checked against the state read
// under the row lock; a false guard writes nothing and returns errCoverGuard.
func (s *Service) setCoverIf(ctx context.Context, t CoverTarget, src metadata.Provenance, lm lockMode, img []byte, guard func(metadata.State) bool) (CoverResult, error) {
	rec := s.recorder()
	if rec == nil {
		return CoverResult{}, ErrCoverUnavailable
	}
	var res CoverResult
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		st, err := s.Store.ReadMetadataState(ctx, tx.Tx, t.BookID)
		if errors.Is(err, postgres.ErrNotFound) {
			return ErrBookNotFound
		}
		if err != nil {
			return err
		}
		if guard != nil && !guard(st) {
			return errCoverGuard
		}

		data := img
		if data == nil {
			data = cover.Generate(st.Current[metadata.GroupTitle].Str,
				strings.Join(st.Current[metadata.GroupAuthors].List, ", "))
		}
		info, err := s.Covers.Put(t.BookID, data)
		if err != nil {
			return fmt.Errorf("store cover: %w", err)
		}
		at, err := rec.UpsertCoverTx(ctx, tx.Tx, t.BookID, info.Hash, info.Width, info.Height)
		if errors.Is(err, postgres.ErrNotFound) {
			return ErrBookNotFound
		}
		if err != nil {
			return err
		}

		locked := true
		if lm == lockKeep {
			locked = st.Locked[metadata.GroupCover]
		}
		patch := metadata.Patch{metadata.GroupCover: {
			Value: metadata.StrValue(at.UTC().Format(time.RFC3339Nano)), Source: src, Locked: locked,
		}}
		if err := s.Store.ApplyMetadataPatch(ctx, tx.Tx, t.BookID, patch, postgres.PatchOptions{}); err != nil {
			if errors.Is(err, postgres.ErrNotFound) {
				return ErrBookNotFound
			}
			return err
		}

		res = CoverResult{CoverUpdatedAt: at, Source: src, Locked: locked}
		if ce, ok := s.Events.(CoverEvents); ok && s.Events != nil {
			tx.AfterCommit(func() { ce.CoverUpdated(ctx, t.LibraryID, t.BookID, at) })
		}
		return nil
	})
	if err != nil {
		return CoverResult{}, err
	}
	return res, nil
}
