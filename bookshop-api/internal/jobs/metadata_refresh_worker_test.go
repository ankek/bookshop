package jobs_test

// T033 (TDD red): the METADATA_REFRESH job (FR-021..FR-025, SC-003; A15, A35,
// A38, A41). Real PostgreSQL and River; fake providers behind a real
// provider.Manager; no network. Each top-level test owns one live service
// (a second one in the same test would steal the first one's job); the cancel
// test restarts its service on purpose, after shutting the first one down.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	mrWait = 60 * time.Second
	mrPoll = 50 * time.Millisecond
)

// mrProvider is a scriptable provider.Provider.
type mrProvider struct {
	id string

	mu       sync.Mutex
	searches int
	search   func(ctx context.Context, q provider.Query) ([]provider.Candidate, error)
}

func (p *mrProvider) ID() string { return p.id }
func (p *mrProvider) Search(ctx context.Context, q provider.Query, _ int) ([]provider.Candidate, error) {
	p.mu.Lock()
	p.searches++
	fn := p.search
	p.mu.Unlock()
	if fn == nil {
		return nil, nil
	}
	return fn(ctx, q)
}
func (p *mrProvider) Fetch(context.Context, string) (provider.Candidate, error) {
	return provider.Candidate{}, provider.ErrNotFound
}
func (p *mrProvider) FetchCover(context.Context, provider.Candidate) (io.ReadCloser, error) {
	return nil, provider.ErrNotFound
}
func (p *mrProvider) searchCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.searches
}
func (p *mrProvider) set(fn func(ctx context.Context, q provider.Query) ([]provider.Candidate, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.search = fn
}

// mrFound answers every search with a title-exact candidate carrying a
// description derived from the title: an authorless book scores 60 (A43).
func mrFound(id string) func(context.Context, provider.Query) ([]provider.Candidate, error) {
	return func(_ context.Context, q provider.Query) ([]provider.Candidate, error) {
		c := provider.NewCandidate(id, "ext-"+q.Title)
		c.Set(metadata.GroupTitle, q.Title)
		c.Set(metadata.GroupDescription, "About "+q.Title)
		return []provider.Candidate{c}, nil
	}
}

func mrStatus(code int) func(context.Context, provider.Query) ([]provider.Candidate, error) {
	return func(context.Context, provider.Query) ([]provider.Candidate, error) {
		return nil, &provider.StatusError{Status: code}
	}
}

// mrClock is a fake provider.Clock: After advances time instead of sleeping and
// records each requested delay.
type mrClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
	// onBreakerWait, when set, runs (once per long wait) before After returns.
	onBreakerWait func()
}

func (c *mrClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mrClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = append(c.waits, d)
	c.now = c.now.Add(d)
	if d >= time.Minute && c.onBreakerWait != nil {
		c.onBreakerWait()
	}
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

// breakerWaits counts the delays long enough to be a circuit-breaker wait
// (limiter waits are milliseconds).
func (c *mrClock) breakerWaits() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, d := range c.waits {
		if d >= time.Minute {
			n++
		}
	}
	return n
}

type mrEvents struct {
	mu  sync.Mutex
	ids []int64
}

func (e *mrEvents) BooksUpdated(_ context.Context, _ int64, ids ...int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ids = append(e.ids, ids...)
}
func (e *mrEvents) got() []int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := slices.Clone(e.ids)
	slices.Sort(out)
	return out
}

type mrEnv struct {
	pool   *pgxpool.Pool
	enr    *enrich.Service
	svc    *jobs.RiverService
	ol, gb *mrProvider
	clock  *mrClock
	events *mrEvents
	lib    int64
	books  []int64
	titles []string
}

var mrAdmin = &domain.User{ID: 1, Admin: true}

