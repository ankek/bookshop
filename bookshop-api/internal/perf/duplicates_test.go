package perf

import (
	"context"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/duplicates"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// T035: performance budgets of the duplicate-hiding feature (NFR-005..NFR-008,
// SC-006). The 7k detection and 500-group hide budgets run in CI; the 50k list
// and 100k detection budgets are harness-gated by PERF=1. Every fixture is
// synthetic (A11): generated here by SQL, never read from example-docker/.
// Each test is a top-level Test* with its own library on the test database.

const (
	dupRate = 0.05 // known duplicate rate of every seeded library
	runs    = 30   // timed runs behind every p95
)

// dupSeed describes a seeded library.
type dupSeed struct {
	lib    int64
	books  int
	groups int     // known number of duplicate groups (one copy per group)
	copies []int64 // ids of the duplicate copies, ascending
	bases  []int64 // ids of the matching originals, same order as copies
}

// seedDupLibrary inserts a library of n books of which round(n*rate) are exact
// duplicates (same title, same author) of an earlier book. Detection must
// therefore find exactly that many groups of two. Titles and authors are
// unique otherwise.
func seedDupLibrary(t testing.TB, pool *pgxpool.Pool, name string, n int, rate float64) dupSeed {
	t.Helper()
	ctx := context.Background()
	k := int(float64(n)*rate + 0.5)
	uniq := n - k

	lib, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: name, Paths: []string{"/" + name}, OrganizationMode: domain.ModeAutoDetect,
		FormatPriority: []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF},
	})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %q: %v", sql[:min(40, len(sql))], err)
		}
	}
	// Book i (1-based) is a copy of book i-uniq when i > uniq. Ids are
	// generated in order inside this one statement, so rank order is id order.
	exec(`INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, $2::int)`, lib, n)
	exec(`WITH r AS (SELECT row_number() OVER (ORDER BY id) AS rn, id FROM books WHERE library_id = $1),
	     base AS (SELECT rn, id, CASE WHEN rn > $2 THEN rn - $2 ELSE rn END AS b FROM r)
	INSERT INTO book_metadata (book_id, title, language)
	SELECT id, 'Perf Title ' || lpad(b::text, 7, '0'), 'en' FROM base`, lib, uniq)
	exec(`INSERT INTO authors (name) SELECT 'Perf Author ' || lpad(g::text, 7, '0') || ' ' || $1::text
	      FROM generate_series(1, $2::int) g`, name, uniq)
	exec(`WITH r AS (SELECT row_number() OVER (ORDER BY id) AS rn, id FROM books WHERE library_id = $1),
	     base AS (SELECT id, CASE WHEN rn > $2 THEN rn - $2 ELSE rn END AS b FROM r)
	INSERT INTO book_authors (book_id, author_id, position)
	SELECT base.id, a.id, 0 FROM base
	JOIN authors a ON a.name = 'Perf Author ' || lpad(base.b::text, 7, '0') || ' ' || $3::text`, lib, uniq, name)
	exec(`INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, size_bytes)
	      SELECT id, $2::text || '/b' || id || '.epub', 'b' || id || '.epub', 'EPUB', 1024 FROM books WHERE library_id = $1`,
		lib, name)

	s := dupSeed{lib: lib, books: n, groups: k}
	rows, err := pool.Query(ctx, `SELECT id FROM books WHERE library_id = $1 ORDER BY id`, lib)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != n {
		t.Fatalf("seeded %d books, want %d", len(ids), n)
	}
	s.copies = slices.Clone(ids[uniq:])
	s.bases = slices.Clone(ids[:k])
	if _, err := pool.Exec(ctx, `ANALYZE books, book_metadata, book_authors, authors, book_files`); err != nil {
		t.Fatal(err)
	}
	return s
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	idx := int(float64(len(sorted))*p+0.5) - 1
	return sorted[max(0, min(idx, len(sorted)-1))]
}

func summarise(d []time.Duration) (p50, p95, mx time.Duration) {
	s := slices.Clone(d)
	slices.Sort(s)
	return percentile(s, 0.50), percentile(s, 0.95), s[len(s)-1]
}

// TestDetection7kP95 (NFR-005, SC-006): the Candidates list plus the library
// health call (A9, which runs detection too) over 7 000 books with 5%
// duplicates answers in p95 <= 300 ms across 30 runs.
func TestDetection7kP95(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	seed := seedDupLibrary(t, pool, "perf7k", 7000, dupRate)
	store := postgres.NewBookStore(pool)

	run := func() time.Duration {
		start := time.Now()
		page, err := duplicates.List(ctx, store, seed.lib, duplicates.ViewCandidates, duplicates.ConfidenceAll, 0, 50)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		counts, err := duplicates.Summarize(ctx, store, seed.lib)
		if err != nil {
			t.Fatalf("Summarize: %v", err)
		}
		took := time.Since(start)
		if page.Total != seed.groups || counts.CandidateGroups != seed.groups {
			t.Fatalf("detected groups list=%d health=%d, want %d", page.Total, counts.CandidateGroups, seed.groups)
		}
		return took
	}
	run() // warm-up, not timed
	d := make([]time.Duration, runs)
	for i := range d {
		d[i] = run()
	}
	p50, p95, mx := summarise(d)
	t.Logf("detection 7k (%d groups, list+health): p50=%v p95=%v max=%v (budget p95 <= 300ms, %d runs)",
		seed.groups, p50, p95, mx, runs)
	if p95 > 300*time.Millisecond {
		if raceBuild {
			t.Logf("p95 over budget under -race (not asserted: the race detector inflates it); the non-race run asserts it")
		} else {
			t.Errorf("p95 = %v, want <= 300ms (NFR-005)", p95)
		}
	}
}

