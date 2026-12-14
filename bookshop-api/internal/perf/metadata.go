package perf

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Metadata targets (SC-011, NFR-01).
const (
	// MetadataPutP95Target bounds PUT /books/{id}/metadata p95 (SC-011).
	MetadataPutP95Target = 300 * time.Millisecond
	// BulkEditTarget bounds one bulk edit of BulkEditSize books (SC-011).
	BulkEditTarget = 5 * time.Second
	// BulkEditSize is the largest bulk edit the API accepts.
	BulkEditSize = 500
	// MetadataListP95Target bounds the GET /books metadata sort and filter at
	// 50k books; NFR-01 keeps the list p95 unchanged.
	MetadataListP95Target = 500 * time.Millisecond

	// discoverPageSize is the page size used to collect book ids.
	discoverPageSize = 100
)

// MetadataConfig configures a metadata load run (SC-011, NFR-01). It is
// deliberately separate from Config's idle/scan phases and is never invoked
// from CI (carried follow-up A10).
type MetadataConfig struct {
	// Config supplies BaseURL, Token, Concurrency, PageSize and Client.
	Config
	// PutRequests is the number of PUT /books/{id}/metadata calls.
	PutRequests int
	// BulkRuns is the number of sequential bulk edits of BulkSize books.
	BulkRuns int
	// BulkSize is the ids per bulk edit (1..BulkEditSize).
	BulkSize int
	// ListRequests is the number of calls per list scenario.
	ListRequests int
	// MaxPage bounds the rotating page of the list scenarios.
	MaxPage int
	// BookIDs are the books to edit; empty discovers them via GET /books.
	BookIDs []int64
}

func (c *MetadataConfig) withDefaults() MetadataConfig {
	out := *c
	out.Config = c.Config.withDefaults()
	if out.PutRequests <= 0 {
		out.PutRequests = 200
	}
	if out.BulkRuns <= 0 {
		out.BulkRuns = 3
	}
	if out.BulkSize <= 0 || out.BulkSize > BulkEditSize {
		out.BulkSize = BulkEditSize
	}
	if out.ListRequests <= 0 {
		out.ListRequests = 200
	}
	if out.MaxPage <= 0 {
		out.MaxPage = 100
	}
	return out
}

// MetadataResult is the outcome of a metadata measurement.
type MetadataResult struct {
	// Put is PUT /books/{id}/metadata.
	Put Stats
	// Bulk holds one sample per bulk edit of BulkSize books.
	Bulk     Stats
	BulkSize int
	// PerBookOverhead is the mean bulk latency divided by BulkSize.
	PerBookOverhead time.Duration
	// ScoreSort is GET /books?sort=metadataMatchScore.
	ScoreSort Stats
	// ScoreMax is GET /books?matchScoreMax=N.
	ScoreMax Stats
}

// PerBook returns the mean per-book cost of a bulk edit.
func PerBook(bulk Stats, size int) time.Duration {
	if size <= 0 {
		return 0
	}
	return bulk.Mean / time.Duration(size)
}

func statsOK(s Stats, target time.Duration) bool {
	return s.Count > 0 && s.Errors == 0 && s.P95 < target
}

// BulkOK reports whether every bulk edit finished under BulkEditTarget with
// no failure. It checks the slowest run, not p95, as there are few samples.
func BulkOK(s Stats) bool {
	return s.Count > 0 && s.Errors == 0 && s.Max < BulkEditTarget
}

// Passed reports whether every scenario met its target with no failed request.
func (r MetadataResult) Passed() bool {
	return statsOK(r.Put, MetadataPutP95Target) &&
		BulkOK(r.Bulk) &&
		statsOK(r.ScoreSort, MetadataListP95Target) &&
		statsOK(r.ScoreMax, MetadataListP95Target)
}

// metadataPutURL is the single-book edit endpoint.
func metadataPutURL(base string, id int64) string {
	return base + "/api/v1/books/" + strconv.FormatInt(id, 10) + "/metadata"
}

// metadataPutBody alternates the publisher so every call is a real write.
func metadataPutBody(n int) map[string]any {
	return map[string]any{"publisher": "Perf Publisher " + strconv.Itoa(n%2)}
}

// bulkEditBody tags the books; tags are added idempotently, so reruns are safe.
func bulkEditBody(ids []int64, run int) map[string]any {
	return map[string]any{
		"bookIds": ids,
		"add":     map[string]any{"tags": []string{"perf-bulk-" + strconv.Itoa(run%2)}},
	}
}

// scoreSortURL rotates page and direction of the sort=metadataMatchScore list.
func scoreSortURL(base string, size, maxPage, n int) string {
	q := url.Values{}
	q.Set("size", strconv.Itoa(size))
	q.Set("page", strconv.Itoa((n*7)%(maxPage+1)))
	dir := "desc"
	if n%2 == 1 {
		dir = "asc"
	}
	q.Set("sort", "metadataMatchScore,"+dir)
	return base + "/api/v1/books?" + q.Encode()
}

// scoreMaxURL rotates the matchScoreMax threshold (10..100) and the page.
func scoreMaxURL(base string, size, maxPage, n int) string {
	q := url.Values{}
	q.Set("size", strconv.Itoa(size))
	q.Set("page", strconv.Itoa((n*7)%(maxPage+1)))
	q.Set("matchScoreMax", strconv.Itoa(10+(n%10)*10))
	return base + "/api/v1/books?" + q.Encode()
}