// newMREnv seeds a library with n authorless books ("Book 00", ...) and builds
// (but does not start) the service.
func newMREnv(t *testing.T, n int) *mrEnv {
	t.Helper()
	pool := postgres.TestPool(t)
	ctx := context.Background()
	lib, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "mr", Paths: []string{"/mr"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	e := &mrEnv{
		pool: pool, lib: lib, events: &mrEvents{},
		ol: &mrProvider{id: provider.OpenLibrary}, gb: &mrProvider{id: provider.GoogleBooks},
		clock: &mrClock{now: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)},
	}
	store := postgres.NewBookStore(pool)
	for i := range n {
		title := fmt.Sprintf("Book %02d", i)
		id, err := store.InsertBook(ctx, postgres.NewBook{
			LibraryID: lib, Metadata: domain.BookMetadata{Title: title},
			Files: []postgres.NewFile{{SubPath: title + ".epub", FileName: title + ".epub", FileType: domain.FileTypeEPUB,
				SizeBytes: 1, ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}},
		})
		if err != nil {
			t.Fatal(err)
		}
		e.books, e.titles = append(e.books, id), append(e.titles, title)
	}
	e.build(t)
	return e
}

// build creates the Service and RiverService (not started) over e.pool.
func (e *mrEnv) build(t *testing.T) {
	t.Helper()
	fakes := map[string]*mrProvider{provider.OpenLibrary: e.ol, provider.GoogleBooks: e.gb}
	mgr := provider.NewManager(provider.ManagerOptions{
		Clock: e.clock,
		Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) {
			return provider.Settings{Providers: []provider.ProviderSettings{
				{ID: provider.OpenLibrary, Enabled: true, RateLimitPerSec: 10},
				{ID: provider.GoogleBooks, Enabled: true, RateLimitPerSec: 10},
			}}, nil
		}),
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: func(provider.ProviderSettings, *http.Client) (provider.Provider, error) {
				return fakes[provider.OpenLibrary], nil
			},
			provider.GoogleBooks: func(provider.ProviderSettings, *http.Client) (provider.Provider, error) {
				return fakes[provider.GoogleBooks], nil
			},
		},
	})
	ledger, proposals := postgres.NewRefreshLedger(e.pool), postgres.NewProposalStore(e.pool)
	e.enr = &enrich.Service{
		DB: postgres.NewDB(e.pool), Store: postgres.NewBookStore(e.pool), Events: e.events, Providers: mgr,
		Ledger: ledger, Proposals: proposals,
	}
	svc, err := jobs.New(jobs.Config{
		Pool: e.pool, Tasks: postgres.NewTaskStore(e.pool),
		RegisterWorkers: func(w *river.Workers, d jobs.Deps) error {
			return jobs.RegisterMetadataRefreshWorker(w, d, jobs.MetadataRefreshDeps{
				Service: e.enr, Ledger: ledger, Proposals: proposals, Events: e.events, Clock: e.clock,
			})
		},
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}
	e.svc = svc
	e.enr.Queue = jobs.NewMetadataRefreshQueue(svc.Projection())
}

func (e *mrEnv) start(t *testing.T) {
	t.Helper()
	if err := e.svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.svc.Shutdown(ctx)
	})
}

// restart is a process restart: stop the service, build a new one, start it.
func (e *mrEnv) restart(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := e.svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	e.build(t)
	e.start(t)
}

func mrFillGaps(threshold int) enrich.StartRefreshInput {
	return enrich.StartRefreshInput{User: mrAdmin, Mode: metadata.ModeFillGaps, AutoApplyThreshold: threshold}
}

func (e *mrEnv) startRun(t *testing.T, in enrich.StartRefreshInput) enrich.StartRefreshResult {
	t.Helper()
	in.LibraryID = &e.lib
	res, err := e.enr.StartRefresh(context.Background(), in)
	if err != nil {
		t.Fatalf("StartRefresh: %v", err)
	}
	return res
}

