package enrich_test

// T033 (TDD red): bulk refresh (FR-021..FR-024): the enqueue transaction and
// the per-book ProcessItem. Real PostgreSQL (TestPool skips without
// TEST_DATABASE_URL), fake providers behind a real provider.Manager (breaker,
// limiter and normalisation are the production ones), no network.
//
// Ledger rows and proposals are written and read with plain SQL here so these
// tests exercise ProcessItem/StartRefresh and not the store stubs.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// rfProvider is a scriptable provider.Provider.
type rfProvider struct {
	id string

	mu       sync.Mutex
	searches int
	fetches  int
	search   func(ctx context.Context, q provider.Query) ([]provider.Candidate, error)
	cover    func() (io.ReadCloser, error) // nil: no cover (ErrNotFound)
	fetch    func(ctx context.Context, id string) (provider.Candidate, error)
}

func (p *rfProvider) ID() string { return p.id }

func (p *rfProvider) Search(ctx context.Context, q provider.Query, _ int) ([]provider.Candidate, error) {
	p.mu.Lock()
	p.searches++
	fn := p.search
	p.mu.Unlock()
	if fn == nil {
		return nil, nil
	}
	return fn(ctx, q)
}

func (p *rfProvider) Fetch(ctx context.Context, id string) (provider.Candidate, error) {
	p.mu.Lock()
	p.fetches++
	fn := p.fetch
	p.mu.Unlock()
	if fn == nil {
		return provider.Candidate{}, provider.ErrNotFound
	}
	return fn(ctx, id)
}

func (p *rfProvider) FetchCover(context.Context, provider.Candidate) (io.ReadCloser, error) {
	p.mu.Lock()
	fn := p.cover
	p.mu.Unlock()
	if fn == nil {
		return nil, provider.ErrNotFound
	}
	return fn()
}

func (p *rfProvider) calls() (searches, fetches int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.searches, p.fetches
}

// down makes every call fail like a 503.
func (p *rfProvider) down() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.search = func(context.Context, provider.Query) ([]provider.Candidate, error) {
		return nil, &provider.StatusError{Status: http.StatusServiceUnavailable}
	}
	p.fetch = func(context.Context, string) (provider.Candidate, error) {
		return provider.Candidate{}, &provider.StatusError{Status: http.StatusServiceUnavailable}
	}
}

// returns makes Search answer with the given candidates.
func (p *rfProvider) returns(cs ...provider.Candidate) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.search = func(context.Context, provider.Query) ([]provider.Candidate, error) { return cs, nil }
}

// rfCand builds a candidate; kv is group, value pairs (list groups use "|").
func rfCand(providerID, ext string, kv ...string) provider.Candidate {
	c := provider.NewCandidate(providerID, ext)
	for i := 0; i+1 < len(kv); i += 2 {
		g := metadata.Group(kv[i])
		if g == metadata.GroupAuthors || g == metadata.GroupCategories || g == metadata.GroupTags {
			c.SetList(g, strings.Split(kv[i+1], "|"))
		} else {
			c.Set(g, kv[i+1])
		}
	}
	return c
}

// rfQueue stands in for the River-backed queue: it creates the task row in the
// caller's transaction exactly like Projection.SubmitTx.
type rfQueue struct {
	tasks *postgres.TaskStore
	mu    sync.Mutex
	n     int
	last  enrich.RefreshRun
}

func (q *rfQueue) SubmitRefreshTx(ctx context.Context, tx pgx.Tx, lib *int64, run enrich.RefreshRun) (string, error) {
	q.mu.Lock()
	q.n++
	n := q.n
	q.last = run
	q.mu.Unlock()
	id := fmt.Sprintf("rf-q-%d", n)
	if err := q.tasks.CreateTx(ctx, tx, id, domain.TaskTypeMetadataRefresh, lib, int64(n)); err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			return "", enrich.ErrRefreshAlreadyRunning
		}
		return "", err
	}
	return id, nil
}

type rfEnv struct {
	pool   *pgxpool.Pool
	svc    *enrich.Service
	store  *postgres.BookStore
	events *fakeEvents
	queue  *rfQueue
	ol, gb *rfProvider
	reg    *provider.Registry
	lib    int64
	task   string
}

