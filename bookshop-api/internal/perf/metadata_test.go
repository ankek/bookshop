package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeMetadata struct {
	*httptest.Server
	mu        sync.Mutex
	puts      map[string]int // path -> count
	bulkSizes []int
	sorts     []string
	maxes     []string
	bulkSleep time.Duration
	failPut   bool
}

func newFakeMetadata(t *testing.T, books int) *fakeMetadata {
	t.Helper()
	f := &fakeMetadata{puts: map[string]int{}}
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1/books", auth(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		if s := q.Get("sort"); s != "" {
			f.sorts = append(f.sorts, s)
		}
		if m := q.Get("matchScoreMax"); m != "" {
			f.maxes = append(f.maxes, m)
		}
		f.mu.Unlock()
		size, _ := strconv.Atoi(q.Get("size"))
		page, _ := strconv.Atoi(q.Get("page"))
		content := []map[string]any{}
		for i := page * size; i < (page+1)*size && i < books; i++ {
			content = append(content, map[string]any{"id": int64(i + 1)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": content})
	}))
	mux.HandleFunc("PUT /api/v1/books/{id}/metadata", auth(func(w http.ResponseWriter, r *http.Request) {
		if f.failPut {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["publisher"]; !ok {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.puts[r.PathValue("id")]++
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	mux.HandleFunc("POST /api/v1/books/metadata/bulk-edit", auth(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			BookIDs []int64 `json:"bookIds"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.BookIDs) > BulkEditSize {
			http.Error(w, "limit", http.StatusBadRequest)
			return
		}
		time.Sleep(f.bulkSleep)
		f.mu.Lock()
		f.bulkSizes = append(f.bulkSizes, len(body.BookIDs))
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]int{"updated": len(body.BookIDs)})
	}))
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeMetadata) cfg() MetadataConfig {
	return MetadataConfig{
		Config:      Config{BaseURL: f.URL, Token: "tok", Concurrency: 2, PageSize: 10, MaxPage: 5},
		PutRequests: 12, BulkRuns: 2, BulkSize: 20, ListRequests: 8,
	}
}

func TestMeasureMetadata(t *testing.T) {
	f := newFakeMetadata(t, 250)
	res, err := MeasureMetadata(context.Background(), f.cfg())
	if err != nil {
		t.Fatal(err)
	}
	if res.Put.Count != 12 || res.Bulk.Count != 2 || res.ScoreSort.Count != 8 || res.ScoreMax.Count != 8 {
		t.Fatalf("counts: %+v", res)
	}
	if !res.Passed() {
		t.Fatalf("expected pass: %+v", res)
	}
	// 12 PUTs hit 12 distinct books (ids discovered from GET /books).
	if len(f.puts) != 12 {
		t.Errorf("distinct PUT targets = %d, want 12", len(f.puts))
	}
	if len(f.bulkSizes) != 2 || f.bulkSizes[0] != 20 {
		t.Errorf("bulk sizes = %v", f.bulkSizes)
	}
	if res.PerBookOverhead != res.Bulk.Mean/20 {
		t.Errorf("overhead = %s", res.PerBookOverhead)
	}
	var sawAsc, sawDesc bool
	for _, s := range f.sorts {
		sawAsc = sawAsc || s == "metadataMatchScore,asc"
		sawDesc = sawDesc || s == "metadataMatchScore,desc"
	}
	if !sawAsc || !sawDesc || len(f.maxes) != 8 {
		t.Errorf("sorts=%v maxes=%v", f.sorts, f.maxes)
	}
}

func TestMeasureMetadataGivenIDs(t *testing.T) {
	f := newFakeMetadata(t, 0) // discovery would return nothing
	cfg := f.cfg()
	cfg.BookIDs = []int64{1, 2, 3}
	cfg.BulkSize = 3
	cfg.PutRequests = 6
	res, err := MeasureMetadata(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Put.Count != 6 || len(f.puts) != 3 { // ids reused round-robin
		t.Fatalf("put=%d targets=%d", res.Put.Count, len(f.puts))
	}
}

func TestMeasureMetadataTooFewBooks(t *testing.T) {
	f := newFakeMetadata(t, 5)
	if _, err := MeasureMetadata(context.Background(), f.cfg()); err == nil || !strings.Contains(err.Error(), "at least 20 books") {
		t.Fatalf("got %v", err)
	}
}

func TestMeasureMetadataCountsErrors(t *testing.T) {
	f := newFakeMetadata(t, 250)
	f.failPut = true
	res, err := MeasureMetadata(context.Background(), f.cfg())
	if err != nil {
		t.Fatal(err)
	}
	if res.Put.Errors != 12 || res.Passed() {
		t.Fatalf("expected failure: %+v", res.Put)
	}
	bad := f.cfg()
	bad.Token = "wrong"
	bad.BookIDs = []int64{1}
	bad.BulkSize = 1
	if _, err := MeasureMetadata(context.Background(), bad); err != nil {
		t.Fatal(err) // unauthorized is counted, not fatal
	}
	bad.BookIDs = nil
	if _, err := MeasureMetadata(context.Background(), bad); err == nil {
		t.Fatal("discovery with a bad token must fail")
	}
}

func TestMeasureMetadataCancelled(t *testing.T) {
	f := newFakeMetadata(t, 250)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg := f.cfg()
	cfg.BookIDs = make([]int64, 20)
	if _, err := MeasureMetadata(ctx, cfg); err == nil || !strings.Contains(err.Error(), "metadata put phase") {
		t.Fatalf("got %v", err)
	}
}

func TestMetadataThresholds(t *testing.T) {
	ok := Stats{Count: 5, P95: ms(100), Max: time.Second}
	good := MetadataResult{Put: ok, Bulk: ok, ScoreSort: ok, ScoreMax: ok}
	if !good.Passed() {
		t.Fatal("good should pass")
	}
	tests := []struct {
		name string
		mut  func(r *MetadataResult)
	}{
		{"put slow", func(r *MetadataResult) { r.Put.P95 = MetadataPutP95Target }},
		{"bulk slow", func(r *MetadataResult) { r.Bulk.Max = BulkEditTarget }},
		{"bulk errors", func(r *MetadataResult) { r.Bulk.Errors = 1 }},
		{"sort slow", func(r *MetadataResult) { r.ScoreSort.P95 = MetadataListP95Target }},
		{"max slow", func(r *MetadataResult) { r.ScoreMax.P95 = 2 * MetadataListP95Target }},
		{"no samples", func(r *MetadataResult) { r.ScoreMax = Stats{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := good
			tt.mut(&r)
			if r.Passed() {
				t.Error("expected FAIL")
			}
		})
	}
}

func TestPerBook(t *testing.T) {
	if got := PerBook(Stats{Mean: time.Second}, 500); got != 2*time.Millisecond {
		t.Errorf("got %s", got)
	}
	if PerBook(Stats{Mean: time.Second}, 0) != 0 {
		t.Error("zero size must give 0")
	}
}

func TestMetadataURLsAndDefaults(t *testing.T) {
	if got := metadataPutURL("http://x", 42); got != "http://x/api/v1/books/42/metadata" {
		t.Error(got)
	}
	if u := scoreMaxURL("http://x", 50, 100, 3); !strings.Contains(u, "matchScoreMax=40") {
		t.Error(u)
	}
	for n := range 30 {
		if u := scoreMaxURL("http://x", 50, 100, n); strings.Contains(u, "matchScoreMax=0") || strings.Contains(u, "matchScoreMax=110") {
			t.Error(u)
		}
	}
	c := (&MetadataConfig{BulkSize: 9999}).withDefaults()
	if c.BulkSize != BulkEditSize || c.PutRequests != 200 || c.BulkRuns != 3 || c.ListRequests != 200 || c.MaxPage != 100 {
		t.Errorf("defaults: %+v", c)
	}
	body := bulkEditBody([]int64{1, 2}, 3)
	b, _ := json.Marshal(body)
	if !strings.Contains(string(b), `"bookIds":[1,2]`) || !strings.Contains(string(b), "perf-bulk-1") {
		t.Error(string(b))
	}
}

func TestReportMetadata(t *testing.T) {
	ok := Stats{Count: 5, P95: ms(100), Max: time.Second, Mean: ms(500)}
	var buf bytes.Buffer
	ReportMetadata(&buf, MetadataResult{Put: ok, Bulk: ok, BulkSize: 500, PerBookOverhead: time.Millisecond, ScoreSort: ok, ScoreMax: ok})
	for _, want := range []string{"PUT /books/{id}/metadata", "bulk edit x500", "per-book overhead: 1ms", "sort=metadataMatchScore", "matchScoreMax", "SC-011: PASS"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in\n%s", want, buf.String())
		}
	}
	buf.Reset()
	ReportMetadata(&buf, MetadataResult{Put: ok})
	if !strings.Contains(buf.String(), "SC-011: FAIL") || !strings.Contains(buf.String(), "FAIL") {
		t.Errorf("want FAIL:\n%s", buf.String())
	}
}
