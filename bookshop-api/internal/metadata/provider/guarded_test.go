package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// fakeClock advances only when a caller sleeps on it.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
	block  bool // After never fires
}

func newFakeClock() *fakeClock { return &fakeClock{now: t0} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.sleeps = append(c.sleeps, d)
	if c.block {
		return ch
	}
	c.now = c.now.Add(d)
	ch <- c.now
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sleeps)
}

// fakeProvider answers with the configured functions.
type fakeProvider struct {
	id     string
	search func(ctx context.Context, q Query, limit int) ([]Candidate, error)
	fetch  func(ctx context.Context, id string) (Candidate, error)
	cover  func(ctx context.Context, c Candidate) (io.ReadCloser, error)
	calls  int
	mu     sync.Mutex
}

func (f *fakeProvider) ID() string { return f.id }

func (f *fakeProvider) count() {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
}

func (f *fakeProvider) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeProvider) Search(ctx context.Context, q Query, limit int) ([]Candidate, error) {
	f.count()
	if f.search == nil {
		return nil, nil
	}
	return f.search(ctx, q, limit)
}

func (f *fakeProvider) Fetch(ctx context.Context, id string) (Candidate, error) {
	f.count()
	if f.fetch == nil {
		return NewCandidate(f.id, id), nil
	}
	return f.fetch(ctx, id)
}

func (f *fakeProvider) FetchCover(ctx context.Context, c Candidate) (io.ReadCloser, error) {
	f.count()
	if f.cover == nil {
		return io.NopCloser(strings.NewReader("img")), nil
	}
	return f.cover(ctx, c)
}

func failing(err error) *fakeProvider {
	return &fakeProvider{id: GoogleBooks, fetch: func(context.Context, string) (Candidate, error) { return Candidate{}, err }}
}

type logBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func testLogger() (*slog.Logger, *logBuf) {
	b := &logBuf{}
	return slog.New(slog.NewTextHandler(b, nil)), b
}

func guard(p Provider, clk Clock, ratePerSec float64) (*Guarded, *logBuf) {
	log, buf := testLogger()
	return Guard(p, GuardOptions{Limits: NewLimits(ratePerSec), Clock: clk, Logger: log, Timeout: time.Second}), buf
}