func (e *mrEnv) taskStatus(t *testing.T, id string) (status string, processed, total int64) {
	t.Helper()
	if err := e.pool.QueryRow(context.Background(),
		`SELECT status, processed, total FROM tasks WHERE id = $1`, id).Scan(&status, &processed, &total); err != nil {
		t.Fatalf("task %s: %v", id, err)
	}
	return status, processed, total
}

func (e *mrEnv) waitStatus(t *testing.T, id string, want ...string) string {
	t.Helper()
	deadline := time.Now().Add(mrWait)
	for time.Now().Before(deadline) {
		if s, _, _ := e.taskStatus(t, id); slices.Contains(want, s) {
			return s
		}
		time.Sleep(mrPoll)
	}
	s, p, tot := e.taskStatus(t, id)
	t.Fatalf("task %s: status %s (processed %d/%d) after %s, want one of %v", id, s, p, tot, mrWait, want)
	return s
}

func (e *mrEnv) outcomes(t *testing.T, taskID string) map[int64]string {
	t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT book_id, outcome FROM metadata_refresh_items WHERE task_id = $1`, taskID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var o string
		if err := rows.Scan(&id, &o); err != nil {
			t.Fatal(err)
		}
		out[id] = o
	}
	return out
}

func tally(m map[int64]string) map[string]int {
	out := map[string]int{}
	for _, o := range m {
		out[o]++
	}
	return out
}

func (e *mrEnv) n(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ------------------------------------------------------------------ enqueue

func TestMetadataRefreshEnqueueWritesTaskLedgerAndJobInOneTransaction(t *testing.T) {
	e := newMREnv(t, 4) // service built, deliberately NOT started: nothing consumes the job

	res := e.startRun(t, mrFillGaps(60))

	if res.ItemCount != 4 {
		t.Fatalf("items = %d, want 4", res.ItemCount)
	}
	var jobID *int64
	var status, typ string
	if err := e.pool.QueryRow(context.Background(), `SELECT status, type, job_id FROM tasks WHERE id = $1`, res.TaskID).Scan(&status, &typ, &jobID); err != nil {
		t.Fatalf("task: %v", err)
	}
	if status != "QUEUED" || typ != "METADATA_REFRESH" || jobID == nil {
		t.Fatalf("task = %s/%s job=%v, want QUEUED METADATA_REFRESH with a job", status, typ, jobID)
	}
	if n := e.n(t, `SELECT count(*) FROM river_job WHERE id = $1 AND kind = 'metadata_refresh'`, *jobID); n != 1 {
		t.Errorf("river job %d of kind metadata_refresh = %d, want 1", *jobID, n)
	}
	if got := tally(e.outcomes(t, res.TaskID)); got["PENDING"] != 4 || len(got) != 1 {
		t.Errorf("ledger = %v, want 4 PENDING", got)
	}

	// The second refresh is a 409 and leaves no job, task or ledger row behind.
	_, err := e.enr.StartRefresh(context.Background(), enrich.StartRefreshInput{User: mrAdmin, LibraryID: &e.lib, Mode: metadata.ModeOverwrite})
	if !errors.Is(err, enrich.ErrRefreshAlreadyRunning) {
		t.Fatalf("second StartRefresh = %v, want ErrRefreshAlreadyRunning", err)
	}
	if n := e.n(t, `SELECT count(*) FROM river_job WHERE kind = 'metadata_refresh'`); n != 1 {
		t.Errorf("metadata_refresh jobs = %d after the 409, want 1 (rolled back)", n)
	}
	if n := e.n(t, `SELECT count(*) FROM tasks WHERE type = 'METADATA_REFRESH'`); n != 1 {
		t.Errorf("refresh tasks = %d after the 409, want 1", n)
	}
	if n := e.n(t, `SELECT count(*) FROM metadata_refresh_items`); n != 4 {
		t.Errorf("ledger rows = %d after the 409, want 4", n)
	}
}

// -------------------------------------------------------------------- run

func TestMetadataRefreshWorkerProcessesEveryItemAndCompletes(t *testing.T) {
	e := newMREnv(t, 5)
	e.ol.set(mrFound(provider.OpenLibrary))
	e.start(t)

	res := e.startRun(t, mrFillGaps(60))
	e.waitStatus(t, res.TaskID, "COMPLETED")

	status, processed, total := e.taskStatus(t, res.TaskID)
	if status != "COMPLETED" || processed != 5 || total != 5 {
		t.Errorf("task = %s processed %d total %d, want COMPLETED 5/5", status, processed, total)
	}
	if got := tally(e.outcomes(t, res.TaskID)); got["APPLIED"] != 5 || len(got) != 1 {
		t.Errorf("ledger = %v, want 5 APPLIED", got)
	}
	if n := e.n(t, `SELECT count(*) FROM book_metadata WHERE description LIKE 'About Book %'`); n != 5 {
		t.Errorf("books with the provider description = %d, want 5", n)
	}
	if got := e.events.got(); !slices.Equal(got, e.books) {
		t.Errorf("announced book ids = %v, want all %v (batched book-update pushes, FR-025)", got, e.books)
	}
}

func TestMetadataRefreshWorkerRecordsEachOutcomeAndProviderFailureNeverFailsTheRun(t *testing.T) {
	e := newMREnv(t, 6)
	title := func(i int) string { return e.titles[i] }
	// 0 found -> APPLIED, 1 no hit -> NO_MATCH, 2 fully locked -> SKIPPED_LOCKED,
	// 3 every provider fails -> PROVIDER_UNAVAILABLE, 4 nothing new -> UNCHANGED,
	// 5 weak match -> PROPOSED.
	if _, err := e.pool.Exec(context.Background(), `UPDATE book_metadata SET
		title_locked = true, subtitle_locked = true, authors_locked = true, description_locked = true,
		publisher_locked = true, published_date_locked = true, series_locked = true, isbn_locked = true,
		page_count_locked = true, language_locked = true, categories_locked = true, tags_locked = true,
		cover_locked = true WHERE book_id = $1`, e.books[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE book_metadata SET description = 'About '||title WHERE book_id = $1`, e.books[4]); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*mrProvider{e.ol, e.gb} {
		id := p.id
		p.set(func(ctx context.Context, q provider.Query) ([]provider.Candidate, error) {
			switch q.Title {
			case title(1):
				return nil, nil
			case title(3):
				return nil, &provider.StatusError{Status: http.StatusServiceUnavailable}
			case title(5):
				c := provider.NewCandidate(id, "weak")
				c.Set(metadata.GroupTitle, q.Title+" Prime")
				c.Set(metadata.GroupDescription, "Weak match")
				return []provider.Candidate{c}, nil
			}
			return mrFound(id)(ctx, q)
		})
	}
	e.start(t)

	res := e.startRun(t, mrFillGaps(60))
	e.waitStatus(t, res.TaskID, "COMPLETED", "FAILED")

	if status, processed, total := e.taskStatus(t, res.TaskID); status != "COMPLETED" || processed != 6 || total != 6 {
		t.Fatalf("task = %s %d/%d, want COMPLETED 6/6 (a provider failure never fails the run, FR-023)", status, processed, total)
	}
	want := []string{"APPLIED", "NO_MATCH", "SKIPPED_LOCKED", "PROVIDER_UNAVAILABLE", "UNCHANGED", "PROPOSED"}
	got := e.outcomes(t, res.TaskID)
	for i, w := range want {
		if got[e.books[i]] != w {
			t.Errorf("book %d (%s) outcome = %q, want %q", i, e.titles[i], got[e.books[i]], w)
		}
	}
	if n := e.n(t, `SELECT count(*) FROM metadata_proposals WHERE book_id = $1`, e.books[5]); n != 1 {
		t.Errorf("proposals for the weak match = %d, want 1", n)
	}
}

