package jobs_test

// Child half of the crash/restart durability test (T006).
//
// The parent (crash_test.go) re-executes this test binary with
// -test.run=^TestCrashChild$ and BOOKSHOP_CRASH_CHILD=1. The child plays the
// part of the real server process: it connects to PostgreSQL, builds the jobs
// service, optionally submits a LIBRARY_SCAN, and then blocks until it is
// SIGKILLed by the parent. Without the env var the test is a no-op skip, so a
// normal `go test` run never executes it.

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	envChild     = "BOOKSHOP_CRASH_CHILD"
	envSubmit    = "BOOKSHOP_CRASH_SUBMIT"
	envLibraryID = "BOOKSHOP_CRASH_LIBRARY_ID"
	envRoot      = "BOOKSHOP_CRASH_LIBRARY_ROOT"

	// T033: the same child entrypoint also plays the server of the metadata
	// refresh crash test (metadata_refresh_crash_test.go). envMode "refresh"
	// selects it; the scan test never sets it.
	envMode      = "BOOKSHOP_CRASH_MODE"
	envCallLog   = "BOOKSHOP_CRASH_CALL_LOG"
	envItemDelay = "BOOKSHOP_CRASH_ITEM_DELAY_MS"
)

// newCrashService is the ONE place that wires the real server pieces a scan
// needs: the scanner over the library root, the stores, and jobs.New(...).
//
// The green-step task (River-backed jobs.New) adapts this single function when
// the constructor grows its dependencies (pool, task store, scan function,
// logger, ...). Both the child process and the parent's final "a new scan is
// accepted" check call it.
func newCrashService(pool *pgxpool.Pool, libraryRoot string) (jobs.Service, error) {
	importRoot, err := os.MkdirTemp("", "crash-import-*")
	if err != nil {
		return nil, err
	}
	resolver, err := pathx.New(libraryRoot, importRoot, false)
	if err != nil {
		return nil, err
	}
	libraryScanner := &scanner.Scanner{
		Paths:      resolver,
		Books:      postgres.NewBookStore(pool),
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}),
	}
	svc, err := jobs.New(jobs.Config{
		Pool:      pool,
		Tasks:     postgres.NewTaskStore(pool),
		Scanner:   libraryScanner,
		Libraries: postgres.NewLibraryStore(pool),
	})
	if err != nil {
		return nil, err
	}
	return svc, nil
}

// TestCrashChild is only meaningful when re-executed by TestCrashRestartResumesScan.
func TestCrashChild(t *testing.T) {
	if os.Getenv(envChild) != "1" {
		t.Skip("only runs as the re-exec'd child of TestCrashRestartResumesScan")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	childFatal := func(format string, args ...any) {
		// Stderr is surfaced by the parent when the child dies early.
		fmt.Fprintf(os.Stderr, "CHILD ERROR: "+format+"\n", args...)
		os.Exit(2)
	}

	pool, err := postgres.Connect(ctx, postgres.Options{
		URL: os.Getenv("TEST_DATABASE_URL"), MaxConns: 8, MinConns: 1,
		StatementTimeout: 30 * time.Second,
	})
	if err != nil {
		childFatal("connect: %v", err)
	}
	defer pool.Close()
	if err := postgres.Migrate(ctx, pool); err != nil {
		childFatal("migrate: %v", err)
	}

	if os.Getenv(envMode) == "refresh" {
		runRefreshCrashChild(ctx, pool, childFatal)
		return
	}

	svc, err := newCrashService(pool, os.Getenv(envRoot))
	if err != nil {
		childFatal("build service: %v", err)
	}
	if err := svc.Start(ctx); err != nil {
		childFatal("Start: %v", err)
	}

	if os.Getenv(envSubmit) == "1" {
		libID, err := strconv.ParseInt(os.Getenv(envLibraryID), 10, 64)
		if err != nil {
			childFatal("bad library id: %v", err)
		}
		task, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &libID,
			jobs.ScanArgs{V: jobs.ScanArgsVersion, LibraryID: libID})
		if err != nil {
			childFatal("Submit: %v", err)
		}
		fmt.Fprintf(os.Stderr, "CHILD submitted task %s\n", task.ID)
	}

	fmt.Fprintln(os.Stderr, "CHILD READY")
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Minute): // safety net against orphaning
	}
}