func TestLimiterPacing(t *testing.T) {
	tests := []struct {
		rate  float64
		calls int
		want  []time.Duration
	}{
		{1, 3, []time.Duration{time.Second, time.Second}},
		{2, 3, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}},
		{0.1, 2, []time.Duration{10 * time.Second}},
		{10, 1, nil},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprint(tc.rate), func(t *testing.T) {
			clk := newFakeClock()
			g, _ := guard(&fakeProvider{id: OpenLibrary}, clk, tc.rate)
			for range tc.calls {
				if _, err := g.Fetch(context.Background(), "x"); err != nil {
					t.Fatal(err)
				}
			}
			if got := clk.Sleeps(); !slices.Equal(got, tc.want) {
				t.Fatalf("sleeps = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("an idle period refills the bucket", func(t *testing.T) {
		clk := newFakeClock()
		g, _ := guard(&fakeProvider{id: OpenLibrary}, clk, 1)
		_, _ = g.Fetch(context.Background(), "x")
		clk.Advance(5 * time.Second)
		_, _ = g.Fetch(context.Background(), "x")
		if got := clk.Sleeps(); len(got) != 0 {
			t.Fatalf("sleeps = %v, want none", got)
		}
	})

	t.Run("cancel while queued returns the caller's error and makes no call", func(t *testing.T) {
		clk := newFakeClock()
		clk.block = true
		p := &fakeProvider{id: OpenLibrary}
		g, _ := guard(p, clk, 1)
		_, _ = g.Fetch(context.Background(), "x") // takes the only token
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { _, err := g.Fetch(ctx, "x"); done <- err }()
		for len(clk.Sleeps()) == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if p.Calls() != 1 {
			t.Fatalf("calls = %d, want 1", p.Calls())
		}
		if s := g.Limits().Stats.Snapshot(clk.Now()); s.Requests24h != 1 || s.Failures24h != 0 {
			t.Fatalf("stats = %+v", s)
		}
	})

	t.Run("a zero rate refuses the reservation", func(t *testing.T) {
		clk := newFakeClock()
		log, _ := testLogger()
		lim := NewLimits(1)
		lim.Limiter.SetLimit(0)
		lim.Limiter.SetBurst(0)
		g := Guard(&fakeProvider{id: OpenLibrary}, GuardOptions{Limits: lim, Clock: clk, Logger: log})
		_, err := g.Fetch(context.Background(), "x")
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != CodeRateRefused || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
	})
}

type netErr struct{ timeout bool }

func (e netErr) Error() string   { return "dial tcp: connection refused key=secret-key q=dune" }
func (e netErr) Timeout() bool   { return e.timeout }
func (e netErr) Temporary() bool { return false }

func TestErrorMapping(t *testing.T) {
	urlErr := &url.Error{Op: "Get", URL: "https://www.googleapis.com/books/v1/volumes?q=dune&key=secret-key", Err: netErr{}}
	tests := []struct {
		name       string
		err        error
		wantKind   error
		wantCode   string
		wantStatus int
		wantOpen   bool // breaker opens on this single failure
		warn       bool
	}{
		{"429", &StatusError{Status: 429}, ErrUnavailable, CodeRateLimited, 429, true, true},
		{"500", &StatusError{Status: 500}, ErrUnavailable, CodeHTTPStatus, 500, false, true},
		{"503 wrapped", fmt.Errorf("volumes: %w", &StatusError{Status: 503}), ErrUnavailable, CodeHTTPStatus, 503, false, true},
		{"not found", ErrNotFound, ErrNotFound, CodeNotFound, 0, false, false},
		{"not found wrapped", fmt.Errorf("isbn: %w", ErrNotFound), ErrNotFound, CodeNotFound, 0, false, false},
		{"transport", urlErr, ErrUnavailable, CodeNetwork, 0, false, true},
		{"net timeout", &url.Error{Op: "Get", URL: "x", Err: netErr{timeout: true}}, ErrUnavailable, CodeTimeout, 0, false, true},
		{"deadline", fmt.Errorf("read: %w", context.DeadlineExceeded), ErrUnavailable, CodeTimeout, 0, false, true},
		{"malformed body", errors.New("json: cannot unmarshal q=dune"), ErrUnavailable, CodeBadResponse, 0, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeClock()
			g, logs := guard(failing(tc.err), clk, 10)
			_, err := g.Fetch(context.Background(), "vol1")
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("err = %T %v, want *Error", err, err)
			}
			if !errors.Is(err, tc.wantKind) || pe.Code != tc.wantCode || pe.Status != tc.wantStatus {
				t.Fatalf("err = %v (code %s status %d)", err, pe.Code, pe.Status)
			}
			if pe.Provider != GoogleBooks || pe.Op != "fetch" {
				t.Fatalf("provider/op = %s/%s", pe.Provider, pe.Op)
			}
			if st := g.Limits().Breaker.State(clk.Now()); (st == Open) != tc.wantOpen {
				t.Fatalf("breaker = %v, want open=%v", st, tc.wantOpen)
			}
			out := logs.String()
			if got := strings.Count(out, "level=WARN"); (got == 1) != tc.warn || got > 1 {
				t.Fatalf("WARN lines = %d, want warn=%v:\n%s", got, tc.warn, out)
			}
			for _, leak := range []string{"secret-key", "q=dune", "googleapis", "vol1"} {
				if strings.Contains(out, leak) || strings.Contains(err.Error(), leak) {
					t.Fatalf("%q leaked: log=%q err=%q", leak, out, err)
				}
			}
			if tc.warn && !strings.Contains(out, "provider="+GoogleBooks) || tc.warn && !strings.Contains(out, "err="+tc.wantCode) {
				t.Fatalf("log missing fields: %s", out)
			}
			s := g.Limits().Stats.Snapshot(clk.Now())
			if s.Requests24h != 1 || (s.Failures24h == 1) != tc.warn {
				t.Fatalf("stats = %+v", s)
			}
		})
	}
}

func TestBreakerThroughGuarded(t *testing.T) {
	clk := newFakeClock()
	p := failing(&StatusError{Status: 502})
	g, logs := guard(p, clk, 10)
	for range BreakerThreshold {
		_, _ = g.Fetch(context.Background(), "x")
	}
	if !strings.Contains(logs.String(), "circuit=OPEN") || !strings.Contains(logs.String(), "halfOpenAt=") {
		t.Fatalf("opening WARN lacks circuit fields:\n%s", logs)
	}
	_, err := g.Fetch(context.Background(), "x")
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeBreakerOpen || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want circuit_open", err)
	}
	if p.Calls() != BreakerThreshold {
		t.Fatalf("open breaker still called the provider: %d calls", p.Calls())
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != BreakerThreshold {
		t.Fatalf("WARN lines = %d, want %d (refusals are not logged)", n, BreakerThreshold)
	}

	// Half-open: the probe goes through and its success closes the circuit.
	clk.Advance(BreakerCooldown)
	p.fetch = nil
	if _, err := g.Fetch(context.Background(), "x"); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if st := g.Limits().Breaker.State(clk.Now()); st != Closed {
		t.Fatalf("after probe success: %v", st)
	}
}