// DiscoverBookIDs collects up to n book ids with GET /books, paging by
// discoverPageSize.
func DiscoverBookIDs(ctx context.Context, cfg Config, n int) ([]int64, error) {
	cfg = cfg.withDefaults()
	ids := make([]int64, 0, n)
	for page := 0; len(ids) < n; page++ {
		var out struct {
			Content []struct {
				ID int64 `json:"id"`
			} `json:"content"`
		}
		u := fmt.Sprintf("%s/api/v1/books?size=%d&page=%d", cfg.BaseURL, discoverPageSize, page)
		if _, err := cfg.timedDo(ctx, http.MethodGet, u, nil, &out); err != nil {
			return nil, fmt.Errorf("discover books: %w", err)
		}
		if len(out.Content) == 0 {
			break
		}
		for _, b := range out.Content {
			if len(ids) < n {
				ids = append(ids, b.ID)
			}
		}
	}
	return ids, nil
}

// runConcurrent issues requests calls of fn across workers and summarizes.
func runConcurrent(ctx context.Context, workers, requests int, fn func(n int) (time.Duration, error)) (Stats, error) {
	var (
		col  collector
		next atomic.Int64
		wg   sync.WaitGroup
	)
	start := time.Now()
	for range workers {
		wg.Go(func() {
			for ctx.Err() == nil {
				n := int(next.Add(1)) - 1
				if n >= requests {
					return
				}
				d, err := fn(n)
				col.add(d, err)
			}
		})
	}
	wg.Wait()
	return Summarize(col.lats, col.errs, time.Since(start)), ctx.Err()
}

// MeasureMetadata runs the SC-011 / NFR-01 scenarios one after the other:
// single-book PUT, bulk edit of cfg.BulkSize books, then the two list queries.
// Every PUT targets a distinct book where enough ids exist.
func MeasureMetadata(ctx context.Context, cfg MetadataConfig) (MetadataResult, error) {
	cfg = cfg.withDefaults()
	var res MetadataResult
	res.BulkSize = cfg.BulkSize

	ids := cfg.BookIDs
	if need := max(cfg.PutRequests, cfg.BulkSize); len(ids) == 0 {
		var err error
		if ids, err = DiscoverBookIDs(ctx, cfg.Config, need); err != nil {
			return res, err
		}
	}
	if len(ids) < cfg.BulkSize {
		return res, fmt.Errorf("need at least %d books for a bulk edit, have %d", cfg.BulkSize, len(ids))
	}

	var err error
	res.Put, err = runConcurrent(ctx, cfg.Concurrency, cfg.PutRequests, func(n int) (time.Duration, error) {
		return cfg.timedDo(ctx, http.MethodPut, metadataPutURL(cfg.BaseURL, ids[n%len(ids)]), metadataPutBody(n), nil)
	})
	if err != nil {
		return res, fmt.Errorf("metadata put phase: %w", err)
	}

	// Bulk edits run one at a time: each is itself a 500-row transaction.
	res.Bulk, err = runConcurrent(ctx, 1, cfg.BulkRuns, func(n int) (time.Duration, error) {
		return cfg.timedDo(ctx, http.MethodPost, cfg.BaseURL+"/api/v1/books/metadata/bulk-edit",
			bulkEditBody(ids[:cfg.BulkSize], n), nil)
	})
	if err != nil {
		return res, fmt.Errorf("bulk edit phase: %w", err)
	}
	res.PerBookOverhead = PerBook(res.Bulk, cfg.BulkSize)

	res.ScoreSort, err = runConcurrent(ctx, cfg.Concurrency, cfg.ListRequests, func(n int) (time.Duration, error) {
		return cfg.timedDo(ctx, http.MethodGet, scoreSortURL(cfg.BaseURL, cfg.PageSize, cfg.MaxPage, n), nil, nil)
	})
	if err != nil {
		return res, fmt.Errorf("score sort phase: %w", err)
	}
	res.ScoreMax, err = runConcurrent(ctx, cfg.Concurrency, cfg.ListRequests, func(n int) (time.Duration, error) {
		return cfg.timedDo(ctx, http.MethodGet, scoreMaxURL(cfg.BaseURL, cfg.PageSize, cfg.MaxPage, n), nil, nil)
	})
	if err != nil {
		return res, fmt.Errorf("score max phase: %w", err)
	}
	return res, nil
}

// ReportMetadata writes a human-readable summary and the SC-011 verdict.
func ReportMetadata(w io.Writer, r MetadataResult) {
	line := func(name string, s Stats, target time.Duration, ok bool) {
		verdict := "PASS"
		if !ok {
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "%-34s n=%d err=%d min=%s mean=%s p50=%s p95=%s p99=%s max=%s (target %s) %s\n",
			name, s.Count, s.Errors, s.Min, s.Mean, s.P50, s.P95, s.P99, s.Max, target, verdict)
	}
	line("PUT /books/{id}/metadata", r.Put, MetadataPutP95Target, statsOK(r.Put, MetadataPutP95Target))
	line(fmt.Sprintf("bulk edit x%d", r.BulkSize), r.Bulk, BulkEditTarget, BulkOK(r.Bulk))
	fmt.Fprintf(w, "bulk per-book overhead: %s\n", r.PerBookOverhead)
	line("GET /books sort=metadataMatchScore", r.ScoreSort, MetadataListP95Target, statsOK(r.ScoreSort, MetadataListP95Target))
	line("GET /books matchScoreMax", r.ScoreMax, MetadataListP95Target, statsOK(r.ScoreMax, MetadataListP95Target))
	if r.Passed() {
		fmt.Fprintln(w, "SC-011: PASS")
	} else {
		fmt.Fprintln(w, "SC-011: FAIL")
	}
}
