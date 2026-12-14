package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/api"
	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/config"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/logtail"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/googlebooks"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/openlibrary"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/settings"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
	"github.com/bookshop-app/bookshop/internal/watcher"
	"github.com/bookshop-app/bookshop/internal/web"
)

// logOut is where the process logs; tests swap it to capture log lines.
var logOut io.Writer = os.Stdout

// runOptions are test seams; the zero value is the production behaviour.
type runOptions struct {
	// onListen receives the bound listener address once the server is accepting
	// connections (tests listen on 127.0.0.1:0 and learn the port here).
	onListen func(net.Addr)
}

// run starts the server and blocks until ctx is cancelled (graceful shutdown,
// returns nil) or a startup/serve error occurs.
func run(ctx context.Context, cfg *config.Config, opts ...func(*runOptions)) error {
	var ro runOptions
	for _, o := range opts {
		o(&ro)
	}

	// Logging is installed before anything else logs. The hub does not exist
	// yet, so the log tee publishes through a pointer filled in once it does;
	// lines logged before then still land in the ring and reach admins as part
	// of the /queue/log snapshot.
	var hubRef atomic.Pointer[push.Hub]
	ring := setupLogging(cfg, &hubRef)
	slog.Info("starting bookshop",
		"version", version,
		"libraryRoot", cfg.LibraryRoot,
		"importRoot", cfg.ImportRoot,
		"dataDir", cfg.DataDir,
		"readOnlyStorage", cfg.ReadOnlyStorage)

	if cfg.ReadOnlyStorage {
		slog.Warn("safe mode active: no file will be written, moved, or reorganized")
	}
	if len(cfg.AllowedOrigins) == 0 {
		slog.Info("CORS is same-origin only")
	} else {
		slog.Warn("CORS allows cross-origin requests", "origins", cfg.AllowedOrigins)
	}

	// The path resolver must exist before anything touches a file (gate G4).
	resolver, err := pathx.New(cfg.LibraryRoot, cfg.ImportRoot, cfg.ReadOnlyStorage)
	if err != nil {
		return err
	}

	covers, err := cover.New(cfg.DataDir)
	if err != nil {
		return err
	}

	pool, err := postgres.Connect(ctx, postgres.Options{
		URL:              cfg.DatabaseURL,
		MaxConns:         cfg.DBMaxConns,
		MinConns:         cfg.DBMinConns,
		StatementTimeout: cfg.StatementTimeout,
	})
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := postgres.Migrate(ctx, pool); err != nil {
		return err
	}

	signer, err := auth.LoadSigner(ctx, pool)
	if err != nil {
		return err
	}

	users := postgres.NewUserStore(pool)
	refresh := postgres.NewRefreshStore(pool)
	libraries := postgres.NewLibraryStore(pool)
	books := postgres.NewBookStore(pool)
	catalog := postgres.NewCatalogStore(pool)
	tasks := postgres.NewTaskStore(pool)
	appSettings := settings.New(postgres.NewSettingStore(pool))

	tmpDir, err := prepareArchiveTmp(cfg.DataDir)
	if err != nil {
		return err
	}

	archiveOpener := &archive.Opener{Paths: resolver, TempDir: tmpDir, Limits: archive.DefaultLimits()}
	libraryScanner := &scanner.Scanner{
		Paths:    resolver,
		Books:    books,
		Archives: libraries,
		Opener:   archiveOpener,
		TempDir:  tmpDir,
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}, // CBZ also reads CB7 (7z)
			format.FB2{}, format.MOBI{}, format.AZW3{}),
		Covers: covers,
	}
	libraryScanner.Audit = audit.NewStore(pool) // promotion audit rows (FR-028)

	// Push hub. Sockets authenticate with a first frame (the chain-8 equivalent
	// for /ws), so the hub verifies tokens and loads users itself.
	hub := push.NewHub(push.Options{
		Verifier:       signer,
		Users:          users,
		AllowedOrigins: cfg.AllowedOrigins,
		// /queue/log is snapshot-then-deltas: replay the ring on subscribe.
		OnSubscribe: func(c *push.Conn, topic string) {
			if topic != push.TopicLog {
				return
			}
			lines := ring.Snapshot()
			if lines == nil {
				lines = []push.LogLine{}
			}
			env, err := push.NewEnvelope(push.TopicLog, push.LogPayload{Lines: lines})
			if err != nil {
				return
			}
			c.SendEnvelope(env)
		},
	})
	hubRef.Store(hub)

	bookHandler := &handler.Book{
		Books:         books,
		Libraries:     libraries,
		ReadStatus:    postgres.NewReadStatusStore(pool),
		Covers:        covers,
		Paths:         resolver,
		Archives:      archiveOpener,
		Signer:        signer,
		CoverTokenTTL: cfg.CoverTokenTTL,
	}
	// The library lock and its event gate are shared by scans, the sync worker
	// and the watcher (A73); the suppressor hides the app's own file deletions
	// from the watcher.
	libLock := watcher.NewLibraryLock(pool)
	// Late-bound: the Manager is built after the job service (A99).
	var watchMgrRef atomic.Pointer[watcher.Manager]
	eventGate := watcher.NewEventGate(libLock)
	suppressor := watcher.NewSuppressor()
	bookHandler.Suppressor = suppressor

	bookEvents := &push.BookEvents{Hub: hub, Books: books, Render: bookHandler}
	bookHandler.Events = bookEvents
	// libHandler is built here (not beside the watcher) so the health frame is
	// wired before any scan can run.
	libHandler := &handler.Library{Libraries: libraries, Paths: resolver, Duplicates: books}
	healthEvents := &push.LibraryHealthEvents{Hub: hub, Build: libHandler.HealthByID}
	libraryScanner.Health = healthEvents
	bookHandler.Health = healthEvents

	// Candidates, candidate apply, the cover fetch by {provider, externalId} and
	// the bulk refresh share one provider manager, so the politeness state
	// (token bucket, breaker, stats) is one budget per provider. Default
	// registry is rebuilt from the stored metadata settings on every use (A38,
	// A95). Queue is bound to the job service right after jobs.New.
	providerMgr := newProviderManager(cfg, version, appSettings)
	refreshLedger, proposalStore := postgres.NewRefreshLedger(pool), postgres.NewProposalStore(pool)
	metadataSvc := &enrich.Service{
		DB: postgres.NewDB(pool), Store: books, Events: bookEvents, Covers: covers,
		Providers: providerMgr,
		Ledger:    refreshLedger, Proposals: proposalStore,
	}

	// Background jobs run on River over the same pool. Start reconciles tasks
	// left over from a previous process (and reclaims stale running jobs)
	// before the queue begins, so no ReapOrphans pass is wanted here: it would
	// fail those tasks before the reconciler could retry them.
	auditStore := audit.NewStore(pool)
	jobSvc, err := jobs.New(jobs.Config{
		Pool:      pool,
		Tasks:     tasks,
		Scanner:   libraryScanner,
		Libraries: libraries,
		Books:     books,
		Covers:    covers,
		Settings:  postgres.NewSettingStore(pool),
		// Enables AuditVerify/AuditRetention workers and the BOOKS_PURGE recorder.
		AuditStore: auditStore,
		// Scan and library-sync workers share the watcher's library lock.
		RegisterWorkers: func(w *river.Workers, d jobs.Deps) error {
			if err := jobs.RegisterWorkersWithLock(w, d, libLock, scanWorkerOptions(&watchMgrRef)...); err != nil {
				return err
			}
			return jobs.RegisterMetadataRefreshWorker(w, d, jobs.MetadataRefreshDeps{
				Service: metadataSvc, Ledger: refreshLedger, Proposals: proposalStore, Events: bookEvents,
			})
		},
	})
	if err != nil {
		return err
	}
	refreshQueue := jobs.NewMetadataRefreshQueue(jobSvc.Projection())
	metadataSvc.Queue, metadataSvc.AutoQueue = refreshQueue, refreshQueue
	jobSvc.Projection().SetPublisher(hub) // before workers start
	// Auto-enrich of new books (FR-036, R-11): the decorator wraps the scanner
	// events. The switch is the typed metadata.autoEnrichNewBooks setting (A85),
	// read per call from the settings service's cached snapshot, so a PUT takes
	// effect on the next scanned book. Set before Start, so no scan can race it.
	libraryScanner.Events = &autoEnrichEvents{
		Events:  bookEvents,
		enabled: appSettings.AutoEnrichNewBooks,
		queue:   metadataSvc.QueueAutoEnrich,
	}
	if err := jobSvc.Start(ctx); err != nil {
		return err
	}
	// The library watcher. It hands settled change sets to LIBRARY_SYNC jobs,
	// so it starts after the job service and (see shutdown) stops before it.
	watchMgr, err := newWatchManager(watchDeps{
		Libraries:  libraries,
		Resolver:   resolver,
		Gate:       eventGate,
		Suppressor: suppressor,
		Sync:       jobs.NewSyncSubmitter(pool, jobSvc.Client()),
		Sink:       (&push.LibraryHealthEvents{Hub: hub, Build: libHandler.HealthByID}).Sink(),
	})
	if err != nil {
		_ = jobSvc.Shutdown(context.Background())
		return err
	}
	// A real *watcher.Manager only: a typed-nil inside the interface would
	// panic in the health handler (A76).
	watchMgrRef.Store(watchMgr)
	libHandler.Watcher = watchMgr
	libHandler.Manager = watchMgr
	defer watchMgr.Stop() // idempotent; covers early returns
	if err := watchMgr.Start(ctx); err != nil {
		slog.Error("start library watcher", "error", err)
	}
	// Re-register the periodic jobs when PUT /settings changes a jobs.* key.
	appSettings.OnUpdate(func(ctx context.Context, st domain.Settings) {
		if _, err := jobSvc.ApplySettings(ctx, st); err != nil {
			slog.Error("re-register periodic jobs", "error", err)
		}
	})

	// The client is embedded at build time. A binary built without the client
	// stage serves the API alone rather than answering HTML to a browser that
	// would then have nothing to run.
	spa, hasSPA := web.Handler()
	if hasSPA {
		slog.Info("serving embedded web client")
	} else {
		slog.Warn("no web client embedded; API only")
	}

	rateLimits := handler.NewRateLimits(handler.RateLimitConfig{
		LoginPerMinute: 10, LoginBurst: 10,
		RefreshPerMinute: 10, RefreshBurst: 10,
		OPDSPerMinute: 10, OPDSBurst: 10,
		TrustedProxies: cfg.TrustedProxies,
	})

	handlerTree := api.New(api.Deps{
		RateLimits:     rateLimits,
		TrustedProxies: cfg.TrustedProxies,
		// Chain 1 (OPDS, /opds/**) mounts because both are set. It is always
		// on and authenticates with the account's own login (spec 007).
		OPDS: &handler.OPDS{
			Books: books, Libraries: libraries, Catalog: catalog,
			Media: bookHandler, MediaBooks: books,
		},
		OPDSAuth: &handler.OPDSAuth{
			Users:  users,
			Limits: rateLimits,
		},
		Auth: &handler.Auth{
			Users:      users,
			Refresh:    refresh,
			Signer:     signer,
			AccessTTL:  cfg.AccessTokenTTL,
			RefreshTTL: cfg.RefreshTokenTTL,
			BcryptCost: cfg.BcryptCost,
		},
		System: &handler.System{
			Users:    users,
			Settings: appSettings,
			Runtime: handler.Runtime{
				Version:         version,
				ReadOnlyStorage: cfg.ReadOnlyStorage,
				LibraryRoot:     cfg.LibraryRoot,
				ImportRoot:      cfg.ImportRoot,
			},
		},
		Users:     &handler.User{Users: users, BcryptCost: cfg.BcryptCost, Sessions: hub},
		Libraries: libHandler,
		Duplicates: &handler.Duplicates{
			Libraries: libraries, Store: books, Events: bookEvents,
			Health: &push.LibraryHealthEvents{Hub: hub, Build: libHandler.HealthByID},
		},
		Scan:           &handler.Scan{Libraries: libraries, Jobs: jobSvc},
		Books:          bookHandler,
		Metadata:       &handler.Metadata{Service: metadataSvc, Books: bookHandler},
		MetadataCover:  &handler.MetadataCover{Service: metadataSvc, Books: bookHandler},
		Enrich:         &handler.Enrich{Service: metadataSvc, Tasks: tasks, Summaries: refreshLedger, Settings: appSettings},
		Proposals:      &handler.Proposals{Service: metadataSvc},
		Providers:      &handler.Providers{Registry: providerMgr},
		BulkEdit:       &handler.BulkEdit{Service: metadataSvc},
		Catalog:        &handler.Catalog{Catalog: catalog, Books: bookHandler},
		Tasks:          &handler.Task{Tasks: tasks, Jobs: jobSvc},
		AuditLogs:      &handler.AuditLogs{Store: auditStore, Jobs: jobSvc},
		Push:           hub.Handler(),
		Audit:          auditStore,
		Signer:         signer,
		UserLoader:     users,
		Settings:       appSettings,
		AllowedOrigins: cfg.AllowedOrigins,
		SPA:            spa,
	})

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handlerTree,
		ReadHeaderTimeout: 15 * time.Second,
		// No WriteTimeout: downloads and page images stream arbitrarily large
		// bodies, and a write deadline would truncate them mid-transfer.
		IdleTimeout: 2 * time.Minute,
	}

	// Early failures (the listen or serve error) still stop the watcher, the
	// hub and the queue so the pool is not closed under running jobs.
	abort := func(err error) error {
		watchMgr.Stop()
		_ = hub.Shutdown(context.Background())
		_ = jobSvc.Shutdown(context.Background())
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return abort(err)
	}
	errc := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.Addr)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	if ro.onListen != nil {
		ro.onListen(ln.Addr())
	}

	select {
	case err := <-errc:
		return abort(err)
	case <-ctx.Done():
		slog.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Shutdown order: stop accepting HTTP, stop the library watcher (it submits
	// LIBRARY_SYNC jobs and emits health events, so it must go before both the
	// hub and the job service), then close push sockets (1001 to
	// clients, queued frames flushed), then stop the job queue (running scans
	// get the grace period to finish, then are cancelled and retried on the
	// next start). The pool is closed last, by the deferred pool.Close.
	// srv.Shutdown does not wait for hijacked (WebSocket) connections, which is
	// why the hub is shut down explicitly and before the jobs, whose final
	// progress events it may still deliver.
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Still close sockets and stop the queue before returning so the pool
		// is not closed under running jobs.
		watchMgr.Stop()
		_ = hub.Shutdown(shutdownCtx)
		_ = jobSvc.Shutdown(shutdownCtx)
		return err
	}
	slog.Info("http server stopped")
	watchMgr.Stop()
	slog.Info("library watcher stopped")
	if err := hub.Shutdown(shutdownCtx); err != nil {
		slog.Warn("push hub did not drain before the deadline", "error", err)
	}
	slog.Info("push hub stopped")
	if err := jobSvc.Shutdown(shutdownCtx); err != nil {
		return err
	}
	slog.Info("job service stopped")
	return nil
}

