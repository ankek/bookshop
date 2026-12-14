// Package settings serves the application settings with a short-lived cache.
//
// The public subset is read on every unauthenticated page load — the sign-in
// screen asks for it before it can render a title — so it must not become one
// database round trip per visitor. The Java app cached it in Caffeine
// (reverse-engineering.md §7); the Go port needs one entry with a TTL, not a
// cache library (reverse-engineering.md §11, Cache row).
package settings

import (
	"context"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

// DefaultTTL bounds how stale a cached snapshot may be.
//
// Short enough that an administrator saving a change sees it take effect on
// every replica within a minute, long enough that a burst of anonymous hits on
// the sign-in screen is served from memory. A single-process deployment does
// not wait for it at all: Update invalidates locally and the next read is
// fresh.
const DefaultTTL = 30 * time.Second

// Store is the persistence the service needs.
type Store interface {
	Load(ctx context.Context) (domain.Settings, error)
	Save(ctx context.Context, s domain.Settings) error
}

// Service reads and writes settings, caching the snapshot.
type Service struct {
	store Store
	ttl   time.Duration
	now   func() time.Time

	mu       sync.RWMutex
	cached   domain.Settings
	loadedAt time.Time
	valid    bool

	obsMu     sync.RWMutex
	observers []func(context.Context, domain.Settings)
}

// New builds a Service over store.
func New(store Store) *Service {
	return &Service{store: store, ttl: DefaultTTL, now: time.Now}
}

// Get returns the current settings, from cache when it is fresh.
//
// A load failure is returned rather than papered over with defaults: a caller
// that renders "BookShop" because the database is unreachable is reporting a
// healthy server that is not one. The one exception is deliberate and lives in
// the store — an individual unreadable *row* falls back to its default, since
// that degrades one field rather than the whole request.
func (s *Service) Get(ctx context.Context) (domain.Settings, error) {
	s.mu.RLock()
	if s.valid && s.now().Sub(s.loadedAt) < s.ttl {
		defer s.mu.RUnlock()
		return s.cached, nil
	}
	s.mu.RUnlock()

	loaded, err := s.store.Load(ctx)
	if err != nil {
		return domain.DefaultSettings(), err
	}

	s.mu.Lock()
	s.cached, s.loadedAt, s.valid = loaded, s.now(), true
	s.mu.Unlock()

	return loaded, nil
}

// Update persists a new snapshot and refreshes the cache.
//
// The cache is only advanced after the write succeeds. A failed save must
// leave readers seeing what is actually stored, not the value an
// administrator tried and failed to set.
func (s *Service) Update(ctx context.Context, in domain.Settings) error {
	if err := s.store.Save(ctx, in); err != nil {
		return err
	}

	s.mu.Lock()
	s.cached, s.loadedAt, s.valid = in, s.now(), true
	s.mu.Unlock()

	s.obsMu.RLock()
	obs := s.observers
	s.obsMu.RUnlock()
	for _, fn := range obs {
		fn(ctx, in)
	}
	return nil
}

// OnUpdate registers fn to be called with the saved snapshot after every
// successful Update. fn runs synchronously and must not block for long.
func (s *Service) OnUpdate(fn func(context.Context, domain.Settings)) {
	s.obsMu.Lock()
	s.observers = append(s.observers, fn)
	s.obsMu.Unlock()
}

// Invalidate drops the cached snapshot, forcing the next Get to read through.
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.valid = false
	s.mu.Unlock()
}

// Metadata returns the metadata block of the current (cached) snapshot.
// Cheap enough to call per request or per scanned book.
func (s *Service) Metadata(ctx context.Context) (domain.MetadataSettings, error) {
	st, err := s.Get(ctx)
	if err != nil {
		return domain.DefaultMetadataSettings(), err
	}
	return st.Metadata, nil
}

// AutoEnrichNewBooks reports metadata.autoEnrichNewBooks (FR-036, A85). A
// settings read failure is treated as off: auto-enrich is an optimisation and
// must never fail or block a scan.
func (s *Service) AutoEnrichNewBooks(ctx context.Context) bool {
	m, err := s.Metadata(ctx)
	return err == nil && m.AutoEnrichNewBooks
}

// ProviderSettings implements provider.SettingsSource over the stored block.
// It is the seam T052 wires into provider.ManagerOptions.Settings so the
// registry is rebuilt from administrator settings (enabled flag, rate limit,
// Google Books key). The key is carried to the adapter only; it is never
// logged or serialised.
func (s *Service) ProviderSettings(ctx context.Context) (provider.Settings, error) {
	m, err := s.Metadata(ctx)
	if err != nil {
		return provider.Settings{}, err
	}
	out := provider.Settings{Providers: make([]provider.ProviderSettings, len(m.Providers))}
	for i, p := range m.Providers {
		out.Providers[i] = provider.ProviderSettings{
			ID: p.ID, Enabled: p.Enabled, RateLimitPerSec: p.RateLimitPerSec, APIKey: p.APIKey,
		}
	}
	return out, nil
}

var _ provider.SettingsSource = (*Service)(nil)
