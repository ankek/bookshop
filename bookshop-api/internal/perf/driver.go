// Package perf is the load driver behind the NFR-05 measurement: GET /books
// p95 on an idle server and while a full library scan is running, at
// 50,000 books / 100,000 files (spec NFR-05, SC-5).
//
// It is a library so a test can drive it against a stub and a small main (or a
// nightly job) can drive it against a real server seeded by cmd/perf-seed.
package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// NFR-05 targets.
const (
	IdleP95Target     = 500 * time.Millisecond
	DuringScanP95Goal = time.Second
)

// Config configures a load run.
type Config struct {
	// BaseURL is the server origin, e.g. http://localhost:8080.
	BaseURL string
	// Token is a Bearer access token (see Login).
	Token string
	// Requests is the number of GET /books calls in an idle run.
	Requests int
	// Concurrency is the number of parallel clients.
	Concurrency int
	// PageSize is the `size` query parameter.
	PageSize int
	// MaxPage bounds the rotating `page` parameter (0 = first page only).
	MaxPage int
	// Sorts is the rotating `sort` parameter; empty means the server default.
	Sorts []string
	// PollInterval is how often the task is polled during a scan.
	PollInterval time.Duration
	// ScanTimeout bounds the during-scan measurement.
	ScanTimeout time.Duration
	// Client is the HTTP client; nil uses a default with a 30 s timeout.
	Client *http.Client
}

func (c *Config) withDefaults() Config {
	out := *c
	if out.Requests <= 0 {
		out.Requests = 500
	}
	if out.Concurrency <= 0 {
		out.Concurrency = 8
	}
	if out.PageSize <= 0 {
		out.PageSize = 50
	}
	if len(out.Sorts) == 0 {
		out.Sorts = []string{"", "title,asc", "addedAt,desc", "seriesName,asc"}
	}
	if out.PollInterval <= 0 {
		out.PollInterval = time.Second
	}
	if out.ScanTimeout <= 0 {
		out.ScanTimeout = 30 * time.Minute
	}
	if out.Client == nil {
		out.Client = &http.Client{Timeout: 30 * time.Second}
	}
	return out
}

// Stats summarizes a set of request latencies.
type Stats struct {
	Count    int
	Errors   int
	Min      time.Duration
	Mean     time.Duration
	P50      time.Duration
	P95      time.Duration
	P99      time.Duration
	Max      time.Duration
	Duration time.Duration
}

// Percentile returns the p-th percentile (0..100) of an ascending-sorted
// slice using the nearest-rank method, so p95 of 100 samples is the 95th.
func Percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	rank := min(max(int(p/100*float64(len(sorted))+0.999999999), 1), len(sorted))
	return sorted[rank-1]
}

// Summarize computes Stats from raw latencies and an error count. The input is
// not modified.
func Summarize(latencies []time.Duration, errs int, elapsed time.Duration) Stats {
	s := Stats{Count: len(latencies), Errors: errs, Duration: elapsed}
	if len(latencies) == 0 {
		return s
	}
	sorted := append([]time.Duration(nil), latencies...)
	slices.Sort(sorted)

	var total time.Duration
	for _, d := range sorted {
		total += d
	}
	s.Min = sorted[0]
	s.Max = sorted[len(sorted)-1]
	s.Mean = total / time.Duration(len(sorted))
	s.P50 = Percentile(sorted, 50)
	s.P95 = Percentile(sorted, 95)
	s.P99 = Percentile(sorted, 99)
	return s
}

// Result is the outcome of a full measurement.
type Result struct {
	Idle *Stats
	// DuringScan is nil when the scan phase was not run.
	DuringScan *Stats
	// ScanTaskID and ScanStatus describe the scan the second phase ran under.
	ScanTaskID string
	ScanStatus string
	ScanTime   time.Duration
}

// Passed reports whether every measured phase met its NFR-05 target and no
// request failed.
func (r Result) Passed() bool {
	if r.Idle != nil && (r.Idle.Errors > 0 || r.Idle.P95 >= IdleP95Target) {
		return false
	}
	if r.DuringScan != nil && (r.DuringScan.Errors > 0 || r.DuringScan.P95 >= DuringScanP95Goal) {
		return false
	}
	return true
}

// Login exchanges credentials for an access token via POST /api/v1/auth/login.
func Login(ctx context.Context, client *http.Client, baseURL, username, password string) (string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		baseURL+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("login: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("login: unexpected status %d", resp.StatusCode)
	}
	var tr struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return "", fmt.Errorf("login: decode: %w", err)
	}
	if tr.AccessToken == "" {
		return "", errors.New("login: empty access token")
	}
	return tr.AccessToken, nil
}

