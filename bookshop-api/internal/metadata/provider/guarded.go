package provider

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/bookshop-app/bookshop/internal/safehttp"
)

// Politeness defaults (DEC-070, FR-023, NFR-02, A44).
const (
	DefaultTimeout = 8 * time.Second
	// DefaultUserAgent is the A40 identifying User-Agent for a dev build.
	DefaultUserAgent = safehttp.DefaultUserAgent
)

// UserAgent returns the A40 User-Agent for a build version ("" means dev).
func UserAgent(version string) string {
	if version == "" {
		return DefaultUserAgent
	}
	return "BookShop/" + version + " (+https://github.com/bookshop-app/bookshop; self-hosted)"
}

// Clock is the time seam for the limiter, breaker and stats.
type Clock interface {
	Now() time.Time
	// After behaves like time.After.
	After(d time.Duration) <-chan time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time                         { return time.Now() }
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// SystemClock is the real clock.
var SystemClock Clock = systemClock{}

// HTTPOptions configures NewHTTPClient.
type HTTPOptions struct {
	UserAgent string        // "" selects DefaultUserAgent
	Timeout   time.Duration // client backstop; 0 selects DefaultTimeout
	// DialContext replaces the transport dialer (tests pass
	// providertest.NoLiveDial). Ignored when Base is set.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// Base replaces the whole base transport (tests pass a replay server's
	// transport). The User-Agent layer still wraps it.
	Base http.RoundTripper
}

// NewHTTPClient builds the client adapters use: proxy from the environment
// (A24: provider calls honour HTTP(S)_PROXY, unlike cover-by-URL), the
// identifying User-Agent on every request, and a timeout backstop. Guarded
// applies the authoritative per-call timeout through the context.
func NewHTTPClient(opts HTTPOptions) *http.Client {
	if opts.UserAgent == "" {
		opts.UserAgent = DefaultUserAgent
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	base := opts.Base
	if base == nil {
		dial := opts.DialContext
		if dial == nil {
			dial = (&net.Dialer{Timeout: opts.Timeout, KeepAlive: 30 * time.Second}).DialContext
		}
		base = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dial,
			ForceAttemptHTTP2:     true,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   opts.Timeout,
			ResponseHeaderTimeout: opts.Timeout,
		}
	}
	return &http.Client{
		Transport: &uaTransport{base: base, ua: opts.UserAgent},
		Timeout:   opts.Timeout,
	}
}

type uaTransport struct {
	base http.RoundTripper
	ua   string
}

func (t *uaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.Header.Set("User-Agent", t.ua)
	resp, err := t.base.RoundTrip(out)
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

// Limits is the per-provider politeness state shared by every Guarded built
// for that provider id, so successive registries (A38 snapshots) and parallel
// runs draw from one token bucket and one breaker.
type Limits struct {
	Limiter *rate.Limiter
	Breaker *Breaker
	Stats   *Stats
}

// NewLimits returns fresh state at ratePerSec with a burst of one.
func NewLimits(ratePerSec float64) *Limits {
	return &Limits{
		Limiter: rate.NewLimiter(rate.Limit(ratePerSec), 1),
		Breaker: NewBreaker(0, 0),
		Stats:   &Stats{},
	}
}

// GuardOptions configures Guard.
type GuardOptions struct {
	Limits  *Limits       // nil: NewLimits(1)
	Timeout time.Duration // per-call; 0 selects DefaultTimeout
	Clock   Clock         // nil: SystemClock
	Logger  *slog.Logger  // nil: slog.Default()
}

// Guarded decorates a Provider with the politeness layer. Every error it
// returns is an *Error (unwrapping to ErrUnavailable or ErrNotFound) or the
// caller's own context error.
type Guarded struct {
	inner   Provider
	limits  *Limits
	timeout time.Duration
	clock   Clock
	log     *slog.Logger
}

var _ Provider = (*Guarded)(nil)

// Guard wraps p.
func Guard(p Provider, opts GuardOptions) *Guarded {
	if opts.Limits == nil {
		opts.Limits = NewLimits(1)
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.Clock == nil {
		opts.Clock = SystemClock
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Guarded{inner: p, limits: opts.Limits, timeout: opts.Timeout, clock: opts.Clock, log: opts.Logger}
}

// ID implements Provider.
func (g *Guarded) ID() string { return g.inner.ID() }

// Limits exposes the shared state (breaker half-open time, stats).
func (g *Guarded) Limits() *Limits { return g.limits }

// Search implements Provider. limit is clamped to 1..MaxCandidates and the
// result is truncated to it.
func (g *Guarded) Search(ctx context.Context, q Query, limit int) ([]Candidate, error) {
	limit = max(1, min(limit, MaxCandidates))
	var out []Candidate
	err := g.do(ctx, "search", func(ctx context.Context) error {
		cs, err := g.inner.Search(ctx, q, limit)
		if err != nil {
			return err
		}
		if len(cs) > limit {
			cs = cs[:limit]
		}
		for i := range cs {
			g.normalize(&cs[i])
		}
		out = cs
		return nil
	}, nil)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Candidate{}
	}
	return out, nil
}

// Fetch implements Provider.
func (g *Guarded) Fetch(ctx context.Context, externalID string) (Candidate, error) {
	var out Candidate
	err := g.do(ctx, "fetch", func(ctx context.Context) error {
		c, err := g.inner.Fetch(ctx, externalID)
		if err != nil {
			return err
		}
		g.normalize(&c)
		out = c
		return nil
	}, nil)
	if err != nil {
		return Candidate{}, err
	}
	return out, nil
}

// FetchCover implements Provider. The timeout covers reading the body: it is
// released when the caller closes the reader.
func (g *Guarded) FetchCover(ctx context.Context, c Candidate) (io.ReadCloser, error) {
	var out io.ReadCloser
	err := g.do(ctx, "cover", func(ctx context.Context) error {
		rc, err := g.inner.FetchCover(ctx, c)
		if err != nil {
			return err
		}
		out = rc
		return nil
	}, func(cancel context.CancelFunc) {
		out = &cancelOnClose{ReadCloser: out, cancel: cancel}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Guarded) normalize(c *Candidate) {
	c.Provider = g.inner.ID()
	c.Normalize()
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(c.cancel)
	return err
}

// do runs one guarded call. keep, when non-nil, takes ownership of the
// timeout's cancel func on success (FetchCover's body outlives the call).
func (g *Guarded) do(ctx context.Context, op string, call func(context.Context) error, keep func(context.CancelFunc)) error {
	id := g.inner.ID()
	b := g.limits.Breaker
	if !b.Admits(g.clock.Now()) {
		return &Error{Provider: id, Op: op, Code: CodeBreakerOpen, kind: ErrUnavailable}
	}
	// Do not hold the probe slot or a token while queueing on the limiter:
	// the breaker is re-checked after the wait, which may be long in a bulk
	// run.
	if err := g.wait(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Error{Provider: id, Op: op, Code: CodeRateRefused, kind: ErrUnavailable}
	}
	probe, ok := b.Allow(g.clock.Now())
	if !ok {
		return &Error{Provider: id, Op: op, Code: CodeBreakerOpen, kind: ErrUnavailable}
	}

	callCtx, cancel := context.WithTimeout(ctx, g.timeout)
	err := call(callCtx)
	now := g.clock.Now()

	if err == nil {
		b.Success()
		g.limits.Stats.Success(now)
		if keep != nil {
			keep(cancel)
		} else {
			cancel()
		}
		return nil
	}
	cancel()

	if ctx.Err() != nil {
		// The caller gave up; that says nothing about the provider.
		b.Release(probe)
		return ctx.Err()
	}
	if errors.Is(err, ErrNotFound) {
		b.Success()
		g.limits.Stats.Success(now)
		return &Error{Provider: id, Op: op, Code: CodeNotFound, kind: ErrNotFound}
	}

	code, status := classify(err)
	rateLimited := code == CodeRateLimited
	opened := b.Failure(now, probe, rateLimited)
	g.limits.Stats.Failure(now, code)
	attrs := []any{"provider", id, "op", op, "status", status, "err", code}
	if opened {
		attrs = append(attrs, "circuit", Open.String(), "halfOpenAt", b.HalfOpenAt().UTC().Format(time.RFC3339))
	}
	g.log.Warn("metadata provider call failed", attrs...)
	return &Error{Provider: id, Op: op, Code: code, Status: status, kind: ErrUnavailable}
}

// wait takes one token, sleeping on the clock seam for the reservation delay.
func (g *Guarded) wait(ctx context.Context) error {
	now := g.clock.Now()
	r := g.limits.Limiter.ReserveN(now, 1)
	if !r.OK() {
		return errors.New("limiter refused reservation")
	}
	d := r.DelayFrom(now)
	if d <= 0 {
		return nil
	}
	select {
	case <-g.clock.After(d):
		return nil
	case <-ctx.Done():
		r.CancelAt(g.clock.Now())
		return ctx.Err()
	}
}

// classify maps an adapter or transport error to a short code and the HTTP
// status (0 when there was no answer).
func classify(err error) (code string, status int) {
	var se *StatusError
	if errors.As(err, &se) {
		if se.Status == http.StatusTooManyRequests {
			return CodeRateLimited, se.Status
		}
		return CodeHTTPStatus, se.Status
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeTimeout, 0
	}
	var te interface{ Timeout() bool }
	if errors.As(err, &te) && te.Timeout() {
		return CodeTimeout, 0
	}
	var ne net.Error // *url.Error, *net.OpError, DNS errors
	if errors.As(err, &ne) {
		return CodeNetwork, 0
	}
	return CodeBadResponse, 0
}