// newRFEnv wires a Service over real stores and two fake providers
// (openlibrary first, googlebooks second, like the shipped settings) and
// creates the active METADATA_REFRESH task "rf-run".
func newRFEnv(t *testing.T) *rfEnv {
	t.Helper()
	pool := postgres.TestPool(t)
	ctx := context.Background()
	libID, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	e := &rfEnv{
		pool: pool, store: postgres.NewBookStore(pool), events: &fakeEvents{}, lib: libID, task: "rf-run",
		ol: &rfProvider{id: provider.OpenLibrary}, gb: &rfProvider{id: provider.GoogleBooks},
	}
	fakes := map[string]*rfProvider{provider.OpenLibrary: e.ol, provider.GoogleBooks: e.gb}
	mgr := provider.NewManager(provider.ManagerOptions{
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
	e.reg, err = mgr.Registry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.queue = &rfQueue{tasks: postgres.NewTaskStore(pool)}
	e.svc = &enrich.Service{
		DB: postgres.NewDB(pool), Store: e.store, Events: e.events, Providers: mgr,
		Queue: e.queue, Ledger: postgres.NewRefreshLedger(pool), Proposals: postgres.NewProposalStore(pool),
	}
	e.newTask(t, e.task)
	return e
}

// newTask completes any active refresh task and creates a fresh active one.
func (e *rfEnv) newTask(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE tasks SET status = 'COMPLETED', finished_at = now()
		WHERE type = 'METADATA_REFRESH' AND status IN ('QUEUED','RUNNING')`); err != nil {
		t.Fatal(err)
	}
	if err := postgres.NewTaskStore(e.pool).Create(ctx, id, domain.TaskTypeMetadataRefresh, nil); err != nil {
		t.Fatal(err)
	}
	e.task = id
}

type rfBook struct {
	title, isbn, description, publisher string
	authors                             []string
}

// book inserts a book and a PENDING ledger row for the current task.
func (e *rfEnv) book(t *testing.T, b rfBook) int64 {
	t.Helper()
	ctx := context.Background()
	md := domain.BookMetadata{Title: b.title}
	if b.isbn != "" {
		md.ISBN13 = &b.isbn
	}
	if b.description != "" {
		md.Description = &b.description
	}
	if b.publisher != "" {
		md.Publisher = &b.publisher
	}
	id, err := e.store.InsertBook(ctx, postgres.NewBook{
		LibraryID: e.lib, Metadata: md, Authors: b.authors,
		Files: []postgres.NewFile{{SubPath: fmt.Sprintf("%s.epub", b.title), FileName: b.title + ".epub",
			FileType: domain.FileTypeEPUB, SizeBytes: 1, ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.pend(t, id)
	return id
}

func (e *rfEnv) pend(t *testing.T, bookID int64) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(),
		`INSERT INTO metadata_refresh_items (task_id, book_id) VALUES ($1, $2)
		 ON CONFLICT (task_id, book_id) DO UPDATE SET outcome = 'PENDING', finished_at = NULL`, e.task, bookID); err != nil {
		t.Fatal(err)
	}
}

func (e *rfEnv) process(t *testing.T, bookID int64, run enrich.RefreshRun) enrich.ItemResult {
	t.Helper()
	res, err := e.svc.ProcessItem(context.Background(), enrich.ItemInput{TaskID: e.task, BookID: bookID, Run: run, Registry: e.reg})
	if err != nil {
		t.Fatalf("ProcessItem: %v", err)
	}
	return res
}

func (e *rfEnv) outcome(t *testing.T, bookID int64) (outcome string, finished bool) {
	t.Helper()
	var at *time.Time
	if err := e.pool.QueryRow(context.Background(),
		`SELECT outcome, finished_at FROM metadata_refresh_items WHERE task_id = $1 AND book_id = $2`,
		e.task, bookID).Scan(&outcome, &at); err != nil {
		t.Fatalf("ledger row of book %d: %v", bookID, err)
	}
	return outcome, at != nil
}

func (e *rfEnv) state(t *testing.T, bookID int64) metadata.State {
	t.Helper()
	var st metadata.State
	err := postgres.NewDB(e.pool).WithTx(context.Background(), func(tx postgres.Tx) error {
		var err error
		st, err = e.store.ReadMetadataState(context.Background(), tx.Tx, bookID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

type rfProposal struct {
	id         int64
	taskID     *string
	provider   string
	externalID string
	score      int
	fields     string // jsonb text
	expiresIn  time.Duration
}

func (e *rfEnv) proposals(t *testing.T, bookID int64) []rfProposal {
	t.Helper()
	rows, err := e.pool.Query(context.Background(),
		`SELECT id, task_id, provider, external_id, match_score, fields::text, expires_at - now()
		   FROM metadata_proposals WHERE book_id = $1`, bookID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []rfProposal
	for rows.Next() {
		var p rfProposal
		if err := rows.Scan(&p.id, &p.taskID, &p.provider, &p.externalID, &p.score, &p.fields, &p.expiresIn); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func rfRun(mode metadata.Mode, review bool, threshold int) enrich.RefreshRun {
	return enrich.RefreshRun{Mode: mode, Review: review, AutoApplyThreshold: threshold}
}

func groupNames(gs []metadata.Group) []string {
	out := make([]string, len(gs))
	for i, g := range gs {
		out[i] = string(g)
	}
	slices.Sort(out)
	return out
}

// ---------------------------------------------------------------- StartRefresh

func (e *rfEnv) startBooks(t *testing.T, n int) []int64 {
	t.Helper()
	var ids []int64
	for i := range n {
		id, err := e.store.InsertBook(context.Background(), postgres.NewBook{
			LibraryID: e.lib, Metadata: domain.BookMetadata{Title: fmt.Sprintf("Book %d", i)},
			Files: []postgres.NewFile{{SubPath: fmt.Sprintf("s%d.epub", i), FileName: "s.epub", FileType: domain.FileTypeEPUB, SizeBytes: 1,
				ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}},
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func (e *rfEnv) clearTasks(t *testing.T) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM tasks`); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMetadataRefreshStartEnqueuesTaskAndLedgerAtomicallyAndRejectsASecond(t *testing.T) {
	e := newRFEnv(t)
	e.clearTasks(t)
	ids := e.startBooks(t, 3)
	admin := &domain.User{ID: 1, Admin: true}

	res, err := e.svc.StartRefresh(context.Background(), enrich.StartRefreshInput{
		User: admin, BookIDs: ids, Mode: metadata.ModeFillGaps,
	})
	if err != nil {
		t.Fatalf("StartRefresh: %v", err)
	}
	if res.TaskID == "" || res.ItemCount != 3 {
		t.Fatalf("result = %+v, want a task id and 3 items", res)
	}
	var typ, status string
	if err := e.pool.QueryRow(context.Background(), `SELECT type, status FROM tasks WHERE id = $1`, res.TaskID).Scan(&typ, &status); err != nil {
		t.Fatalf("task row: %v", err)
	}
	if typ != "METADATA_REFRESH" || status != "QUEUED" {
		t.Errorf("task = %s/%s, want METADATA_REFRESH/QUEUED", typ, status)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items WHERE task_id = $1 AND outcome = 'PENDING'`, res.TaskID); n != 3 {
		t.Errorf("PENDING ledger rows = %d, want 3", n)
	}

	// A second refresh while the first is queued or running is a 409 and leaves
	// no half-written task or ledger rows behind.
	_, err = e.svc.StartRefresh(context.Background(), enrich.StartRefreshInput{User: admin, BookIDs: ids[:2], Mode: metadata.ModeOverwrite})
	if !errors.Is(err, enrich.ErrRefreshAlreadyRunning) {
		t.Fatalf("second StartRefresh = %v, want ErrRefreshAlreadyRunning", err)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM tasks WHERE type = 'METADATA_REFRESH'`); n != 1 {
		t.Errorf("refresh tasks = %d, want 1", n)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items`); n != 3 {
		t.Errorf("ledger rows = %d after the rejected start, want still 3", n)
	}
}

func TestMetadataRefreshStartByLibraryAndVisibility(t *testing.T) {
	e := newRFEnv(t)
	e.clearTasks(t)
	ids := e.startBooks(t, 2)
	other, err := postgres.NewLibraryStore(e.pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: "other", Paths: []string{"/other"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := &domain.User{ID: 2, LibraryIDs: []int64{e.lib}}

	// An invisible library is not found, and writes nothing.
	_, err = e.svc.StartRefresh(context.Background(), enrich.StartRefreshInput{User: reader, LibraryID: &other, Mode: metadata.ModeFillGaps})
	if !errors.Is(err, enrich.ErrLibraryNotFound) {
		t.Fatalf("invisible library = %v, want ErrLibraryNotFound", err)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM tasks`); n != 0 {
		t.Errorf("tasks = %d after the failed start, want 0", n)
	}

	res, err := e.svc.StartRefresh(context.Background(), enrich.StartRefreshInput{User: reader, LibraryID: &e.lib, Mode: metadata.ModeFillGaps})
	if err != nil {
		t.Fatalf("StartRefresh(library): %v", err)
	}
	if res.ItemCount != int64(len(ids)) {
		t.Errorf("items = %d, want %d", res.ItemCount, len(ids))
	}
}

func TestMetadataRefreshStartRejectsBadScopeAndEmptyScope(t *testing.T) {
	e := newRFEnv(t)
	e.clearTasks(t)
	ids := e.startBooks(t, 1)
	hidden, err := postgres.NewLibraryStore(e.pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: "hidden", Paths: []string{"/h"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	hiddenBook, err := e.store.InsertBook(context.Background(), postgres.NewBook{
		LibraryID: hidden, Metadata: domain.BookMetadata{Title: "Hidden"},
		Files: []postgres.NewFile{{SubPath: "h.epub", FileName: "h.epub", FileType: domain.FileTypeEPUB, SizeBytes: 1, ModifiedAt: time.Now()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := &domain.User{ID: 2, LibraryIDs: []int64{e.lib}}

	cases := map[string]enrich.StartRefreshInput{
		"both bookIds and libraryId": {User: reader, BookIDs: ids, LibraryID: &e.lib, Mode: metadata.ModeFillGaps},
		"neither":                    {User: reader, Mode: metadata.ModeFillGaps},
		"only invisible ids":         {User: reader, BookIDs: []int64{hiddenBook}, Mode: metadata.ModeFillGaps},
		"unknown ids":                {User: reader, BookIDs: []int64{987654}, Mode: metadata.ModeFillGaps},
		"manual mode":                {User: reader, BookIDs: ids, Mode: metadata.ModeManual},
		"empty mode":                 {User: reader, BookIDs: ids},
	}
	for name, in := range cases {
		_, err := e.svc.StartRefresh(context.Background(), in)
		var ve *enrich.ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("%s: err = %v, want *ValidationError", name, err)
		}
	}
	if n := count(t, e.pool, `SELECT count(*) FROM tasks`) + count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items`); n != 0 {
		t.Errorf("rows written by rejected requests = %d, want 0", n)
	}
}

func TestMetadataRefreshStartReviewDefaultsPerModeAndSnapshot(t *testing.T) {
	e := newRFEnv(t)
	e.clearTasks(t)
	ids := e.startBooks(t, 1)
	yes, no := true, false
	prio := map[metadata.Group][]string{metadata.GroupDescription: {provider.GoogleBooks, provider.OpenLibrary}}

	cases := []struct {
		name       string
		mode       metadata.Mode
		review     *bool
		threshold  int
		wantReview bool
		wantThr    int
	}{
		{"fill gaps defaults to no review", metadata.ModeFillGaps, nil, 0, false, enrich.DefaultAutoApplyThreshold},
		{"overwrite defaults to review", metadata.ModeOverwrite, nil, 0, true, enrich.DefaultAutoApplyThreshold},
		{"fill gaps review forced on", metadata.ModeFillGaps, &yes, 65, true, 65},
		{"overwrite review forced off", metadata.ModeOverwrite, &no, 95, false, 95},
	}
	for _, c := range cases {
		res, err := e.svc.StartRefresh(context.Background(), enrich.StartRefreshInput{
			BookIDs: ids, Mode: c.mode, Review: c.review, AutoApplyThreshold: c.threshold,
			FieldPriority: prio, GenerateMissingCovers: true,
		})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if res.Run.Review != c.wantReview || res.Run.AutoApplyThreshold != c.wantThr || res.Run.Mode != c.mode {
			t.Errorf("%s: run = %+v", c.name, res.Run)
		}
		if got := e.queue.last; got.Review != c.wantReview || got.AutoApplyThreshold != c.wantThr ||
			!got.GenerateMissingCovers || !slices.Equal(got.FieldPriority[metadata.GroupDescription], prio[metadata.GroupDescription]) {
			t.Errorf("%s: enqueued run snapshot = %+v", c.name, got)
		}
		// Free the one-active-per-type slot for the next case.
		if _, err := e.pool.Exec(context.Background(), `UPDATE tasks SET status = 'COMPLETED', finished_at = now() WHERE id = $1`, res.TaskID); err != nil {
			t.Fatal(err)
		}
	}
}

// ---------------------------------------------------------------- ProcessItem

func TestMetadataRefreshItemAutoAppliesAtThresholdNonReview(t *testing.T) {
	e := newRFEnv(t)
	// Authorless: the score caps at 60 (A43), so the boundary is exact.
	id := e.book(t, rfBook{title: "Dune"})
	e.ol.returns(rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Spice.", "publisher", "Chilton"))

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 60))

	if res.Outcome != domain.RefreshApplied || res.MatchScore != 60 || res.Provider != provider.OpenLibrary || res.ExternalID != "OL1M" {
		t.Fatalf("result = %+v, want APPLIED at score 60 from openlibrary/OL1M (>= is inclusive)", res)
	}
	if res.LibraryID != e.lib || !slices.Equal(groupNames(res.Applied), []string{"description", "publisher"}) {
		t.Errorf("libraryId/applied = %d/%v", res.LibraryID, groupNames(res.Applied))
	}
	st := e.state(t, id)
	if st.Current[metadata.GroupDescription].Str != "Spice." || st.Sources[metadata.GroupDescription] != metadata.Provider(provider.OpenLibrary) {
		t.Errorf("description/source = %q/%v", st.Current[metadata.GroupDescription].Str, st.Sources[metadata.GroupDescription])
	}
	if st.Locked[metadata.GroupDescription] {
		t.Error("a provider apply must not lock the group")
	}
	var score *int16
	if err := e.pool.QueryRow(context.Background(), `SELECT match_score FROM book_metadata WHERE book_id = $1`, id).Scan(&score); err != nil || score == nil || *score != 60 {
		t.Errorf("book_metadata.match_score = %v (%v), want 60", score, err)
	}
	if o, fin := e.outcome(t, id); o != "APPLIED" || !fin {
		t.Errorf("ledger = %s finished=%v, want APPLIED finished", o, fin)
	}
	if n := len(e.proposals(t, id)); n != 0 {
		t.Errorf("proposals = %d, want 0 for an auto-applied book", n)
	}
	ids, err := e.store.ExternalIDs(context.Background(), e.pool, id)
	if err != nil || ids[provider.OpenLibrary] != "OL1M" {
		t.Errorf("external ids = %v (%v), want openlibrary=OL1M stored", ids, err)
	}
}

func TestMetadataRefreshItemBelowThresholdBecomesProposal(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	e.ol.returns(rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Spice."))

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 61)) // score is 60

	if res.Outcome != domain.RefreshProposed || res.ProposalID == 0 || res.MatchScore != 60 {
		t.Fatalf("result = %+v, want PROPOSED at score 60", res)
	}
	if st := e.state(t, id); st.Current[metadata.GroupDescription].Str != "" {
		t.Errorf("description = %q, a proposal must not change the book", st.Current[metadata.GroupDescription].Str)
	}
	ps := e.proposals(t, id)
	if len(ps) != 1 {
		t.Fatalf("proposals = %d, want 1", len(ps))
	}
	p := ps[0]
	if p.taskID == nil || *p.taskID != e.task || p.provider != provider.OpenLibrary || p.externalID != "OL1M" || p.score != 60 {
		t.Errorf("proposal = %+v", p)
	}
	if p.expiresIn < 29*24*time.Hour || p.expiresIn > 31*24*time.Hour {
		t.Errorf("expires in %s, want ~30 days (FR-027)", p.expiresIn)
	}
	for _, want := range []string{`"description"`, `"Spice."`, `"baseHash"`} {
		if !strings.Contains(p.fields, want) {
			t.Errorf("proposal fields %s lack %s", p.fields, want)
		}
	}
	if o, fin := e.outcome(t, id); o != "PROPOSED" || !fin {
		t.Errorf("ledger = %s finished=%v, want PROPOSED finished", o, fin)
	}
}

func TestMetadataRefreshItemReviewRunAlwaysProposesEvenAtScore100(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Fantastic Mr Fox", isbn: "9780140328721", authors: []string{"Roald Dahl"}})
	e.ol.returns(rfCand(provider.OpenLibrary, "OL2M", "title", "Fantastic Mr Fox", "isbn", "9780140328721",
		"authors", "Roald Dahl", "description", "A fox."))

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, true, 50))

	if res.Outcome != domain.RefreshProposed || res.MatchScore != 100 {
		t.Fatalf("result = %+v, want PROPOSED at 100 (review: nothing is auto-applied)", res)
	}
	if st := e.state(t, id); st.Current[metadata.GroupDescription].Str != "" {
		t.Error("a review run changed the book")
	}
}

func TestMetadataRefreshItemFillGapsKeepsValuesOverwriteReplacesThem(t *testing.T) {
	cand := func() provider.Candidate {
		return rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Spice.", "publisher", "Ace")
	}
	t.Run("fill gaps only fills the empty group", func(t *testing.T) {
		e := newRFEnv(t)
		id := e.book(t, rfBook{title: "Dune", publisher: "Old Pub"})
		e.ol.returns(cand())
		res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 50))
		st := e.state(t, id)
		if res.Outcome != domain.RefreshApplied || !slices.Equal(groupNames(res.Applied), []string{"description"}) {
			t.Fatalf("result = %+v, want APPLIED [description]", res)
		}
		if st.Current[metadata.GroupPublisher].Str != "Old Pub" {
			t.Errorf("publisher = %q, FILL_GAPS must keep a non-empty value", st.Current[metadata.GroupPublisher].Str)
		}
	})
	t.Run("overwrite replaces an embedded value", func(t *testing.T) {
		e := newRFEnv(t)
		id := e.book(t, rfBook{title: "Dune", publisher: "Old Pub"})
		e.ol.returns(cand())
		res := e.process(t, id, rfRun(metadata.ModeOverwrite, false, 50))
		st := e.state(t, id)
		if res.Outcome != domain.RefreshApplied || !slices.Equal(groupNames(res.Applied), []string{"description", "publisher"}) {
			t.Fatalf("result = %+v, want APPLIED [description publisher]", res)
		}
		if st.Current[metadata.GroupPublisher].Str != "Ace" || st.Sources[metadata.GroupPublisher] != metadata.Provider(provider.OpenLibrary) {
			t.Errorf("publisher/source = %q/%v", st.Current[metadata.GroupPublisher].Str, st.Sources[metadata.GroupPublisher])
		}
	})
}

func TestMetadataRefreshItemFullyLockedBookIsSkippedWithoutProviderCalls(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	if _, err := e.pool.Exec(context.Background(), `UPDATE book_metadata SET
		title_locked = true, subtitle_locked = true, authors_locked = true, description_locked = true,
		publisher_locked = true, published_date_locked = true, series_locked = true, isbn_locked = true,
		page_count_locked = true, language_locked = true, categories_locked = true, tags_locked = true,
		cover_locked = true WHERE book_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.ol.returns(rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Spice."))
	e.gb.returns(rfCand(provider.GoogleBooks, "g1", "title", "Dune"))

	res := e.process(t, id, rfRun(metadata.ModeOverwrite, false, 50))

	if res.Outcome != domain.RefreshSkippedLocked {
		t.Fatalf("outcome = %s, want SKIPPED_LOCKED", res.Outcome)
	}
	if s, f := e.ol.calls(); s+f != 0 {
		t.Errorf("openlibrary calls = %d/%d, a fully locked book must not touch providers", s, f)
	}
	if s, f := e.gb.calls(); s+f != 0 {
		t.Errorf("googlebooks calls = %d/%d, want none", s, f)
	}
	if o, fin := e.outcome(t, id); o != "SKIPPED_LOCKED" || !fin {
		t.Errorf("ledger = %s finished=%v", o, fin)
	}
}

func TestMetadataRefreshItemUnchangedWhenProviderAddsNothing(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune", description: "Spice."})
	e.ol.returns(rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Spice."))

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 50))

	if res.Outcome != domain.RefreshUnchanged {
		t.Fatalf("outcome = %s, want UNCHANGED", res.Outcome)
	}
	if n := len(e.proposals(t, id)); n != 0 {
		t.Errorf("proposals = %d, want 0", n)
	}
	if o, fin := e.outcome(t, id); o != "UNCHANGED" || !fin {
		t.Errorf("ledger = %s finished=%v", o, fin)
	}
}

func TestMetadataRefreshItemNoMatchWhenNoProviderHasTheBook(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Obscure Pamphlet"})

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 50))

	if res.Outcome != domain.RefreshNoMatch {
		t.Fatalf("outcome = %s, want NO_MATCH", res.Outcome)
	}
	if o, fin := e.outcome(t, id); o != "NO_MATCH" || !fin {
		t.Errorf("ledger = %s finished=%v", o, fin)
	}
}

func TestMetadataRefreshItemProviderFailureIsAnOutcomeNeverAnError(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	e.ol.down()
	e.gb.down()

	res, err := e.svc.ProcessItem(context.Background(), enrich.ItemInput{TaskID: e.task, BookID: id, Run: rfRun(metadata.ModeFillGaps, false, 50), Registry: e.reg})

	if err != nil {
		t.Fatalf("ProcessItem error = %v, a provider failure must not fail the item (FR-023)", err)
	}
	if res.Outcome != domain.RefreshProviderUnavailable {
		t.Fatalf("outcome = %s, want PROVIDER_UNAVAILABLE", res.Outcome)
	}
	if o, fin := e.outcome(t, id); o != "PROVIDER_UNAVAILABLE" || !fin {
		t.Errorf("ledger = %s finished=%v", o, fin)
	}
}

func TestMetadataRefreshItemOneProviderDownOtherStillApplies(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	e.ol.down()
	e.gb.returns(rfCand(provider.GoogleBooks, "g1", "title", "Dune", "description", "From Google."))

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 50))

	if res.Outcome != domain.RefreshApplied || res.Provider != provider.GoogleBooks {
		t.Fatalf("result = %+v, want APPLIED from googlebooks", res)
	}
	if st := e.state(t, id); st.Sources[metadata.GroupDescription] != metadata.Provider(provider.GoogleBooks) {
		t.Errorf("description source = %v", st.Sources[metadata.GroupDescription])
	}
}

func TestMetadataRefreshItemFieldPriorityChoosesProviderPerGroup(t *testing.T) {
	setup := func(t *testing.T) (*rfEnv, int64) {
		e := newRFEnv(t)
		id := e.book(t, rfBook{title: "Fantastic Mr Fox", isbn: "9780140328721", authors: []string{"Roald Dahl"}})
		e.ol.returns(rfCand(provider.OpenLibrary, "OL2M", "title", "Fantastic Mr Fox", "isbn", "9780140328721",
			"authors", "Roald Dahl", "description", "From Open Library."))
		e.gb.returns(rfCand(provider.GoogleBooks, "g2", "title", "Fantastic Mr Fox", "isbn", "9780140328721",
			"authors", "Roald Dahl", "description", "From Google."))
		return e, id
	}
	t.Run("default is the registry order", func(t *testing.T) {
		e, id := setup(t)
		e.process(t, id, rfRun(metadata.ModeFillGaps, false, 50))
		if got := e.state(t, id).Current[metadata.GroupDescription].Str; got != "From Open Library." {
			t.Errorf("description = %q, want the first provider's", got)
		}
	})
	t.Run("per-group override wins", func(t *testing.T) {
		e, id := setup(t)
		run := rfRun(metadata.ModeFillGaps, false, 50)
		run.FieldPriority = map[metadata.Group][]string{metadata.GroupDescription: {provider.GoogleBooks, provider.OpenLibrary}}
		e.process(t, id, run)
		st := e.state(t, id)
		if st.Current[metadata.GroupDescription].Str != "From Google." || st.Sources[metadata.GroupDescription] != metadata.Provider(provider.GoogleBooks) {
			t.Errorf("description/source = %q/%v, want Google's", st.Current[metadata.GroupDescription].Str, st.Sources[metadata.GroupDescription])
		}
	})
}

func TestMetadataRefreshItemFetchesStoredExternalIDBeforeSearching(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	if err := e.store.UpsertExternalID(context.Background(), e.pool, id, provider.OpenLibrary, "OL9M"); err != nil {
		t.Fatal(err)
	}
	e.ol.fetch = func(_ context.Context, ext string) (provider.Candidate, error) {
		if ext != "OL9M" {
			return provider.Candidate{}, provider.ErrNotFound
		}
		return rfCand(provider.OpenLibrary, "OL9M", "title", "Dune", "description", "By id."), nil
	}

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 50))

	if s, f := e.ol.calls(); f != 1 || s != 0 {
		t.Errorf("openlibrary searches/fetches = %d/%d, want 0/1 (stored id first, no search needed)", s, f)
	}
	if res.Outcome != domain.RefreshApplied || res.ExternalID != "OL9M" {
		t.Errorf("result = %+v, want APPLIED from OL9M", res)
	}
}

func TestMetadataRefreshItemInvalidProviderValuesAreDroppedNotFatal(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	c := rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Valid text.")
	c.Values[metadata.GroupLanguage] = metadata.StrValue("not a language!!")
	c.Values[metadata.GroupPageCount] = metadata.StrValue("many")
	c.Values[metadata.GroupPublisher] = metadata.StrValue(strings.Repeat("x", metadata.MaxShortText+50))
	e.ol.returns(c)

	res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 50))

	if res.Outcome != domain.RefreshApplied || !slices.Equal(groupNames(res.Applied), []string{"description"}) {
		t.Fatalf("result = %+v, want APPLIED with only the valid group", res)
	}
	st := e.state(t, id)
	if st.Current[metadata.GroupLanguage].Str != "" || st.Current[metadata.GroupPageCount].Str != "" || st.Current[metadata.GroupPublisher].Str != "" {
		t.Errorf("an invalid provider value was stored: lang=%q pages=%q publisher len=%d",
			st.Current[metadata.GroupLanguage].Str, st.Current[metadata.GroupPageCount].Str, len(st.Current[metadata.GroupPublisher].Str))
	}
}

