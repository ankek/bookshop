package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestPercentile(t *testing.T) {
	var s []time.Duration
	for i := 1; i <= 100; i++ {
		s = append(s, ms(i))
	}
	tests := []struct {
		name string
		in   []time.Duration
		p    float64
		want time.Duration
	}{
		{"empty", nil, 95, 0},
		{"single", []time.Duration{ms(7)}, 99, ms(7)},
		{"p50 of 100", s, 50, ms(50)},
		{"p95 of 100", s, 95, ms(95)},
		{"p99 of 100", s, 99, ms(99)},
		{"p100", s, 100, ms(100)},
		{"p0", s, 0, ms(1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Percentile(tt.in, tt.p); got != tt.want {
				t.Errorf("Percentile(%v) = %s, want %s", tt.p, got, tt.want)
			}
		})
	}
}

func TestSummarizeDoesNotMutateInput(t *testing.T) {
	in := []time.Duration{ms(30), ms(10), ms(20)}
	s := Summarize(in, 2, time.Second)
	if in[0] != ms(30) {
		t.Errorf("input was reordered: %v", in)
	}
	if s.Count != 3 || s.Errors != 2 || s.Min != ms(10) || s.Max != ms(30) || s.Mean != ms(20) || s.P50 != ms(20) {
		t.Errorf("unexpected stats: %+v", s)
	}
}

func TestResultPassed(t *testing.T) {
	ok := &Stats{P95: ms(100)}
	slow := &Stats{P95: ms(600)}
	scanSlow := &Stats{P95: 2 * time.Second}
	tests := []struct {
		name string
		r    Result
		want bool
	}{
		{"idle ok", Result{Idle: ok}, true},
		{"idle slow", Result{Idle: slow}, false},
		{"idle errors", Result{Idle: &Stats{P95: ms(1), Errors: 1}}, false},
		{"scan ok", Result{Idle: ok, DuringScan: slow}, true},
		{"scan slow", Result{Idle: ok, DuringScan: scanSlow}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.r.Passed(); got != tt.want {
				t.Errorf("Passed() = %v, want %v", got, tt.want)
			}
		})
	}
}

// fakeServer stands in for the bookshop API: GET /books answers after a small
// delay, and a scan "runs" until its task has been polled scanPolls times.
type fakeServer struct {
	*httptest.Server
	books       atomic.Int64
	booksAtScan atomic.Int64 // /books calls observed while a scan was active
	scanning    atomic.Bool
	polls       atomic.Int64
	scanPolls   int64
	mu          sync.Mutex
	queries     []string
}

func newFakeServer(t *testing.T, scanPolls int64) *fakeServer {
	t.Helper()
	f := &fakeServer{scanPolls: scanPolls}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/books", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.books.Add(1)
		if f.scanning.Load() {
			f.booksAtScan.Add(1)
		}
		f.mu.Lock()
		f.queries = append(f.queries, r.URL.RawQuery)
		f.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{}, "totalElements": 0})
	})
	mux.HandleFunc("POST /api/v1/libraries/{id}/scan", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "3" {
			http.NotFound(w, r)
			return
		}
		f.scanning.Store(true)
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "task-1", "status": "QUEUED"})
	})
	mux.HandleFunc("GET /api/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		status := "RUNNING"
		if f.polls.Add(1) >= f.scanPolls {
			status = "COMPLETED"
			f.scanning.Store(false)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": r.PathValue("id"), "status": status})
	})
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["username"] != "admin" || in["password"] != "pw" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "tok"})
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func TestRunIdle(t *testing.T) {
	f := newFakeServer(t, 1)
	st, err := RunIdle(context.Background(), Config{
		BaseURL: f.URL, Token: "tok", Requests: 120, Concurrency: 6, MaxPage: 9,
	})
	if err != nil {
		t.Fatalf("RunIdle: %v", err)
	}
	if st.Count != 120 || st.Errors != 0 {
		t.Fatalf("count=%d errors=%d, want 120/0", st.Count, st.Errors)
	}
	if got := f.books.Load(); got != 120 {
		t.Errorf("server saw %d requests, want 120", got)
	}
	if st.P95 < 2*time.Millisecond || st.P95 > st.Max || st.P50 > st.P95 || st.P95 > st.P99 {
		t.Errorf("implausible stats: %+v", st)
	}

	// Page and sort rotate so the run is not one repeated query.
	f.mu.Lock()
	distinct := map[string]struct{}{}
	for _, q := range f.queries {
		distinct[q] = struct{}{}
	}
	f.mu.Unlock()
	if len(distinct) < 4 {
		t.Errorf("only %d distinct queries; expected rotation", len(distinct))
	}
}