// booksURL builds the n-th request URL, rotating page and sort so the run is
// not one cached query repeated.
func (c *Config) booksURL(n int) string {
	q := url.Values{}
	q.Set("size", strconv.Itoa(c.PageSize))
	if c.MaxPage > 0 {
		q.Set("page", strconv.Itoa((n*7)%(c.MaxPage+1)))
	}
	if s := c.Sorts[n%len(c.Sorts)]; s != "" {
		q.Set("sort", s)
	}
	return c.BaseURL + "/api/v1/books?" + q.Encode()
}

func (c *Config) get(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	return c.Client.Do(req)
}

// timedBooks issues one GET /books and returns its latency. The body is
// drained so the latency covers the whole response, as a browser would see it.
func (c *Config) timedBooks(ctx context.Context, n int) (time.Duration, error) {
	start := time.Now()
	resp, err := c.get(ctx, c.booksURL(n))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, copyErr := io.Copy(io.Discard, resp.Body)
	d := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		return d, fmt.Errorf("GET /books: status %d", resp.StatusCode)
	}
	return d, copyErr
}

// collector gathers latencies from concurrent workers.
type collector struct {
	mu   sync.Mutex
	lats []time.Duration
	errs int
}

func (c *collector) add(d time.Duration, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.errs++
		return
	}
	c.lats = append(c.lats, d)
}

// RunIdle issues cfg.Requests GET /books calls across cfg.Concurrency workers.
func RunIdle(ctx context.Context, cfg Config) (Stats, error) {
	cfg = cfg.withDefaults()
	var (
		col  collector
		next atomic.Int64
		wg   sync.WaitGroup
	)
	start := time.Now()
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Go(func() {
			for ctx.Err() == nil {
				n := int(next.Add(1)) - 1
				if n >= cfg.Requests {
					return
				}
				d, err := cfg.timedBooks(ctx, n)
				col.add(d, err)
			}
		})
	}
	wg.Wait()
	st := Summarize(col.lats, col.errs, time.Since(start))
	return st, ctx.Err()
}

// Task is the subset of the task resource the driver needs.
type Task struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func terminal(status string) bool {
	switch status {
	case "COMPLETED", "FAILED", "CANCELLED":
		return true
	}
	return false
}

func (c *Config) startScan(ctx context.Context, libraryID int64) (Task, error) {
	var t Task
	u := fmt.Sprintf("%s/api/v1/libraries/%d/scan", c.BaseURL, libraryID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return t, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return t, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return t, fmt.Errorf("start scan: status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return t, fmt.Errorf("start scan: decode: %w", err)
	}
	return t, nil
}

func (c *Config) taskStatus(ctx context.Context, id string) (string, error) {
	resp, err := c.get(ctx, c.BaseURL+"/api/v1/tasks/"+url.PathEscape(id))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("get task: status %d", resp.StatusCode)
	}
	var t Task
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return "", fmt.Errorf("get task: decode: %w", err)
	}
	return t.Status, nil
}

// RunDuringScan starts a scan of libraryID, then hammers GET /books with
// cfg.Concurrency workers until the task reaches a terminal state (polled via
// /api/v1/tasks/{id}) or cfg.ScanTimeout elapses.
func RunDuringScan(ctx context.Context, cfg Config, libraryID int64) (Stats, Task, error) {
	cfg = cfg.withDefaults()

	task, err := cfg.startScan(ctx, libraryID)
	if err != nil {
		return Stats{}, task, err
	}

	runCtx, cancel := context.WithTimeout(ctx, cfg.ScanTimeout)
	defer cancel()

	var (
		col  collector
		next atomic.Int64
		wg   sync.WaitGroup
	)
	start := time.Now()
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Go(func() {
			for runCtx.Err() == nil {
				n := int(next.Add(1)) - 1
				d, err := cfg.timedBooks(runCtx, n)
				if runCtx.Err() != nil {
					return // the in-flight call was cut short by the phase ending
				}
				col.add(d, err)
			}
		})
	}

	// Poll the task from the caller goroutine; stop the workers when it ends.
	var pollErr error
	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()