func TestCallerCancelIsNotAProviderFailure(t *testing.T) {
	clk := newFakeClock()
	ctx, cancel := context.WithCancel(context.Background())
	p := &fakeProvider{id: OpenLibrary, fetch: func(c context.Context, _ string) (Candidate, error) {
		cancel()
		<-c.Done()
		return Candidate{}, c.Err()
	}}
	g, logs := guard(p, clk, 10)
	// Put the breaker in half-open so the cancelled call holds the probe.
	g.Limits().Breaker.Failure(clk.Now(), false, true)
	clk.Advance(BreakerCooldown)

	_, err := g.Fetch(ctx, "x")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if logs.String() != "" {
		t.Fatalf("cancel logged: %s", logs)
	}
	if s := g.Limits().Stats.Snapshot(clk.Now()); s.Requests24h != 0 {
		t.Fatalf("stats = %+v", s)
	}
	if !g.Limits().Breaker.Admits(clk.Now()) {
		t.Fatal("probe slot not released")
	}
}

func TestTimeoutApplies(t *testing.T) {
	clk := newFakeClock()
	p := &fakeProvider{id: OpenLibrary, fetch: func(c context.Context, _ string) (Candidate, error) {
		<-c.Done()
		return Candidate{}, c.Err()
	}}
	log, _ := testLogger()
	g := Guard(p, GuardOptions{Limits: NewLimits(10), Clock: clk, Logger: log, Timeout: 5 * time.Millisecond})
	_, err := g.Fetch(context.Background(), "x")
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeTimeout || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestSearchShapesCandidates(t *testing.T) {
	clk := newFakeClock()
	var gotLimit int
	p := &fakeProvider{id: OpenLibrary, search: func(_ context.Context, _ Query, limit int) ([]Candidate, error) {
		gotLimit = limit
		out := make([]Candidate, 8)
		for i := range out {
			out[i] = Candidate{ExternalID: fmt.Sprint(i), Values: metadata.Values{
				metadata.GroupTitle:       metadata.StrValue("T"),
				metadata.GroupDescription: metadata.NullValue(),
				metadata.GroupCategories:  metadata.ListValue(),
			}}
		}
		return out, nil
	}}
	g, _ := guard(p, clk, 10)
	cs, err := g.Search(context.Background(), Query{Title: "T"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if gotLimit != MaxCandidates || len(cs) != MaxCandidates {
		t.Fatalf("limit passed %d, got %d candidates", gotLimit, len(cs))
	}
	for _, c := range cs {
		if c.Provider != OpenLibrary || !c.Has(metadata.GroupTitle) || c.Has(metadata.GroupDescription) || c.Has(metadata.GroupCategories) {
			t.Fatalf("candidate not normalized: %+v", c)
		}
	}

	if _, err := g.Search(context.Background(), Query{}, 0); err != nil || gotLimit != 1 {
		t.Fatalf("limit 0 → %d, err %v", gotLimit, err)
	}

	p.search = func(context.Context, Query, int) ([]Candidate, error) { return nil, nil }
	cs, err = g.Search(context.Background(), Query{}, 3)
	if err != nil || cs == nil || len(cs) != 0 {
		t.Fatalf("no hits = %#v, %v; want empty non-nil", cs, err)
	}

	p.search = func(context.Context, Query, int) ([]Candidate, error) { return nil, &StatusError{Status: 500} }
	if cs, err := g.Search(context.Background(), Query{}, 3); cs != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failure = %v, %v", cs, err)
	}
}

func TestFetchNormalizes(t *testing.T) {
	p := &fakeProvider{id: GoogleBooks, fetch: func(_ context.Context, id string) (Candidate, error) {
		return Candidate{Provider: "spoofed", ExternalID: id}, nil
	}}
	g, _ := guard(p, newFakeClock(), 10)
	c, err := g.Fetch(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if c.Provider != GoogleBooks || c.ExternalID != "abc" || c.Values == nil {
		t.Fatalf("candidate = %+v", c)
	}
}

type trackedBody struct {
	io.Reader
	closed bool
}

func (b *trackedBody) Close() error { b.closed = true; return nil }

func TestFetchCoverKeepsTimeoutUntilClose(t *testing.T) {
	var callCtx context.Context
	body := &trackedBody{Reader: strings.NewReader("png")}
	p := &fakeProvider{id: OpenLibrary, cover: func(ctx context.Context, _ Candidate) (io.ReadCloser, error) {
		callCtx = ctx
		return body, nil
	}}
	g, _ := guard(p, newFakeClock(), 10)
	rc, err := g.FetchCover(context.Background(), Candidate{CoverURL: "https://covers.openlibrary.org/b/id/1-L.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	if callCtx.Err() != nil {
		t.Fatal("context cancelled before the body was read")
	}
	if b, _ := io.ReadAll(rc); string(b) != "png" {
		t.Fatalf("body = %q", b)
	}
	if err := rc.Close(); err != nil || !body.closed {
		t.Fatalf("close: %v closed=%v", err, body.closed)
	}
	_ = rc.Close() // idempotent cancel
	if callCtx.Err() == nil {
		t.Fatal("context not cancelled on Close")
	}

	p.cover = func(context.Context, Candidate) (io.ReadCloser, error) { return nil, ErrNotFound }
	if rc, err := g.FetchCover(context.Background(), Candidate{}); rc != nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("not found = %v, %v", rc, err)
	}
}

func TestGuardDefaults(t *testing.T) {
	g := Guard(&fakeProvider{id: "x"}, GuardOptions{})
	if g.ID() != "x" || g.timeout != DefaultTimeout || g.clock != SystemClock || g.log == nil || g.limits == nil {
		t.Fatalf("defaults not applied: %+v", g)
	}
	if _, err := g.Fetch(context.Background(), "1"); err != nil {
		t.Fatal(err)
	}
	if got := SystemClock.Now(); time.Since(got) > time.Minute {
		t.Fatal("system clock")
	}
	<-SystemClock.After(time.Microsecond)
}

func TestCandidateHelpers(t *testing.T) {
	c := NewCandidate(OpenLibrary, "OL1M")
	c.Set(metadata.GroupTitle, "  Dune ")
	c.Set(metadata.GroupSubtitle, "   ")
	c.SetList(metadata.GroupAuthors, []string{" Frank Herbert ", "", "  "})
	c.SetList(metadata.GroupCategories, []string{" ", ""})
	if got := c.Values[metadata.GroupTitle].Str; got != "Dune" {
		t.Fatalf("title = %q", got)
	}
	if c.Has(metadata.GroupSubtitle) || c.Has(metadata.GroupCategories) {
		t.Fatal("blank input must leave the group absent")
	}
	if got := c.Values[metadata.GroupAuthors].List; !slices.Equal(got, []string{"Frank Herbert"}) {
		t.Fatalf("authors = %q", got)
	}

	var z Candidate
	z.Set(metadata.GroupTitle, "x")
	var z2 Candidate
	z2.SetList(metadata.GroupAuthors, []string{"a"})
	var z3 Candidate
	z3.Normalize()
	if !z.Has(metadata.GroupTitle) || !z2.Has(metadata.GroupAuthors) || z3.Values == nil {
		t.Fatal("zero candidates must initialise Values")
	}
}

func TestCheckStatusAndErrorText(t *testing.T) {
	tests := []struct {
		status int
		want   error
	}{
		{200, nil}, {204, nil}, {404, ErrNotFound}, {410, ErrNotFound},
	}
	for _, tc := range tests {
		if got := CheckStatus(&http.Response{StatusCode: tc.status}); !errors.Is(got, tc.want) || (tc.want == nil) != (got == nil) {
			t.Errorf("%d → %v", tc.status, got)
		}
	}
	err := CheckStatus(&http.Response{StatusCode: 429})
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 429 || err.Error() != "http status 429" {
		t.Fatalf("429 → %v", err)
	}
	e := &Error{Provider: OpenLibrary, Op: "search", Code: CodeHTTPStatus, Status: 503, kind: ErrUnavailable}
	if e.Error() != "metadata provider openlibrary: search: http_error (status 503)" {
		t.Fatalf("Error() = %q", e.Error())
	}
	e = &Error{Provider: OpenLibrary, Op: "fetch", Code: CodeTimeout, kind: ErrUnavailable}
	if e.Error() != "metadata provider openlibrary: fetch: timeout" {
		t.Fatalf("Error() = %q", e.Error())
	}
}

func TestUserAgent(t *testing.T) {
	if UserAgent("") != DefaultUserAgent || !strings.HasPrefix(DefaultUserAgent, "BookShop/dev (+https://github.com/bookshop-app/bookshop; self-hosted)") {
		t.Fatalf("default UA = %q", DefaultUserAgent)
	}
	if got := UserAgent("1.4.0"); got != "BookShop/1.4.0 (+https://github.com/bookshop-app/bookshop; self-hosted)" {
		t.Fatalf("UA = %q", got)
	}
}

// fakeTB records helper failures instead of failing the real test.
type fakeTB struct {
	t    *testing.T
	mu   sync.Mutex
	errs []string
}

func (f *fakeTB) Helper() {}
func (f *fakeTB) Errorf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs = append(f.errs, fmt.Sprintf(format, args...))
}
func (f *fakeTB) Cleanup(fn func()) { f.t.Cleanup(fn) }
func (f *fakeTB) Errors() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.errs)
}