func TestMetadataRefreshWorkerSkipsLedgerRowsThatAreAlreadyDone(t *testing.T) {
	e := newMREnv(t, 6)
	e.ol.set(mrFound(provider.OpenLibrary))
	res := e.startRun(t, mrFillGaps(60)) // queued, service not started yet
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE metadata_refresh_items SET outcome = 'APPLIED', finished_at = now() WHERE task_id = $1 AND book_id = ANY($2)`,
		res.TaskID, e.books[:3]); err != nil {
		t.Fatal(err)
	}

	e.start(t)
	e.waitStatus(t, res.TaskID, "COMPLETED")

	if got := e.ol.searchCount(); got != 3 {
		t.Errorf("provider searches = %d, want 3: completed items are never redone (FR-024)", got)
	}
	if got := tally(e.outcomes(t, res.TaskID)); got["APPLIED"] != 6 || len(got) != 1 {
		t.Errorf("ledger = %v, want 6 APPLIED", got)
	}
	if _, processed, total := e.taskStatus(t, res.TaskID); processed != 6 || total != 6 {
		t.Errorf("progress = %d/%d, want 6/6 counting the items done before the restart", processed, total)
	}
}

func TestMetadataRefreshWorkerWaitsOnOpenBreakersThenEndsRemainingItemsUnavailable(t *testing.T) { // A41
	e := newMREnv(t, 6)
	e.ol.set(mrStatus(http.StatusTooManyRequests)) // any 429 opens a breaker at once
	e.gb.set(mrStatus(http.StatusTooManyRequests))
	e.start(t)

	res := e.startRun(t, mrFillGaps(60))
	e.waitStatus(t, res.TaskID, "COMPLETED", "FAILED")

	if status, _, _ := e.taskStatus(t, res.TaskID); status != "COMPLETED" {
		t.Fatalf("task = %s, want COMPLETED: quota exhaustion must end the run, not fail or hang it", status)
	}
	if got := tally(e.outcomes(t, res.TaskID)); got["PROVIDER_UNAVAILABLE"] != 6 || len(got) != 1 {
		t.Errorf("ledger = %v, want all 6 PROVIDER_UNAVAILABLE and none PENDING", got)
	}
	if w := e.clock.breakerWaits(); w != 3 {
		t.Errorf("breaker waits = %d, want exactly 3 consecutive full-open waits before giving up (A41)", w)
	}
	for _, p := range []*mrProvider{e.ol, e.gb} {
		if n := p.searchCount(); n < 1 || n > 4 {
			t.Errorf("%s searches = %d, want 1..4: open breakers must stop the calls, only half-open probes get through", p.id, n)
		}
	}
}

func TestMetadataRefreshWorkerResumesAfterAnOpenBreakerHealsAndResetsTheWaitCount(t *testing.T) { // A41
	e := newMREnv(t, 5)
	var mu sync.Mutex
	failing := true
	healthy := mrFound(provider.OpenLibrary)
	e.ol.set(func(ctx context.Context, q provider.Query) ([]provider.Candidate, error) {
		mu.Lock()
		f := failing
		mu.Unlock()
		if f {
			return nil, &provider.StatusError{Status: http.StatusTooManyRequests}
		}
		return healthy(ctx, q)
	})
	e.gb.set(mrStatus(http.StatusTooManyRequests))
	// The first breaker wait is the moment the quota "comes back".
	e.clock.onBreakerWait = func() {
		mu.Lock()
		failing = false
		mu.Unlock()
	}
	e.start(t)

	res := e.startRun(t, mrFillGaps(60))
	e.waitStatus(t, res.TaskID, "COMPLETED", "FAILED")

	got := tally(e.outcomes(t, res.TaskID))
	if got["APPLIED"] == 0 {
		t.Errorf("ledger = %v, want items applied after the provider recovered", got)
	}
	if got["PENDING"] != 0 {
		t.Errorf("ledger = %v, want nothing left PENDING", got)
	}
}

func TestMetadataRefreshWorkerCancelKeepsPendingRowsAndIsNotResumedAfterRestart(t *testing.T) { // A15, A35
	e := newMREnv(t, 10)
	release := make(chan struct{})
	blocked := make(chan struct{})
	var once sync.Once
	var calls int
	var cmu sync.Mutex
	found := mrFound(provider.OpenLibrary)
	e.ol.set(func(ctx context.Context, q provider.Query) ([]provider.Candidate, error) {
		cmu.Lock()
		calls++
		n := calls
		cmu.Unlock()
		if n == 3 {
			once.Do(func() { close(blocked) })
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
			}
		}
		return found(ctx, q)
	})
	e.start(t)

	res := e.startRun(t, mrFillGaps(60))
	select {
	case <-blocked:
	case <-time.After(mrWait):
		t.Fatal("the run never reached its third item")
	}
	if !e.svc.Cancel(context.Background(), res.TaskID) {
		t.Fatal("Cancel found no running task")
	}
	e.waitStatus(t, res.TaskID, "CANCELLED")

	after := tally(e.outcomes(t, res.TaskID))
	if after["PENDING"] < 7 {
		t.Fatalf("ledger = %v, want the unprocessed items left PENDING under the CANCELLED task", after)
	}
	callsAtCancel := e.ol.searchCount()

	// A restart must not resume a cancelled run.
	close(release)
	e.restart(t)
	time.Sleep(3 * time.Second)
	if status, _, _ := e.taskStatus(t, res.TaskID); status != "CANCELLED" {
		t.Errorf("task = %s after restart, want CANCELLED", status)
	}
	if got := tally(e.outcomes(t, res.TaskID)); got["PENDING"] != after["PENDING"] {
		t.Errorf("PENDING rows %d -> %d across the restart, want unchanged", after["PENDING"], got["PENDING"])
	}
	if n := e.ol.searchCount(); n != callsAtCancel {
		t.Errorf("provider searches %d -> %d after restart, a cancelled run must not run again", callsAtCancel, n)
	}
}

func TestMetadataRefreshWorkerPurgesExpiredProposalsAtRunStart(t *testing.T) { // FR-027
	e := newMREnv(t, 2)
	e.ol.set(mrFound(provider.OpenLibrary))
	// Two expired proposals and one live one, on books that are not part of the run.
	ctx := context.Background()
	store := postgres.NewBookStore(e.pool)
	var extra []int64
	for i := range 3 {
		id, err := store.InsertBook(ctx, postgres.NewBook{
			LibraryID: e.lib, Metadata: domain.BookMetadata{Title: fmt.Sprintf("Old %d", i)},
			Files: []postgres.NewFile{{SubPath: fmt.Sprintf("old%d.epub", i), FileName: "o.epub", FileType: domain.FileTypeEPUB, SizeBytes: 1, ModifiedAt: time.Now()}},
		})
		if err != nil {
			t.Fatal(err)
		}
		extra = append(extra, id)
	}
	for i, id := range extra {
		interval := "-1 day"
		if i == 2 {
			interval = "10 days"
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO metadata_proposals (book_id, provider, external_id, match_score, fields, expires_at)
			VALUES ($1, 'openlibrary', 'x', 70, '{}'::jsonb, now() + $2::interval)`, id, interval); err != nil {
			t.Fatal(err)
		}
	}
	e.start(t)

	res := e.startRun(t, mrFillGaps(60))
	e.waitStatus(t, res.TaskID, "COMPLETED")

	if n := e.n(t, `SELECT count(*) FROM metadata_proposals WHERE expires_at < now()`); n != 0 {
		t.Errorf("expired proposals left = %d, want 0 (purged at run start)", n)
	}
	if n := e.n(t, `SELECT count(*) FROM metadata_proposals WHERE book_id = $1`, extra[2]); n != 1 {
		t.Errorf("live proposal rows = %d, want it kept", n)
	}
}