func TestMetadataRefreshItemCancelledContextLeavesTheRowPending(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	started := make(chan struct{})
	e.ol.search = func(ctx context.Context, _ provider.Query) ([]provider.Candidate, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()

	_, err := e.svc.ProcessItem(ctx, enrich.ItemInput{TaskID: e.task, BookID: id, Run: rfRun(metadata.ModeFillGaps, false, 50), Registry: e.reg})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ProcessItem on a cancelled context = %v, want the context error", err)
	}
	if s, _ := e.ol.calls(); s != 1 {
		t.Fatalf("provider searches = %d, want the provider reached once", s)
	}
	if o, fin := e.outcome(t, id); o != "PENDING" || fin {
		t.Errorf("ledger = %s finished=%v, want PENDING (cancel is not a provider failure and must be redone on resume)", o, fin)
	}
}

func TestMetadataRefreshItemNewRunSupersedesTheBooksProposal(t *testing.T) {
	e := newRFEnv(t)
	id := e.book(t, rfBook{title: "Dune"})
	e.ol.returns(rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "First."))
	e.process(t, id, rfRun(metadata.ModeFillGaps, true, 50))
	first := e.proposals(t, id)
	if len(first) != 1 {
		t.Fatalf("proposals after run 1 = %d, want 1", len(first))
	}

	e.newTask(t, "rf-run-2")
	e.pend(t, id)
	e.ol.returns(rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Second."))
	e.process(t, id, rfRun(metadata.ModeFillGaps, true, 50))

	second := e.proposals(t, id)
	if len(second) != 1 {
		t.Fatalf("proposals after run 2 = %d, want exactly 1 per book", len(second))
	}
	if second[0].taskID == nil || *second[0].taskID != "rf-run-2" || !strings.Contains(second[0].fields, "Second.") || strings.Contains(second[0].fields, "First.") {
		t.Errorf("surviving proposal = %+v, want the newer run's", second[0])
	}
}