func TestHTTPClientAgainstReplayServer(t *testing.T) {
	srv := providertest.NewServer(t,
		providertest.Route{Path: "/isbn/9780441013593.json", Body: []byte(`{"title":"Dune"}`)},
		providertest.Route{Path: "/search.json", Query: map[string]string{"q": "dune"}, Status: 429, Header: map[string]string{"Retry-After": "1"}},
	)
	hc := NewHTTPClient(HTTPOptions{UserAgent: UserAgent("9.9.9"), DialContext: providertest.NoLiveDial(t)})
	tr := hc.Transport.(*uaTransport).base.(*http.Transport)
	if tr.Proxy == nil {
		t.Fatal("provider transport must honour HTTP(S)_PROXY")
	}

	resp, err := hc.Get(srv.URL + "/isbn/9780441013593.json")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if CheckStatus(resp) != nil || string(body) != `{"title":"Dune"}` || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("resp = %d %q", resp.StatusCode, body)
	}
	if resp.Request.Header.Get("User-Agent") != "" {
		t.Fatal("response must carry the caller's request, not the UA clone")
	}

	resp, err = hc.Get(srv.URL + "/search.json?q=dune&page=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if err := CheckStatus(resp); err == nil || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("429 route = %v", err)
	}

	reqs := srv.Requests()
	if len(reqs) != 2 || reqs[0].UserAgent != UserAgent("9.9.9") || reqs[1].URL.Query().Get("page") != "1" {
		t.Fatalf("requests = %+v", reqs)
	}

	def := NewHTTPClient(HTTPOptions{})
	if def.Timeout != DefaultTimeout || def.Transport.(*uaTransport).ua != DefaultUserAgent {
		t.Fatal("client defaults")
	}
}

