package provider

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Rate-limit bounds from the settings contract (0.1-10 req/s).
const (
	MinRatePerSec = 0.1
	MaxRatePerSec = 10.0
)

// ProviderSettings is one provider's entry of the settings `metadata` block.
type ProviderSettings struct {
	ID              string
	Enabled         bool
	RateLimitPerSec float64
	APIKey          string // Google Books only; never logged (A22)
}

// Settings is the provider part of a settings snapshot (A38).
type Settings struct {
	Providers []ProviderSettings // order is the display and fan-out order
}

// DefaultSettings are the shipped defaults: both providers enabled, Open
// Library 1 req/s, Google Books 2 req/s (A44), keyless.
func DefaultSettings() Settings {
	return Settings{Providers: []ProviderSettings{
		{ID: OpenLibrary, Enabled: true, RateLimitPerSec: 1},
		{ID: GoogleBooks, Enabled: true, RateLimitPerSec: 2},
	}}
}

// Lookup returns the entry for id.
func (s Settings) Lookup(id string) (ProviderSettings, bool) {
	for _, p := range s.Providers {
		if p.ID == id {
			return p, true
		}
	}
	return ProviderSettings{}, false
}

// SettingsSource yields the current provider settings. T052 backs it with
// internal/settings; until then DefaultSettingsSource is used.
type SettingsSource interface {
	ProviderSettings(ctx context.Context) (Settings, error)
}

// SettingsFunc adapts a function to SettingsSource.
type SettingsFunc func(ctx context.Context) (Settings, error)

// ProviderSettings implements SettingsSource.
func (f SettingsFunc) ProviderSettings(ctx context.Context) (Settings, error) { return f(ctx) }

// DefaultSettingsSource always yields DefaultSettings.
var DefaultSettingsSource SettingsSource = SettingsFunc(func(context.Context) (Settings, error) {
	return DefaultSettings(), nil
})

// Factory builds an adapter from its settings and the shared HTTP client. An
// adapter that takes an API key wraps the client with WithKey.
type Factory func(s ProviderSettings, hc *http.Client) (Provider, error)

// WithKey returns a copy of hc whose requests carry key in the query
// parameter param via KeyTransport. An empty key returns hc unchanged.
func WithKey(hc *http.Client, param, key string) *http.Client {
	if key == "" {
		return hc
	}
	cp := *hc
	cp.Transport = &KeyTransport{Base: hc.Transport, Param: param, Key: key}
	return &cp
}

// ManagerOptions configures NewManager.
type ManagerOptions struct {
	Settings  SettingsSource     // nil: DefaultSettingsSource
	Factories map[string]Factory // adapters by provider id
	HTTP      HTTPOptions        // shared client options
	Timeout   time.Duration      // per-call; 0 selects DefaultTimeout
	Clock     Clock              // nil: SystemClock
	Logger    *slog.Logger       // nil: slog.Default()
}

// Manager owns the process-wide politeness state (one token bucket, breaker
// and stats ring per provider id) and builds registries from settings
// snapshots. Breakers, stats and limiter tokens survive a settings change.
type Manager struct {
	settings  SettingsSource
	factories map[string]Factory
	hc        *http.Client
	timeout   time.Duration
	clock     Clock
	log       *slog.Logger

	mu     sync.Mutex
	limits map[string]*Limits
}