// ------------------------------------------------- provider cover on auto-apply (T069)

// rfCoverEnv adds a cover store and a provider that serves a PNG cover.
func rfCoverEnv(t *testing.T) *rfEnv {
	t.Helper()
	e := newRFEnv(t)
	store, err := cover.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Covers = store
	png := testPNG(t, 20, 30)
	e.ol.cover = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(png)), nil }
	e.ol.fetch = func(context.Context, string) (provider.Candidate, error) {
		return rfCand(provider.OpenLibrary, "OL1M", "title", "Dune"), nil
	}
	return e
}

func rfCoverCand() provider.Candidate {
	c := rfCand(provider.OpenLibrary, "OL1M", "title", "Dune", "description", "Spice.")
	c.CoverURL = "https://covers.openlibrary.org/b/id/1-L.jpg"
	return c
}

func TestMetadataRefreshItemAutoApplyFetchesProviderCover(t *testing.T) {
	run := rfRun(metadata.ModeFillGaps, false, 60)
	run.GenerateMissingCovers = true

	t.Run("empty cover is filled with PROVIDER provenance, lock untouched", func(t *testing.T) {
		e := rfCoverEnv(t)
		id := e.book(t, rfBook{title: "Dune"})
		e.ol.returns(rfCoverCand())
		res := e.process(t, id, run)
		st := e.state(t, id)
		if res.Outcome != domain.RefreshApplied || !slices.Equal(groupNames(res.Applied), []string{"cover", "description"}) {
			t.Fatalf("result = %+v, want APPLIED [cover description]", res)
		}
		if st.Current[metadata.GroupCover].IsEmpty() || st.Sources[metadata.GroupCover] != metadata.Provider(provider.OpenLibrary) || st.Locked[metadata.GroupCover] {
			t.Errorf("cover source/locked = %v/%v", st.Sources[metadata.GroupCover], st.Locked[metadata.GroupCover])
		}
	})

	t.Run("GENERATED placeholder is replaced", func(t *testing.T) {
		e := rfCoverEnv(t)
		id := e.book(t, rfBook{title: "Dune"})
		e.process(t, id, run) // first pass installs the placeholder only
		if got := e.state(t, id).Sources[metadata.GroupCover]; got != metadata.Generated {
			t.Fatalf("precondition: cover source = %v, want GENERATED", got)
		}
		e.pend(t, id)
		e.ol.returns(rfCoverCand())
		e.process(t, id, run)
		if got := e.state(t, id).Sources[metadata.GroupCover]; got != metadata.Provider(provider.OpenLibrary) {
			t.Errorf("cover source = %v, want PROVIDER:openlibrary", got)
		}
	})

	t.Run("locked cover is untouched and not fetched", func(t *testing.T) {
		e := rfCoverEnv(t)
		id := e.book(t, rfBook{title: "Dune"})
		if _, err := e.pool.Exec(context.Background(), `UPDATE book_metadata SET cover_locked = true WHERE book_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		e.ol.returns(rfCoverCand())
		res := e.process(t, id, run)
		st := e.state(t, id)
		if !st.Current[metadata.GroupCover].IsEmpty() || containsGroup(res.Applied, metadata.GroupCover) {
			t.Errorf("locked cover changed: %+v applied=%v", st.Sources[metadata.GroupCover], res.Applied)
		}
	})

	t.Run("MANUAL unlocked cover is never replaced, in either mode", func(t *testing.T) {
		for _, mode := range []metadata.Mode{metadata.ModeFillGaps, metadata.ModeOverwrite} {
			e := rfCoverEnv(t)
			id := e.book(t, rfBook{title: "Dune"})
			tgt := enrich.CoverTarget{BookID: id, LibraryID: e.lib}
			if _, err := e.svc.UploadCover(context.Background(), tgt, bytes.NewReader(testPNG(t, 10, 10))); err != nil {
				t.Fatal(err)
			}
			if _, err := e.pool.Exec(context.Background(), `UPDATE book_metadata SET cover_locked = false WHERE book_id = $1`, id); err != nil {
				t.Fatal(err)
			}
			e.ol.returns(rfCoverCand())
			r := rfRun(mode, false, 60)
			r.GenerateMissingCovers = true
			res := e.process(t, id, r)
			if got := e.state(t, id).Sources[metadata.GroupCover]; got != metadata.Manual || containsGroup(res.Applied, metadata.GroupCover) {
				t.Errorf("mode %s: cover source = %v applied=%v, want MANUAL untouched", mode, got, res.Applied)
			}
		}
	})

	t.Run("provider cover fetch failure never fails the item; the placeholder fills in", func(t *testing.T) {
		e := rfCoverEnv(t)
		e.ol.cover = nil // FetchCover: not found
		id := e.book(t, rfBook{title: "Dune"})
		e.ol.returns(rfCoverCand())
		res := e.process(t, id, run)
		if res.Outcome != domain.RefreshApplied || !slices.Equal(groupNames(res.Applied), []string{"cover", "description"}) {
			t.Fatalf("result = %+v, want APPLIED [cover description] (generated fallback)", res)
		}
		if got := e.state(t, id).Sources[metadata.GroupCover]; got != metadata.Generated {
			t.Errorf("cover source = %v, want GENERATED fallback", got)
		}
	})

	t.Run("cover fetch failure without generation leaves the cover empty", func(t *testing.T) {
		e := rfCoverEnv(t)
		e.ol.cover = nil
		id := e.book(t, rfBook{title: "Dune"})
		e.ol.returns(rfCoverCand())
		res := e.process(t, id, rfRun(metadata.ModeFillGaps, false, 60))
		if res.Outcome != domain.RefreshApplied || containsGroup(res.Applied, metadata.GroupCover) || !e.state(t, id).Current[metadata.GroupCover].IsEmpty() {
			t.Errorf("result = %+v, want APPLIED without cover", res)
		}
	})

	t.Run("generation runs only for books still without a cover", func(t *testing.T) {
		e := rfCoverEnv(t)
		id := e.book(t, rfBook{title: "Dune"})
		e.ol.returns(rfCoverCand())
		e.process(t, id, run)
		if got := e.state(t, id).Sources[metadata.GroupCover]; got.Kind == metadata.KindGenerated {
			t.Errorf("cover source = %v, a provider cover must win over the placeholder", got)
		}
	})

	t.Run("review run proposes the cover URL and fetches nothing", func(t *testing.T) {
		e := rfCoverEnv(t)
		id := e.book(t, rfBook{title: "Dune"})
		e.ol.returns(rfCoverCand())
		r := rfRun(metadata.ModeFillGaps, true, 60)
		res := e.process(t, id, r)
		if res.Outcome != domain.RefreshProposed || !e.state(t, id).Current[metadata.GroupCover].IsEmpty() {
			t.Errorf("result = %+v, want PROPOSED with no cover written", res)
		}
		if _, fetches := e.ol.calls(); fetches != 0 {
			t.Errorf("provider fetches = %d, a review run must not fetch covers", fetches)
		}
	})

	t.Run("overwrite replaces an unlocked provider cover", func(t *testing.T) {
		e := rfCoverEnv(t)
		id := e.book(t, rfBook{title: "Dune"})
		if _, err := e.svc.FetchProviderCover(context.Background(), enrich.CoverTarget{BookID: id, LibraryID: e.lib}, provider.OpenLibrary, "OL0M"); err != nil {
			t.Fatal(err)
		}
		before := e.state(t, id).Current[metadata.GroupCover]
		e.ol.returns(rfCoverCand())
		png := testPNG(t, 40, 60)
		e.ol.cover = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(png)), nil }
		res := e.process(t, id, rfRun(metadata.ModeOverwrite, false, 60))
		if !containsGroup(res.Applied, metadata.GroupCover) || reflect.DeepEqual(before, e.state(t, id).Current[metadata.GroupCover]) {
			t.Errorf("result = %+v, want the provider cover replaced under OVERWRITE", res)
		}
	})
}