poll:
	for {
		select {
		case <-runCtx.Done():
			pollErr = runCtx.Err()
			break poll
		case <-ticker.C:
			status, err := cfg.taskStatus(runCtx, task.ID)
			if err != nil {
				if runCtx.Err() != nil {
					continue
				}
				// Task polling is itself a request under load: count it as
				// an error but keep polling.
				col.add(0, err)
				continue
			}
			task.Status = status
			if terminal(status) {
				break poll
			}
		}
	}
	cancel()
	wg.Wait()

	st := Summarize(col.lats, col.errs, time.Since(start))
	if pollErr != nil {
		if ctx.Err() != nil {
			return st, task, ctx.Err()
		}
		return st, task, fmt.Errorf("scan did not finish within %s", cfg.ScanTimeout)
	}
	return st, task, nil
}

// Measure runs the idle phase and, when libraryID > 0, the during-scan phase.
func Measure(ctx context.Context, cfg Config, libraryID int64) (Result, error) {
	var res Result

	idle, err := RunIdle(ctx, cfg)
	res.Idle = &idle
	if err != nil {
		return res, fmt.Errorf("idle phase: %w", err)
	}
	if libraryID <= 0 {
		return res, nil
	}

	begin := time.Now()
	scan, task, err := RunDuringScan(ctx, cfg, libraryID)
	res.DuringScan = &scan
	res.ScanTaskID = task.ID
	res.ScanStatus = task.Status
	res.ScanTime = time.Since(begin)
	if err != nil {
		return res, fmt.Errorf("scan phase: %w", err)
	}
	return res, nil
}

// Report writes a human-readable summary and the NFR-05 verdict.
func Report(w io.Writer, r Result) {
	line := func(name string, s *Stats, target time.Duration) {
		verdict := "PASS"
		if s.Errors > 0 || s.P95 >= target {
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "%-12s n=%d err=%d min=%s mean=%s p50=%s p95=%s p99=%s max=%s (target p95 < %s) %s\n",
			name, s.Count, s.Errors, s.Min, s.Mean, s.P50, s.P95, s.P99, s.Max, target, verdict)
	}
	if r.Idle != nil {
		line("GET /books", r.Idle, IdleP95Target)
	}
	if r.DuringScan != nil {
		line("during scan", r.DuringScan, DuringScanP95Goal)
		fmt.Fprintf(w, "scan task %s ended %s after %s\n", r.ScanTaskID, r.ScanStatus, r.ScanTime.Round(time.Millisecond))
	}
	if r.Passed() {
		fmt.Fprintln(w, "NFR-05: PASS")
	} else {
		fmt.Fprintln(w, "NFR-05: FAIL")
	}
}

// OPDSP95Target is the NFR-02 / SC-010 bound for an OPDS feed or search page.
const OPDSP95Target = 500 * time.Millisecond

// opdsMaxPage bounds the random feed offset: 1000 pages of 50 books covers the
// 50,000-book fixture.
const opdsMaxPage = 999

// opdsSearchTerms rotate through /opds/search so the run is not one cached query.
var opdsSearchTerms = []string{"the", "book", "a", "tale", "war", "love", "night", "history"}

// OPDSConfig configures an OPDS load run (D13, NFR-02, SC-010).
type OPDSConfig struct {
	// BaseURL is the server origin, e.g. http://localhost:8080.
	BaseURL string
	// Username is the account whose login authenticates the feeds.
	Username string
	// Password is that account's login password, sent as HTTP Basic (the
	// same credential POST /api/v1/auth/login takes).
	Password string
	// Requests is the number of calls per scenario.
	Requests int
	// Concurrency is the number of parallel clients.
	Concurrency int
	// Rand picks the feed pages; nil uses a time-seeded source.
	Rand *rand.Rand
	// Client is the HTTP client; nil uses a default with a 30 s timeout.
	Client *http.Client
}

func (c *OPDSConfig) withDefaults() OPDSConfig {
	out := *c
	if out.Requests <= 0 {
		out.Requests = 500
	}
	if out.Concurrency <= 0 {
		out.Concurrency = 8
	}
	if out.Rand == nil {
		out.Rand = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	if out.Client == nil {
		out.Client = &http.Client{Timeout: 30 * time.Second}
	}
	return out
}

// opdsBooksURL is the n-th feed request with a random page in 0..opdsMaxPage.
func opdsBooksURL(base string, page int) string {
	return base + "/opds/books?page=" + strconv.Itoa(page)
}

// opdsSearchURL is the n-th search request, rotating the query term.
func opdsSearchURL(base string, n int) string {
	q := url.Values{}
	q.Set("q", opdsSearchTerms[n%len(opdsSearchTerms)])
	return base + "/opds/search?" + q.Encode()
}

// runOPDSScenario issues cfg.Requests Basic-authenticated GETs of urlFor(n)
// across cfg.Concurrency workers and summarizes the latencies.
func runOPDSScenario(ctx context.Context, cfg OPDSConfig, urlFor func(n int) string) (Stats, error) {
	var (
		col  collector
		next atomic.Int64
		wg   sync.WaitGroup
	)
	start := time.Now()
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Go(func() {
			for ctx.Err() == nil {
				n := int(next.Add(1)) - 1
				if n >= cfg.Requests {
					return
				}
				d, err := cfg.timedGet(ctx, urlFor(n))
				col.add(d, err)
			}
		})
	}
	wg.Wait()
	return Summarize(col.lats, col.errs, time.Since(start)), ctx.Err()
}