func TestReplayServerHelpers(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "vol.json")
	if err := os.WriteFile(fixture, []byte(`{"id":"v1"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("fixture file, unmatched request and missing fixture", func(t *testing.T) {
		ftb := &fakeTB{t: t}
		srv := providertest.NewServer(ftb,
			providertest.Route{Path: "/v1", File: fixture},
			providertest.Route{Path: "/missing", File: filepath.Join(dir, "nope.json")},
			providertest.Route{Method: http.MethodPost, Path: "/p", Status: http.StatusCreated, Header: map[string]string{"Content-Type": "text/plain"}},
		)
		hc := &http.Client{Transport: srv.Transport(ftb)}
		resp, err := hc.Get(srv.URL + "/v1")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != `{"id":"v1"}` {
			t.Fatalf("fixture body = %q", b)
		}
		resp, err = hc.Post(srv.URL+"/p", "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated || resp.Header.Get("Content-Type") != "text/plain" {
			t.Fatalf("post = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		resp, err = hc.Get(srv.URL + "/other?q=1")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != providertest.StatusUnmatched {
			t.Fatalf("unmatched status = %d", resp.StatusCode)
		}
		errs := ftb.Errors()
		if len(errs) != 2 || !strings.Contains(errs[0], "nope.json") || !strings.Contains(errs[1], "unexpected request GET /other?q=1") {
			t.Fatalf("helper errors = %q", errs)
		}
	})

	t.Run("TLS server trusted through the guarded transport", func(t *testing.T) {
		srv := providertest.NewTLSServer(t, providertest.Route{Path: "/b/id/1-L.jpg", Body: []byte("jpg"), Header: map[string]string{"Content-Type": "image/jpeg"}})
		hc := NewHTTPClient(HTTPOptions{Base: srv.Transport(t)})
		resp, err := hc.Get(srv.URL + "/b/id/1-L.jpg")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.HasPrefix(srv.URL, "https://") {
			t.Fatalf("tls = %d %s", resp.StatusCode, srv.URL)
		}
	})
}

func TestNoLiveDial(t *testing.T) {
	loop := []string{"127.0.0.1:80", "[::1]:443", "localhost:8080", "LOCALHOST", "127.9.9.9", "[::ffff:127.0.0.1]:1"}
	live := []string{"openlibrary.org:443", "203.0.113.7:80", "[2001:db8::1]:443", "10.0.0.1:80", "localhost.example:80", ""}
	for _, a := range loop {
		if !providertest.IsLoopback(a) {
			t.Errorf("%q should be loopback", a)
		}
	}
	for _, a := range live {
		if providertest.IsLoopback(a) {
			t.Errorf("%q should not be loopback", a)
		}
	}

	ftb := &fakeTB{t: t}
	dial := providertest.NoLiveDial(ftb)
	if _, err := dial(context.Background(), "tcp", "203.0.113.7:443"); !errors.Is(err, providertest.ErrLiveDial) {
		t.Fatalf("live dial err = %v", err)
	}
	if errs := ftb.Errors(); len(errs) != 1 || !strings.Contains(errs[0], "203.0.113.7:443") {
		t.Fatalf("live dial did not fail the test: %q", errs)
	}

	// A live URL through the provider client is refused, never dialled.
	ftb2 := &fakeTB{t: t}
	hc := NewHTTPClient(HTTPOptions{DialContext: providertest.NoLiveDial(ftb2)})
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	if _, err := hc.Get("http://openlibrary.org/isbn/1.json"); err == nil {
		t.Fatal("live request succeeded")
	}
	if len(ftb2.Errors()) != 1 {
		t.Fatalf("errors = %q", ftb2.Errors())
	}

	// Loopback dials go through.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conn, err := dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestGuardDefaultTransport(t *testing.T) {
	prev := http.DefaultTransport
	ftb := &fakeTB{t: t}
	t.Run("guarded", func(t *testing.T) {
		ftb.t = t
		providertest.GuardDefaultTransport(ftb)
		if http.DefaultTransport == prev {
			t.Fatal("default transport not replaced")
		}
		if _, err := http.Get("http://203.0.113.9/"); err == nil {
			t.Fatal("live request succeeded")
		}
	})
	if http.DefaultTransport != prev {
		t.Fatal("default transport not restored")
	}
	if len(ftb.Errors()) != 1 {
		t.Fatalf("errors = %q", ftb.Errors())
	}
}

// failTransport returns an error that embeds the full request URL, the way
// some proxies and dialers do.
type failTransport struct{ timeout bool }

func (f failTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.timeout {
		return nil, fmt.Errorf("proxy %s: %w", r.URL, context.DeadlineExceeded)
	}
	return nil, fmt.Errorf("proxyconnect %s: %w", r.URL, netErr{})
}

func TestKeyTransport(t *testing.T) {
	const key = "AIza-secret-key"
	srv := providertest.NewServer(t, providertest.Route{Path: "/books/v1/volumes", Query: map[string]string{"q": "isbn:9780441013593", "key": key}})
	base := NewHTTPClient(HTTPOptions{Base: srv.Transport(t)})

	t.Run("key reaches the provider and nowhere else", func(t *testing.T) {
		hc := WithKey(base, GoogleBooksKeyParam, key)
		resp, err := hc.Get(srv.URL + "/books/v1/volumes?q=isbn:9780441013593")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if strings.Contains(resp.Request.URL.String(), key) {
			t.Fatalf("response request leaks the key: %s", resp.Request.URL)
		}
		if got := srv.Requests()[0].URL.Query().Get("key"); got != key {
			t.Fatalf("server saw key %q", got)
		}
	})

	t.Run("keyless leaves requests untouched", func(t *testing.T) {
		if WithKey(base, GoogleBooksKeyParam, "") != base {
			t.Fatal("empty key must return the same client")
		}
		kt := &KeyTransport{Base: srv.Transport(t), Param: GoogleBooksKeyParam}
		resp, err := (&http.Client{Transport: kt}).Get(srv.URL + "/books/v1/volumes?q=isbn:9780441013593&key=" + key)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	})

	tests := []struct {
		name        string
		timeout     bool
		wantTimeout bool
		wantCode    string
	}{
		{"transport error", false, false, CodeNetwork},
		{"deadline", true, true, CodeTimeout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hc := &http.Client{Transport: &KeyTransport{Base: failTransport{timeout: tc.timeout}, Param: GoogleBooksKeyParam, Key: key}}
			_, err := hc.Get("https://www.googleapis.com/books/v1/volumes?q=dune")
			if err == nil || strings.Contains(err.Error(), key) {
				t.Fatalf("err leaks or is nil: %v", err)
			}
			if !strings.Contains(err.Error(), "REDACTED") {
				t.Fatalf("err = %v, want the redaction marker", err)
			}
			for e := err; e != nil; e = errors.Unwrap(e) {
				if strings.Contains(e.Error(), key) {
					t.Fatalf("unwrapped error leaks the key: %v", e)
				}
			}
			if errors.Is(err, context.DeadlineExceeded) != tc.wantTimeout {
				t.Fatalf("deadline unwrap = %v", errors.Is(err, context.DeadlineExceeded))
			}
			if code, _ := classify(err); code != tc.wantCode {
				t.Fatalf("classify = %s, want %s", code, tc.wantCode)
			}
		})
	}

	t.Run("cancel and timeout flags survive redaction", func(t *testing.T) {
		re := redactError(fmt.Errorf("x %s: %w", key, context.Canceled), key)
		if !errors.Is(re, context.Canceled) || strings.Contains(re.Error(), key) {
			t.Fatalf("redacted = %v", re)
		}
		re = redactError(netErr{timeout: true}, "secret-key")
		var te interface{ Timeout() bool }
		if !errors.As(re, &te) || !te.Timeout() || strings.Contains(re.Error(), "secret-key") {
			t.Fatalf("redacted = %v", re)
		}
	})

	t.Run("nil base uses the default transport", func(t *testing.T) {
		ftb := &fakeTB{t: t}
		providertest.GuardDefaultTransport(ftb)
		kt := &KeyTransport{Param: GoogleBooksKeyParam, Key: key}
		resp, err := (&http.Client{Transport: kt}).Get(srv.URL + "/books/v1/volumes?q=isbn:9780441013593")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		kt.Key = ""
		resp, err = (&http.Client{Transport: kt}).Get(srv.URL + "/books/v1/volumes?q=isbn:9780441013593&key=" + key)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	})
}

func TestRedactURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://www.googleapis.com/books/v1/volumes?q=dune&key=AIza", "https://www.googleapis.com/books/v1/volumes?key=REDACTED&q=dune"},
		{"https://www.googleapis.com/books/v1/volumes?q=dune", "https://www.googleapis.com/books/v1/volumes?q=dune"},
		{"https://h/p?key=a&key=b", "https://h/p?key=REDACTED"},
		{"%zz?key=AIza", "%zz"},
		{"%zz", "%zz"},
	}
	for _, tc := range tests {
		if got := RedactURL(tc.in, GoogleBooksKeyParam); got != tc.want {
			t.Errorf("RedactURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClassify(t *testing.T) {
	tests := []struct {
		err  error
		code string
	}{
		{&StatusError{Status: 429}, CodeRateLimited},
		{&StatusError{Status: 418}, CodeHTTPStatus},
		{context.DeadlineExceeded, CodeTimeout},
		{&net.OpError{Op: "dial", Err: errors.New("refused")}, CodeNetwork},
		{&net.DNSError{Err: "no such host", IsTimeout: true}, CodeTimeout},
		{errors.New("eof"), CodeBadResponse},
	}
	for _, tc := range tests {
		if got, _ := classify(tc.err); got != tc.code {
			t.Errorf("classify(%v) = %s, want %s", tc.err, got, tc.code)
		}
	}
}

// --- Registry / Manager ---

type built struct {
	mu   sync.Mutex
	seen map[string]ProviderSettings
}

func (b *built) factory(id string) Factory {
	return func(s ProviderSettings, hc *http.Client) (Provider, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if hc == nil {
			return nil, errors.New("nil client")
		}
		b.seen[id] = s
		return &fakeProvider{id: id, fetch: func(context.Context, string) (Candidate, error) {
			return Candidate{}, &StatusError{Status: 429}
		}}, nil
	}
}

func newManager(t *testing.T, src SettingsSource, clk Clock) (*Manager, *built) {
	t.Helper()
	b := &built{seen: map[string]ProviderSettings{}}
	log, _ := testLogger()
	m := NewManager(ManagerOptions{
		Settings:  src,
		Factories: map[string]Factory{OpenLibrary: b.factory(OpenLibrary), GoogleBooks: b.factory(GoogleBooks), "zeta": b.factory("zeta")},
		HTTP:      HTTPOptions{DialContext: providertest.NoLiveDial(t)},
		Clock:     clk,
		Logger:    log,
	})
	return m, b
}

func TestRegistryDefaults(t *testing.T) {
	clk := newFakeClock()
	m, b := newManager(t, nil, clk)
	reg, err := m.Registry(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.IDs(); !slices.Equal(got, []string{OpenLibrary, GoogleBooks, "zeta"}) {
		t.Fatalf("ids = %v", got)
	}
	var enabled []string
	for _, p := range reg.Enabled() {
		enabled = append(enabled, p.ID())
	}
	if !slices.Equal(enabled, []string{OpenLibrary, GoogleBooks}) {
		t.Fatalf("enabled = %v (an adapter without a default entry stays disabled)", enabled)
	}
	if b.seen[OpenLibrary].RateLimitPerSec != 1 || b.seen[GoogleBooks].RateLimitPerSec != 2 {
		t.Fatalf("default rates = %+v", b.seen)
	}
	if !reg.Known("zeta") || reg.Known("nope") {
		t.Fatal("Known")
	}
	if _, ok := reg.Get("zeta"); ok {
		t.Fatal("disabled provider returned by Get")
	}
	if p, ok := reg.Get(OpenLibrary); !ok || p.ID() != OpenLibrary {
		t.Fatal("Get openlibrary")
	}
	if m.HTTPClient() == nil {
		t.Fatal("shared client")
	}
	if _, ok := DefaultSettings().Lookup("nope"); ok {
		t.Fatal("Lookup unknown")
	}
}

func TestRegistrySnapshotAndSharedState(t *testing.T) {
	clk := newFakeClock()
	var mu sync.Mutex
	cur := Settings{Providers: []ProviderSettings{
		{ID: GoogleBooks, Enabled: true, RateLimitPerSec: 50, APIKey: "AIza-secret"},
		{ID: "unknown", Enabled: true, RateLimitPerSec: 1},
		{ID: OpenLibrary, Enabled: false, RateLimitPerSec: math.NaN()},
		{ID: GoogleBooks, Enabled: false}, // duplicate: first entry wins
	}}
	src := SettingsFunc(func(context.Context) (Settings, error) {
		mu.Lock()
		defer mu.Unlock()
		return cur, nil
	})
	m, b := newManager(t, src, clk)
	reg1, err := m.Registry(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := reg1.IDs(); !slices.Equal(got, []string{GoogleBooks, OpenLibrary, "zeta"}) {
		t.Fatalf("order = %v", got)
	}
	if b.seen[GoogleBooks].APIKey != "AIza-secret" || b.seen[GoogleBooks].RateLimitPerSec != MaxRatePerSec {
		t.Fatalf("factory got %+v", b.seen[GoogleBooks])
	}
	if b.seen[OpenLibrary].RateLimitPerSec != 1 {
		t.Fatalf("NaN rate not defaulted: %+v", b.seen[OpenLibrary])
	}
	for _, p := range reg1.Settings().Providers {
		if p.APIKey != "" {
			t.Fatal("registry snapshot keeps the API key")
		}
	}
	if _, ok := reg1.Get(OpenLibrary); ok {
		t.Fatal("disabled openlibrary returned")
	}

	// A 429 through reg1 opens the shared breaker.
	gb, _ := reg1.Get(GoogleBooks)
	if _, err := gb.Fetch(context.Background(), "v"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	until, ok := reg1.AllOpen(clk.Now())
	if !ok || !until.Equal(t0.Add(BreakerCooldown)) {
		t.Fatalf("AllOpen = %v %v", until, ok)
	}

	// New settings: the next registry sees them; reg1 keeps its snapshot.
	mu.Lock()
	cur = Settings{Providers: []ProviderSettings{
		{ID: OpenLibrary, Enabled: true, RateLimitPerSec: 0.01},
		{ID: GoogleBooks, Enabled: true, RateLimitPerSec: 3},
	}}
	mu.Unlock()
	reg2, err := m.Registry(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg1.Get(OpenLibrary); ok {
		t.Fatal("reg1 changed after a settings update")
	}
	if b.seen[OpenLibrary].RateLimitPerSec != MinRatePerSec {
		t.Fatalf("rate not clamped up: %v", b.seen[OpenLibrary].RateLimitPerSec)
	}
	gb2, _ := reg2.Get(GoogleBooks)
	if gb2.(*Guarded).Limits() != gb.(*Guarded).Limits() {
		t.Fatal("limits not shared across registries")
	}
	if got := gb2.(*Guarded).Limits().Limiter.Limit(); got != 3 {
		t.Fatalf("rate change not applied: %v", got)
	}
	if _, ok := reg2.AllOpen(clk.Now()); ok {
		t.Fatal("openlibrary is closed, so not all open")
	}

	st := reg2.Status()
	if len(st) != 3 || st[1].ID != GoogleBooks || st[1].Circuit != Open || st[1].Failures24h != 1 ||
		st[1].LastError != CodeRateLimited || !st[1].HalfOpenAt.Equal(t0.Add(BreakerCooldown)) || st[0].Circuit != Closed || st[2].Enabled {
		t.Fatalf("status = %+v", st)
	}
}

func TestRegistryErrorsAndEdgeCases(t *testing.T) {
	t.Run("settings source error", func(t *testing.T) {
		m, _ := newManager(t, SettingsFunc(func(context.Context) (Settings, error) { return Settings{}, errors.New("db down") }), nil)
		if _, err := m.Registry(context.Background()); err == nil || !strings.Contains(err.Error(), "db down") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("factory error", func(t *testing.T) {
		log, _ := testLogger()
		m := NewManager(ManagerOptions{Logger: log, Factories: map[string]Factory{
			OpenLibrary: func(ProviderSettings, *http.Client) (Provider, error) { return nil, errors.New("bad base url") },
		}})
		if _, err := m.Registry(context.Background()); err == nil || !strings.Contains(err.Error(), "openlibrary: bad base url") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no enabled provider is never all-open", func(t *testing.T) {
		m := NewManager(ManagerOptions{})
		reg, err := m.Registry(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := reg.AllOpen(time.Now()); ok || len(reg.IDs()) != 0 || len(reg.Enabled()) != 0 {
			t.Fatal("empty registry")
		}
	})
	t.Run("zero rate for an id without defaults falls back to 1", func(t *testing.T) {
		if got := sanitizeRate("zeta", 0, DefaultSettings()); got != 1 {
			t.Fatalf("rate = %v", got)
		}
	})
	t.Run("earliest half-open across providers", func(t *testing.T) {
		clk := newFakeClock()
		m, _ := newManager(t, nil, clk)
		reg, _ := m.Registry(context.Background())
		ol, _ := reg.Get(OpenLibrary)
		gb, _ := reg.Get(GoogleBooks)
		_, _ = gb.Fetch(context.Background(), "x")
		clk.Advance(time.Minute)
		_, _ = ol.Fetch(context.Background(), "x")
		if until, ok := reg.AllOpen(clk.Now()); !ok || !until.Equal(t0.Add(BreakerCooldown)) {
			t.Fatalf("AllOpen = %v %v", until, ok)
		}
	})
}
