package jobs_test

// T033 (TDD red): crash/restart durability of a metadata refresh (SC-003,
// FR-024; modelled on crash_test.go).
//
// A child server process (the shared TestCrashChild entrypoint in refresh mode)
// runs a refresh over a 200-book library with a fake provider that logs every
// search to a file, and is SIGKILLed mid-run. A second child starts against the
// same database; the startup reconciler plus the resume ledger must finish the
// run, redoing at most the one in-flight book: the call log shows at most one
// title searched twice.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
	refreshCrashBooks = 200
	refreshCrashDelay = 25 // ms per provider call: ~5 s for the whole run
	refreshCrashWait  = 120 * time.Second
)

// crashProvider is the fake provider of the crash children: it appends the
// searched title to a log file (one write per call, so a kill never tears a
// line) and answers with a title-exact candidate after a short delay.
type crashProvider struct {
	id    string
	log   string
	delay time.Duration
}

func (p *crashProvider) ID() string { return p.id }
func (p *crashProvider) Search(ctx context.Context, q provider.Query, _ int) ([]provider.Candidate, error) {
	f, err := os.OpenFile(p.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	_, werr := f.WriteString(q.Title + "\n")
	_ = f.Close()
	if werr != nil {
		return nil, werr
	}
	select {
	case <-time.After(p.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c := provider.NewCandidate(p.id, "ext-"+q.Title)
	c.Set(metadata.GroupTitle, q.Title)
	c.Set(metadata.GroupDescription, "About "+q.Title)
	return []provider.Candidate{c}, nil
}
func (p *crashProvider) Fetch(context.Context, string) (provider.Candidate, error) {
	return provider.Candidate{}, provider.ErrNotFound
}
func (p *crashProvider) FetchCover(context.Context, provider.Candidate) (io.ReadCloser, error) {
	return nil, provider.ErrNotFound
}

// runRefreshCrashChild is the refresh-mode body of TestCrashChild: build the
// jobs service with the refresh worker, start it, optionally submit the run,
// then block until killed.
func runRefreshCrashChild(ctx context.Context, pool *pgxpool.Pool, fatal func(format string, args ...any)) {
	delayMS, _ := strconv.Atoi(os.Getenv(envItemDelay))
	fake := &crashProvider{id: provider.OpenLibrary, log: os.Getenv(envCallLog), delay: time.Duration(delayMS) * time.Millisecond}
	mgr := provider.NewManager(provider.ManagerOptions{
		Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) {
			return provider.Settings{Providers: []provider.ProviderSettings{
				{ID: provider.OpenLibrary, Enabled: true, RateLimitPerSec: 10},
				{ID: provider.GoogleBooks, Enabled: false, RateLimitPerSec: 10},
			}}, nil
		}),
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: func(provider.ProviderSettings, *http.Client) (provider.Provider, error) { return fake, nil },
			provider.GoogleBooks: func(provider.ProviderSettings, *http.Client) (provider.Provider, error) {
				return &crashProvider{id: provider.GoogleBooks, log: os.DevNull}, nil
			},
		},
	})
	ledger, proposals := postgres.NewRefreshLedger(pool), postgres.NewProposalStore(pool)
	enr := &enrich.Service{
		DB: postgres.NewDB(pool), Store: postgres.NewBookStore(pool), Providers: mgr, Ledger: ledger, Proposals: proposals,
	}
	svc, err := jobs.New(jobs.Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool),
		RegisterWorkers: func(w *river.Workers, d jobs.Deps) error {
			return jobs.RegisterMetadataRefreshWorker(w, d, jobs.MetadataRefreshDeps{
				Service: enr, Ledger: ledger, Proposals: proposals,
			})
		},
	})
	if err != nil {
		fatal("build refresh service: %v", err)
	}
	enr.Queue = jobs.NewMetadataRefreshQueue(svc.Projection())
	if err := svc.Start(ctx); err != nil {
		fatal("Start: %v", err)
	}

	if os.Getenv(envSubmit) == "1" {
		libID, err := strconv.ParseInt(os.Getenv(envLibraryID), 10, 64)
		if err != nil {
			fatal("bad library id: %v", err)
		}
		res, err := enr.StartRefresh(ctx, enrich.StartRefreshInput{
			User: &domain.User{ID: 1, Admin: true}, LibraryID: &libID,
			Mode: metadata.ModeFillGaps, AutoApplyThreshold: 60,
		})
		if err != nil {
			fatal("StartRefresh: %v", err)
		}
		fmt.Fprintf(os.Stderr, "CHILD submitted refresh %s with %d items\n", res.TaskID, res.ItemCount)
	}
	fmt.Fprintln(os.Stderr, "CHILD READY")
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Minute): // safety net against orphaning
	}
}