// TestHide500GroupsUnder2s (NFR-006): hiding 500 groups through the store
// path the API handler uses commits within 2 s.
func TestHide500GroupsUnder2s(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	const n = 500
	seed := seedDupLibrary(t, pool, "perfhide", 2*n, 0.5)
	if len(seed.copies) != n {
		t.Fatalf("seeded %d copies, want %d", len(seed.copies), n)
	}
	groups := make([]postgres.HideGroup, n)
	for i := range groups {
		groups[i] = postgres.HideGroup{KeeperID: seed.bases[i], BookIDs: []int64{seed.copies[i]}}
	}

	start := time.Now()
	res, err := postgres.NewBookStore(pool).Hide(ctx, seed.lib, groups, postgres.Actor{Username: "perf"})
	took := time.Since(start)
	if err != nil {
		t.Fatalf("Hide: %v", err)
	}
	t.Logf("hide %d groups: %v (budget <= 2s), hidden=%d groups=%d", n, took, res.Hidden, res.Groups)
	if res.Hidden != n || res.Groups != n {
		t.Errorf("result = %+v, want Hidden %d Groups %d", res, n, n)
	}
	if took > 2*time.Second {
		t.Errorf("hide of %d groups took %v, want <= 2s (NFR-006)", n, took)
	}
}

func perfOnly(t *testing.T) {
	t.Helper()
	if os.Getenv("PERF") != "1" {
		t.Skip("set PERF=1 to run the harness-gated performance tests")
	}
}

// TestGetBooks50kP95 (NFR-007): GET /books on 50 000 books, 5% of them hidden
// copies, answers a 50-row page in p95 < 500 ms, and the id-page query plans
// on books_library_active_idx.
func TestGetBooks50kP95(t *testing.T) {
	perfOnly(t)
	pool := postgres.TestPool(t)
	ctx := context.Background()
	seed := seedDupLibrary(t, pool, "perf50k", 50000, dupRate)
	for i, c := range seed.copies {
		if _, err := pool.Exec(ctx,
			`UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = $1`, c, seed.bases[i]); err != nil {
			t.Fatal(err)
		}
	}
	// A deployment holds more than one library, so the library filter is
	// selective. Decoy rows (books only) stand in for the others; without them
	// the library is the whole table and a sequential scan is the right plan.
	decoy, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "perf50k-decoy", Paths: []string{"/decoy"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, 200000)`, decoy); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE books`); err != nil {
		t.Fatal(err)
	}
	store := postgres.NewBookStore(pool)
	user := &domain.User{ID: 1, LibraryIDs: []int64{seed.lib}}
	sortBy := postgres.BookSortFields["title"]

	run := func() time.Duration {
		start := time.Now()
		books, total, err := store.List(ctx, user, postgres.BookFilter{}, sortBy+" ASC", 50, 0)
		took := time.Since(start)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(books) != 50 || total != int64(seed.books-seed.groups) {
			t.Fatalf("list returned %d rows, total %d; want 50 and %d (hidden copies excluded)",
				len(books), total, seed.books-seed.groups)
		}
		return took
	}
	run()
	d := make([]time.Duration, runs)
	for i := range d {
		d[i] = run()
	}
	p50, p95, mx := summarise(d)
	t.Logf("GET /books 50k (hidden %d): p50=%v p95=%v max=%v (budget p95 < 500ms, %d runs)",
		seed.groups, p50, p95, mx, runs)
	if p95 >= 500*time.Millisecond {
		t.Errorf("p95 = %v, want < 500ms (NFR-007)", p95)
	}

	// EXPLAIN of the list's visibility predicate: the library filter on the
	// shared active-book predicate.
	rows, err := pool.Query(ctx, `EXPLAIN SELECT b.id FROM books b WHERE `+postgres.ActiveBookPred+
		` AND b.library_id = ANY($1)`, []int64{seed.lib})
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	t.Logf("EXPLAIN:\n%s", plan.String())
	if !strings.Contains(plan.String(), "books_library_active_idx") {
		t.Errorf("plan does not use books_library_active_idx:\n%s", plan.String())
	}
}

// TestDetection100kSynthetic (NFR-008): detection over 100 000 synthetic books
// finishes within 2 s and grows the heap by at most 64 MiB.
func TestDetection100kSynthetic(t *testing.T) {
	perfOnly(t)
	pool := postgres.TestPool(t)
	ctx := context.Background()
	seed := seedDupLibrary(t, pool, "perf100k", 100000, dupRate)
	store := postgres.NewBookStore(pool)

	// Peak heap growth during the call. A tight GC target keeps uncollected
	// garbage from inflating the peak, so it approximates the live working set
	// of rows, groups and the dedup index.
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	runtime.GC()
	var before, ms runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	start := time.Now()
	page, err := duplicates.List(ctx, store, seed.lib, duplicates.ViewCandidates, duplicates.ConfidenceAll, 0, 50)
	took := time.Since(start)
	close(stop)
	<-done
	runtime.ReadMemStats(&ms)
	peak.Store(max(peak.Load(), ms.HeapAlloc))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	growth := int64(peak.Load()) - int64(before.HeapAlloc)
	after := ms
	t.Logf("detection 100k (%d groups): %v (budget <= 2s), peak heap growth %.1f MiB (budget <= 64 MiB), total alloc %.1f MiB",
		seed.groups, took, float64(growth)/(1<<20), float64(after.TotalAlloc-before.TotalAlloc)/(1<<20))
	if page.Total != seed.groups {
		t.Errorf("detected %d groups, want %d", page.Total, seed.groups)
	}
	if took > 2*time.Second {
		t.Errorf("detection took %v, want <= 2s (NFR-008)", took)
	}
	if growth > 64<<20 {
		t.Errorf("heap grew %d bytes, want <= 64 MiB", growth)
	}
}