func TestRunIdleCountsErrors(t *testing.T) {
	f := newFakeServer(t, 1)
	st, err := RunIdle(context.Background(), Config{
		BaseURL: f.URL, Token: "wrong", Requests: 10, Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("RunIdle: %v", err)
	}
	if st.Errors != 10 || st.Count != 0 {
		t.Errorf("errors=%d count=%d, want 10/0", st.Errors, st.Count)
	}
}

func TestMeasureDuringScan(t *testing.T) {
	f := newFakeServer(t, 4)
	res, err := Measure(context.Background(), Config{
		BaseURL: f.URL, Token: "tok", Requests: 30, Concurrency: 4,
		PollInterval: 10 * time.Millisecond, ScanTimeout: 10 * time.Second,
	}, 3)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if res.Idle == nil || res.Idle.Count != 30 {
		t.Fatalf("idle stats missing or wrong: %+v", res.Idle)
	}
	if res.DuringScan == nil || res.DuringScan.Count == 0 {
		t.Fatalf("no during-scan samples: %+v", res.DuringScan)
	}
	if res.DuringScan.Errors != 0 {
		t.Errorf("during-scan errors = %d", res.DuringScan.Errors)
	}
	if res.ScanTaskID != "task-1" || res.ScanStatus != "COMPLETED" {
		t.Errorf("task = %q/%q, want task-1/COMPLETED", res.ScanTaskID, res.ScanStatus)
	}
	if f.polls.Load() < 4 {
		t.Errorf("polled %d times, want >= 4", f.polls.Load())
	}
	// Load was applied while the scan was active, not after.
	if f.booksAtScan.Load() == 0 {
		t.Error("no /books calls were made while the scan was running")
	}
	if !res.Passed() {
		t.Error("expected pass against fast fake")
	}
}

func TestRunDuringScanTimeout(t *testing.T) {
	f := newFakeServer(t, 1<<30) // never completes
	st, task, err := RunDuringScan(context.Background(), Config{
		BaseURL: f.URL, Token: "tok", Concurrency: 2,
		PollInterval: 10 * time.Millisecond, ScanTimeout: 150 * time.Millisecond,
	}, 3)
	if err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("err = %v, want timeout error", err)
	}
	if task.ID != "task-1" || st.Count == 0 {
		t.Errorf("task=%+v count=%d", task, st.Count)
	}
}

func TestRunDuringScanStartFailure(t *testing.T) {
	f := newFakeServer(t, 1)
	_, _, err := RunDuringScan(context.Background(), Config{BaseURL: f.URL, Token: "tok"}, 99)
	if err == nil {
		t.Fatal("expected error for unknown library")
	}
}

func TestLogin(t *testing.T) {
	f := newFakeServer(t, 1)
	tok, err := Login(context.Background(), nil, f.URL, "admin", "pw")
	if err != nil || tok != "tok" {
		t.Fatalf("Login = %q, %v", tok, err)
	}
	if _, err := Login(context.Background(), nil, f.URL, "admin", "bad"); err == nil {
		t.Error("expected error for bad credentials")
	}
}

func TestReport(t *testing.T) {
	var buf bytes.Buffer
	Report(&buf, Result{
		Idle:       &Stats{Count: 10, P95: ms(100)},
		DuringScan: &Stats{Count: 10, P95: 2 * time.Second},
		ScanTaskID: "t", ScanStatus: "COMPLETED",
	})
	out := buf.String()
	for _, want := range []string{"GET /books", "during scan", "PASS", "FAIL", "NFR-05: FAIL"} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
}

// fakeOPDS answers the Basic-protected feeds (login username + password).
type fakeOPDS struct {
	*httptest.Server
	pages    sync.Map // distinct page values seen
	feeds    atomic.Int64
	searches atomic.Int64
}