// startRefreshCrashChild re-executes the test binary as the refresh server.
func startRefreshCrashChild(t *testing.T, libID int64, callLog string, submit bool) *crashChild {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.v", "-test.timeout=15m")
	cmd.Env = append(os.Environ(),
		envChild+"=1",
		envMode+"=refresh",
		envSubmit+"="+boolStr(submit),
		envLibraryID+"="+strconv.FormatInt(libID, 10),
		envCallLog+"="+callLog,
		envItemDelay+"="+strconv.Itoa(refreshCrashDelay),
	)
	c := &crashChild{cmd: cmd, done: make(chan struct{}), stderr: &syncBuf{}}
	cmd.Stderr = c.stderr
	cmd.Stdout = c.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-c.done
	})
	return c
}

func TestMetadataRefreshCrashRestartRedoesAtMostOneItem(t *testing.T) { // SC-003
	if testing.Short() {
		t.Skip("crash/restart test runs child processes for several seconds")
	}
	pool := postgres.TestPool(t) // skips when TEST_DATABASE_URL is unset
	ctx := context.Background()

	// Given a library of 200 authorless books.
	libID, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "RefreshCrash", Paths: []string{"."}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := postgres.NewBookStore(pool)
	for i := range refreshCrashBooks {
		title := fmt.Sprintf("Crash Book %03d", i)
		if _, err := store.InsertBook(ctx, postgres.NewBook{
			LibraryID: libID, Metadata: domain.BookMetadata{Title: title},
			Files: []postgres.NewFile{{SubPath: title + ".epub", FileName: title + ".epub", FileType: domain.FileTypeEPUB,
				SizeBytes: 1, ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	callLog := filepath.Join(t.TempDir(), "provider-calls.log")

	done := func() (n int) {
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM metadata_refresh_items WHERE outcome <> 'PENDING'`).Scan(&n)
		return n
	}
	taskState := func() (status string, attempt int, ok bool) {
		err := pool.QueryRow(ctx, `SELECT status, attempt FROM tasks WHERE type = 'METADATA_REFRESH' ORDER BY started_at DESC NULLS LAST LIMIT 1`).Scan(&status, &attempt)
		return status, attempt, err == nil
	}
	waitFor := func(what string, child *crashChild, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(refreshCrashWait)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			if child.exited() {
				if cond() {
					return
				}
				t.Fatalf("child exited while waiting for %s; child output:\n%s", what, child.stderr.String())
			}
			time.Sleep(crashPollEvery)
		}
		t.Fatalf("timed out after %s waiting for %s (done=%d); child output:\n%s", refreshCrashWait, what, done(), child.stderr.String())
	}

	// When the first server process starts the refresh and is killed mid-run.
	first := startRefreshCrashChild(t, libID, callLog, true)
	waitFor("some items done", first, func() bool { return done() >= 20 })
	if n := done(); n >= refreshCrashBooks {
		t.Fatal("refresh finished before it could be killed; fixture too small for this machine")
	}
	if err := first.cmd.Process.Kill(); err != nil { // SIGKILL: no graceful shutdown
		t.Fatalf("SIGKILL first child: %v", err)
	}
	<-first.done
	doneAtKill := done()

	// And a second server process starts against the same database.
	second := startRefreshCrashChild(t, libID, callLog, false)
	waitFor("task COMPLETED after restart", second, func() bool {
		s, _, ok := taskState()
		return ok && s == string(domain.TaskCompleted)
	})

	// Then the run was retried and every book was processed.
	if _, attempt, _ := taskState(); attempt < 2 {
		t.Errorf("attempt = %d, want >= 2 (the killed run counts as attempt 1)", attempt)
	}
	var applied, pending int
	_ = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE outcome = 'APPLIED'), count(*) FILTER (WHERE outcome = 'PENDING')
	                          FROM metadata_refresh_items`).Scan(&applied, &pending)
	if applied != refreshCrashBooks || pending != 0 {
		t.Errorf("ledger: %d APPLIED %d PENDING, want %d and 0", applied, pending, refreshCrashBooks)
	}

	// And at most one book was redone: the one in flight when the process died.
	f, err := os.Open(callLog)
	if err != nil {
		t.Fatalf("provider call log: %v", err)
	}
	defer f.Close()
	perTitle := map[string]int{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			perTitle[line]++
		}
	}
	redone := 0
	for title, n := range perTitle {
		if n > 1 {
			redone += n - 1
			t.Logf("redone: %s searched %d times", title, n)
		}
	}
	if len(perTitle) != refreshCrashBooks {
		t.Errorf("distinct titles searched = %d, want %d", len(perTitle), refreshCrashBooks)
	}
	if redone > 1 {
		t.Errorf("re-processed items = %d (done at kill: %d), want <= 1 (SC-003)", redone, doneAtKill)
	}
}