// NewManager builds a manager.
func NewManager(opts ManagerOptions) *Manager {
	if opts.Settings == nil {
		opts.Settings = DefaultSettingsSource
	}
	if opts.Clock == nil {
		opts.Clock = SystemClock
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HTTP.Timeout <= 0 {
		opts.HTTP.Timeout = opts.Timeout
	}
	return &Manager{
		settings:  opts.Settings,
		factories: opts.Factories,
		hc:        NewHTTPClient(opts.HTTP),
		timeout:   opts.Timeout,
		clock:     opts.Clock,
		log:       opts.Logger,
		limits:    map[string]*Limits{},
	}
}

// HTTPClient is the shared provider client (proxy, User-Agent).
func (m *Manager) HTTPClient() *http.Client { return m.hc }

// limitsFor returns the shared state for id at r requests per second,
// adjusting the token bucket when the rate changed.
func (m *Manager) limitsFor(id string, r float64) *Limits {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.limits[id]
	if !ok {
		l = NewLimits(r)
		m.limits[id] = l
	} else if l.Limiter.Limit() != rate.Limit(r) {
		l.Limiter.SetLimitAt(m.clock.Now(), rate.Limit(r))
	}
	return l
}

// effectiveSettings merges src over the defaults for every id that has a
// factory, in src order then default order. Entries without a factory are
// ignored; out-of-range rates are clamped, unusable ones fall back to the
// default.
func (m *Manager) effectiveSettings(src Settings) []ProviderSettings {
	def := DefaultSettings()
	var out []ProviderSettings
	seen := map[string]bool{}
	add := func(p ProviderSettings) {
		if _, ok := m.factories[p.ID]; !ok || seen[p.ID] {
			return
		}
		seen[p.ID] = true
		p.RateLimitPerSec = sanitizeRate(p.ID, p.RateLimitPerSec, def)
		out = append(out, p)
	}
	for _, p := range src.Providers {
		add(p)
	}
	for _, p := range def.Providers {
		add(p)
	}
	// Adapters registered with no default entry (tests, future providers)
	// stay disabled until settings name them.
	var rest []string
	for id := range m.factories {
		if !seen[id] {
			rest = append(rest, id)
		}
	}
	slices.Sort(rest)
	for _, id := range rest {
		add(ProviderSettings{ID: id})
	}
	return out
}

func sanitizeRate(id string, r float64, def Settings) float64 {
	if math.IsNaN(r) || r <= 0 {
		if d, ok := def.Lookup(id); ok {
			return d.RateLimitPerSec
		}
		return 1
	}
	return min(max(r, MinRatePerSec), MaxRatePerSec)
}

// Registry reads one settings snapshot and builds the guarded providers for
// it (A38: a run keeps the registry it started with; the next run sees new
// settings). Rate changes apply to the shared token bucket at once.
func (m *Manager) Registry(ctx context.Context) (*Registry, error) {
	src, err := m.settings.ProviderSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("provider settings: %w", err)
	}
	reg := &Registry{clock: m.clock, byID: map[string]*entry{}}
	for _, s := range m.effectiveSettings(src) {
		p, err := m.factories[s.ID](s, m.hc)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", s.ID, err)
		}
		g := Guard(p, GuardOptions{
			Limits:  m.limitsFor(s.ID, s.RateLimitPerSec),
			Timeout: m.timeout,
			Clock:   m.clock,
			Logger:  m.log,
		})
		s.APIKey = "" // the snapshot kept on the registry never holds the key
		e := &entry{settings: s, guarded: g}
		reg.order = append(reg.order, e)
		reg.byID[s.ID] = e
	}
	return reg, nil
}

type entry struct {
	settings ProviderSettings
	guarded  *Guarded
}

// Registry is an immutable set of guarded providers built from one settings
// snapshot. It is safe for concurrent use.
type Registry struct {
	clock Clock
	order []*entry
	byID  map[string]*entry
}

// IDs returns every known provider id, enabled or not, in settings order.
func (r *Registry) IDs() []string {
	out := make([]string, len(r.order))
	for i, e := range r.order {
		out[i] = e.settings.ID
	}
	return out
}

// Known reports whether id names a provider (PROVIDER_NOT_FOUND otherwise).
func (r *Registry) Known(id string) bool {
	_, ok := r.byID[id]
	return ok
}

// Get returns the guarded provider for id when it is known and enabled.
func (r *Registry) Get(id string) (Provider, bool) {
	e, ok := r.byID[id]
	if !ok || !e.settings.Enabled {
		return nil, false
	}
	return e.guarded, true
}

// Enabled returns the enabled guarded providers in settings order.
func (r *Registry) Enabled() []Provider {
	var out []Provider
	for _, e := range r.order {
		if e.settings.Enabled {
			out = append(out, e.guarded)
		}
	}
	return out
}

// Settings returns the snapshot this registry was built from, without keys.
func (r *Registry) Settings() Settings {
	s := Settings{Providers: make([]ProviderSettings, len(r.order))}
	for i, e := range r.order {
		s.Providers[i] = e.settings
	}
	return s
}

// AllOpen reports whether every enabled provider's breaker refuses calls at
// now and, if so, the earliest half-open time (A41). With no enabled provider
// it reports false.
func (r *Registry) AllOpen(now time.Time) (earliest time.Time, ok bool) {
	n := 0
	for _, e := range r.order {
		if !e.settings.Enabled {
			continue
		}
		n++
		b := e.guarded.limits.Breaker
		if b.State(now) != Open {
			return time.Time{}, false
		}
		if t := b.HalfOpenAt(); earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest, n > 0
}

// Status is one provider's health for GET /metadata/providers (T052).
type Status struct {
	ID         string
	Enabled    bool
	Circuit    BreakerState // T052 maps HALF_OPEN onto the wire's OPEN|CLOSED
	HalfOpenAt time.Time    // zero when closed
	StatsSnapshot
}

// Status returns every known provider's health in settings order.
func (r *Registry) Status() []Status {
	now := r.clock.Now()
	out := make([]Status, len(r.order))
	for i, e := range r.order {
		l := e.guarded.limits
		out[i] = Status{
			ID:            e.settings.ID,
			Enabled:       e.settings.Enabled,
			Circuit:       l.Breaker.State(now),
			HalfOpenAt:    l.Breaker.HalfOpenAt(),
			StatsSnapshot: l.Stats.Snapshot(now),
		}
	}
	return out
}
