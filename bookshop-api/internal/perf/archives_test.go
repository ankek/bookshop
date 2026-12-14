package perf

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The smoke tests run the archive scenarios at SMALL sizes with no database
// and no real server. The full-size scenarios are manual or nightly only
// (perf-seed measure-archives); their timing targets are not asserted here.

func TestArchiveBodyStaysUnderMaxRatio(t *testing.T) {
	body := ArchiveBody(rand.New(rand.NewSource(1)), 2<<20)
	if len(body) != 2<<20 {
		t.Fatalf("len = %d", len(body))
	}
	var buf bytes.Buffer
	fw, _ := flate.NewWriter(&buf, flate.DefaultCompression)
	fw.Write(body)
	fw.Close()
	if ratio := len(body) / buf.Len(); ratio >= 50 {
		t.Errorf("body deflates %d:1, too close to the 100:1 ErrRatio limit", ratio)
	}
}

func TestArchiveScanSmoke(t *testing.T) {
	const n = 60
	res, err := MeasureArchiveScan(context.Background(), ArchiveScanConfig{
		Entries: n, EntryBytes: 4 << 10, Seed: 7, Dir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("MeasureArchiveScan: %v", err)
	}
	t.Logf("smoke: loose=%s zip=%s ratio=%.2f firstIndexReads=%d firstOpened=%d rescanIndexReads=%d rescanOpened=%d",
		res.LooseDuration, res.ZipDuration, res.Ratio, res.FirstIndexReads, res.FirstOpened,
		res.RescanIndexReads, res.RescanOpened)

	if res.ZipBooks != n {
		t.Errorf("zip scan created %d books, want %d", res.ZipBooks, n)
	}
	if res.Ratio <= 0 {
		t.Errorf("ratio = %v, want > 0", res.Ratio)
	}
	// The counters must move on a first scan, or the rescan zeros prove nothing.
	if res.FirstIndexReads < 1 || res.FirstOpened < 1 {
		t.Errorf("first scan counters = %d/%d, want both >= 1", res.FirstIndexReads, res.FirstOpened)
	}
	if !res.RescanOK() {
		t.Errorf("unchanged rescan: index reads=%d opened=%d found=%d, want 0/0/%d",
			res.RescanIndexReads, res.RescanOpened, res.RescanFound, n)
	}

	var out bytes.Buffer
	ReportArchiveScan(&out, res)
	for _, want := range []string{"NFR-009", "NFR-008", "first scan, deflated zip"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report missing %q:\n%s", want, out.String())
		}
	}
}

func TestArchiveScanVerdicts(t *testing.T) {
	ok := ArchiveScanResult{Entries: 10, ZipBooks: 10, Ratio: 0.7, RescanFound: 10}
	if !ok.Passed() {
		t.Error("ratio 0.7 with a clean rescan must pass")
	}
	for name, mut := range map[string]func(*ArchiveScanResult){
		"slow zip":     func(r *ArchiveScanResult) { r.Ratio = 0.69 },
		"missing book": func(r *ArchiveScanResult) { r.ZipBooks = 9 },
		"index read":   func(r *ArchiveScanResult) { r.RescanIndexReads = 1 },
		"opened":       func(r *ArchiveScanResult) { r.RescanOpened = 1 },
		"lost files":   func(r *ArchiveScanResult) { r.RescanFound = 9 },
	} {
		r := ok
		mut(&r)
		if r.Passed() {
			t.Errorf("%s: must fail", name)
		}
	}
}

// fakeArchiveServer serves one archive entry with Range support plus a books
// list that carries it.
type fakeArchiveServer struct {
	*httptest.Server
	body []byte
}

func newFakeArchiveServer(t *testing.T, size int) *fakeArchiveServer {
	t.Helper()
	f := &fakeArchiveServer{body: ArchiveBody(rand.New(rand.NewSource(3)), size)}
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
		entry := ArchiveBigEntryName
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]any{{
			"id": 5, "files": []map[string]any{{
				"id": 9, "fileName": entry, "sizeBytes": size, "archiveEntryPath": entry,
			}},
		}}})
	}))
	mux.HandleFunc("GET /api/v1/books/5/files/9/download", auth(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, ArchiveBigEntryName, time.Time{}, bytes.NewReader(f.body))
	}))
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func TestArchiveHTTPSmoke(t *testing.T) {
	srv := newFakeArchiveServer(t, 256<<10)
	res, err := MeasureArchiveHTTP(context.Background(), ArchiveHTTPConfig{
		Config:           Config{BaseURL: srv.URL, Token: "tok", Requests: 10, Concurrency: 2, MaxPage: 1},
		DownloadRequests: 4, RangeRequests: 3, TailBytes: 64 << 10,
	})
	if err != nil {
		t.Fatalf("MeasureArchiveHTTP: %v", err)
	}
	t.Logf("smoke: ttfb p95=%s range max=%s list p95=%s", res.TTFB.P95, res.Range.Max, res.List.P95)
	if res.EntrySize != 256<<10 {
		t.Errorf("entry size = %d", res.EntrySize)
	}
	if res.TTFB.Count != 4 || res.Range.Count != 3 || res.List.Count != 10 {
		t.Errorf("counts ttfb/range/list = %d/%d/%d", res.TTFB.Count, res.Range.Count, res.List.Count)
	}
	if res.TTFB.Errors+res.Range.Errors+res.List.Errors != 0 {
		t.Errorf("errors: %+v", res)
	}
	// A local loopback server is far inside every target.
	if !res.Passed() {
		t.Errorf("loopback run must pass:\n%+v", res)
	}

	var out bytes.Buffer
	ReportArchiveHTTP(&out, res)
	for _, want := range []string{"deflated entry TTFB", "Range", "GET /books (zip present)", "NFR-010/NFR-011: PASS"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report missing %q:\n%s", want, out.String())
		}
	}
}

func TestArchiveHTTPNoEntryFound(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/books", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"content":[{"id":1,"files":[{"id":2,"fileName":"a.epub","sizeBytes":1,"archiveEntryPath":null}]}]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, err := MeasureArchiveHTTP(context.Background(), ArchiveHTTPConfig{Config: Config{BaseURL: srv.URL}})
	if err == nil || !strings.Contains(err.Error(), "seed-archives") {
		t.Errorf("err = %v, want a hint to seed-archives", err)
	}
}

func TestArchiveHTTPVerdicts(t *testing.T) {
	good := Stats{Count: 5, P95: 10 * time.Millisecond, Max: 20 * time.Millisecond}
	ok := ArchiveHTTPResult{TTFB: good, Range: good, List: good}
	if !ok.Passed() {
		t.Fatal("good run must pass")
	}
	slowTTFB := ok
	slowTTFB.TTFB.P95 = ArchiveTTFBP95Target
	slowRange := ok
	slowRange.Range.Max = ArchiveRangeTarget
	slowList := ok
	slowList.List.P95 = ArchiveListP95Target
	failed := ok
	failed.Range.Errors = 1
	for name, r := range map[string]ArchiveHTTPResult{
		"ttfb": slowTTFB, "range": slowRange, "list": slowList, "error": failed, "empty": {},
	} {
		if r.Passed() {
			t.Errorf("%s: must fail", name)
		}
	}
}