func (c *OPDSConfig) timedGet(ctx context.Context, u string) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.SetBasicAuth(c.Username, c.Password)
	start := time.Now()
	resp, err := c.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, copyErr := io.Copy(io.Discard, resp.Body)
	d := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		return d, fmt.Errorf("GET %s: status %d", req.URL.Path, resp.StatusCode)
	}
	return d, copyErr
}

// OPDSResult is the outcome of an OPDS measurement.
type OPDSResult struct {
	Feed   Stats
	Search Stats
}

// Passed reports whether both scenarios met NFR-02 with no failed request.
func (r OPDSResult) Passed() bool {
	for _, s := range []Stats{r.Feed, r.Search} {
		if s.Errors > 0 || s.P95 >= OPDSP95Target {
			return false
		}
	}
	return true
}

// MeasureOPDS times GET /opds/books?page=<random 0..999> and GET
// /opds/search?q= with HTTP Basic, one scenario after the other.
func MeasureOPDS(ctx context.Context, cfg OPDSConfig) (OPDSResult, error) {
	cfg = cfg.withDefaults()
	pages := make([]int, cfg.Requests)
	for i := range pages {
		pages[i] = cfg.Rand.Intn(opdsMaxPage + 1)
	}

	var res OPDSResult
	var err error
	res.Feed, err = runOPDSScenario(ctx, cfg, func(n int) string {
		return opdsBooksURL(cfg.BaseURL, pages[n])
	})
	if err != nil {
		return res, fmt.Errorf("opds feed phase: %w", err)
	}
	res.Search, err = runOPDSScenario(ctx, cfg, func(n int) string {
		return opdsSearchURL(cfg.BaseURL, n)
	})
	if err != nil {
		return res, fmt.Errorf("opds search phase: %w", err)
	}
	return res, nil
}

// ReportOPDS writes a human-readable summary and the NFR-02 verdict.
func ReportOPDS(w io.Writer, r OPDSResult) {
	line := func(name string, s Stats) {
		verdict := "PASS"
		if s.Errors > 0 || s.P95 >= OPDSP95Target {
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "%-18s n=%d err=%d min=%s mean=%s p50=%s p95=%s p99=%s max=%s (target p95 < %s) %s\n",
			name, s.Count, s.Errors, s.Min, s.Mean, s.P50, s.P95, s.P99, s.Max, OPDSP95Target, verdict)
	}
	line("GET /opds/books", r.Feed)
	line("GET /opds/search", r.Search)
	if r.Passed() {
		fmt.Fprintln(w, "NFR-02: PASS")
	} else {
		fmt.Fprintln(w, "NFR-02: FAIL")
	}
}

// timedDo issues one Bearer-authenticated request with an optional JSON body
// and returns its latency. A non-2xx status is an error. The response body is
// drained and, when into is non-nil, decoded into it, so the latency covers
// the whole response.
func (c *Config) timedDo(ctx context.Context, method, u string, body any, into any) (time.Duration, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var readErr error
	if into != nil && resp.StatusCode/100 == 2 {
		readErr = json.NewDecoder(resp.Body).Decode(into)
	} else {
		_, readErr = io.Copy(io.Discard, resp.Body)
	}
	d := time.Since(start)
	if resp.StatusCode/100 != 2 {
		return d, fmt.Errorf("%s %s: status %d", method, req.URL.Path, resp.StatusCode)
	}
	return d, readErr
}

// scanAndWait starts a scan of the library and polls its task until it ends,
// returning the final status. ctx bounds the wait.
func (c *Config) scanAndWait(ctx context.Context, libraryID int64) (string, error) {
	task, err := c.startScan(ctx, libraryID)
	if err != nil {
		return "", err
	}
	ticker := time.NewTicker(c.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return task.Status, fmt.Errorf("scan did not finish: %w", ctx.Err())
		case <-ticker.C:
			status, err := c.taskStatus(ctx, task.ID)
			if err != nil {
				continue // polling is a request under load: retry
			}
			task.Status = status
			if terminal(status) {
				return status, nil
			}
		}
	}
}