func newFakeOPDS(t *testing.T) *fakeOPDS {
	t.Helper()
	f := &fakeOPDS{}
	basic := func(w http.ResponseWriter, r *http.Request) bool {
		u, p, ok := r.BasicAuth()
		if !ok || u != "admin" || p != "correct horse" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /opds/books", func(w http.ResponseWriter, r *http.Request) {
		if !basic(w, r) {
			return
		}
		f.feeds.Add(1)
		f.pages.Store(r.URL.Query().Get("page"), struct{}{})
		_, _ = w.Write([]byte("<feed/>"))
	})
	mux.HandleFunc("GET /opds/search", func(w http.ResponseWriter, r *http.Request) {
		if !basic(w, r) {
			return
		}
		if r.URL.Query().Get("q") == "" {
			http.Error(w, "empty q", http.StatusBadRequest)
			return
		}
		f.searches.Add(1)
		_, _ = w.Write([]byte("<feed/>"))
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func TestMeasureOPDS(t *testing.T) {
	f := newFakeOPDS(t)
	res, err := MeasureOPDS(context.Background(), OPDSConfig{
		BaseURL: f.URL, Username: "admin", Password: "correct horse",
		Requests: 60, Concurrency: 4, Rand: rand.New(rand.NewSource(1)),
	})
	if err != nil {
		t.Fatalf("MeasureOPDS: %v", err)
	}
	if res.Feed.Count != 60 || res.Feed.Errors != 0 || res.Search.Count != 60 || res.Search.Errors != 0 {
		t.Fatalf("unexpected stats: feed=%+v search=%+v", res.Feed, res.Search)
	}
	if f.feeds.Load() != 60 || f.searches.Load() != 60 {
		t.Errorf("server saw feeds=%d searches=%d, want 60/60", f.feeds.Load(), f.searches.Load())
	}
	distinct := 0
	f.pages.Range(func(k, _ any) bool {
		n, err := strconv.Atoi(k.(string))
		if err != nil || n < 0 || n > 999 {
			t.Errorf("page %q outside 0..999", k)
		}
		distinct++
		return true
	})
	if distinct < 20 {
		t.Errorf("only %d distinct pages; expected random offsets", distinct)
	}
	if !res.Passed() {
		t.Error("expected pass against fast fake")
	}
}

func TestMeasureOPDSCountsAuthErrors(t *testing.T) {
	f := newFakeOPDS(t)
	res, err := MeasureOPDS(context.Background(), OPDSConfig{
		BaseURL: f.URL, Username: "admin", Password: "wrong", Requests: 10, Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("MeasureOPDS: %v", err)
	}
	if res.Feed.Errors != 10 || res.Search.Errors != 10 || res.Passed() {
		t.Errorf("feed=%+v search=%+v passed=%v, want all errors and fail", res.Feed, res.Search, res.Passed())
	}
}

func TestReportOPDS(t *testing.T) {
	var buf bytes.Buffer
	ReportOPDS(&buf, OPDSResult{Feed: Stats{Count: 5, P95: ms(100)}, Search: Stats{Count: 5, P95: 2 * time.Second}})
	out := buf.String()
	for _, want := range []string{"GET /opds/books", "GET /opds/search", "PASS", "FAIL", "NFR-02: FAIL"} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
}

func TestTimedDo(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPut {
			if r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "ct", http.StatusBadRequest)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
		}
		_, _ = w.Write([]byte(`{"v":7}`))
	}))
	defer srv.Close()
	ctx := context.Background()
	cfg := Config{Token: "tok"} // nil Client falls back to a default

	var into struct{ V int }
	d, err := cfg.timedDo(ctx, http.MethodPut, srv.URL, map[string]string{"a": "b"}, &into)
	if err != nil || d <= 0 || into.V != 7 || gotBody["a"] != "b" {
		t.Fatalf("d=%s err=%v into=%+v body=%v", d, err, into, gotBody)
	}
	if _, err := cfg.timedDo(ctx, http.MethodGet, srv.URL, nil, nil); err != nil {
		t.Fatal(err)
	}
	bad := Config{Token: "wrong"}
	if _, err := bad.timedDo(ctx, http.MethodGet, srv.URL, nil, nil); err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("want 401 error, got %v", err)
	}
	if _, err := cfg.timedDo(ctx, http.MethodGet, srv.URL, make(chan int), nil); err == nil {
		t.Fatal("want marshal error")
	}
	if _, err := cfg.timedDo(ctx, "BAD METHOD", srv.URL, nil, nil); err == nil {
		t.Fatal("want request error")
	}
}