// setupLogging installs the default logger: the configured stdout handler wrapped
// by logtail, which also feeds the in-memory ring and, once the hub is stored in
// hubRef, the /queue/log topic. It returns the ring for snapshot-on-subscribe.
func setupLogging(cfg *config.Config, hubRef *atomic.Pointer[push.Hub]) *logtail.Ring {
	level := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewJSONHandler(logOut, opts)
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(logOut, opts)
	}

	ring := logtail.NewRing(logtail.DefaultCapacity)
	pub := logtail.PublisherFunc(func(l push.LogLine) {
		if hub := hubRef.Load(); hub != nil {
			_ = hub.Emit(push.TopicLog, func(*domain.User) (any, bool) {
				return push.LogPayload{Lines: []push.LogLine{l}}, true
			})
		}
	})
	slog.SetDefault(slog.New(logtail.New(h, ring, pub)))
	return ring
}

// newProviderManager builds the provider manager over src, the stored
// metadata settings (enabled flag, rate limit, Google Books key). A nil src
// selects the shipped defaults (both providers enabled, keyless). The manager
// builds a fresh registry per call, so a run or request started after a
// settings change sees it while an in-flight run keeps the registry it began
// with (A38); breaker state, stats and the token buckets live on the manager
// and so survive a rebuild (an OPEN circuit stays OPEN after a settings PUT).
// The base URLs come from the
// config (OPENLIBRARY_BASE_URL, OPENLIBRARY_COVERS_BASE_URL,
// GOOGLEBOOKS_BASE_URL; A40) so an e2e run can point them at a stub.
func newProviderManager(cfg *config.Config, version string, src provider.SettingsSource) *provider.Manager {
	if src == nil {
		src = provider.DefaultSettingsSource
	}
	return provider.NewManager(provider.ManagerOptions{
		Settings: src,
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: openlibrary.NewFactory(openlibrary.Options{
				BaseURL: cfg.OpenLibraryBaseURL, CoversBaseURL: cfg.OpenLibraryCoversBaseURL,
			}),
			provider.GoogleBooks: googlebooks.NewFactory(googlebooks.Options{BaseURL: cfg.GoogleBooksBaseURL}),
		},
		HTTP: provider.HTTPOptions{UserAgent: provider.UserAgent(version)},
	})
}
