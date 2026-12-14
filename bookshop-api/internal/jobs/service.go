package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Deps are the collaborators handed to the worker-registration and
// reconcile hooks. Projection is already bound to the service's client.
type Deps struct {
	Pool       *pgxpool.Pool
	Tasks      *postgres.TaskStore
	Scanner    *scanner.Scanner
	Libraries  *postgres.LibraryStore
	Projection *Projection
	Logger     *slog.Logger

	// Used by DeletedBooksCleanupWorker only; all optional for the scan worker.
	Books    *postgres.BookStore
	Covers   CoverRemover
	Settings SettingsLoader
	Audit    AuditRecorder // nil -> NopAuditRecorder

	// AuditStore backs AuditVerifyWorker and AuditRetentionWorker (registered
	// when set).
	AuditStore audit.Store

	// Submitter is bound to the service itself by New; used by LibraryRescanWorker.
	Submitter Submitter
}

// Config configures New.
type Config struct {
	Pool      *pgxpool.Pool
	Tasks     *postgres.TaskStore
	Scanner   *scanner.Scanner
	Libraries *postgres.LibraryStore
	Logger    *slog.Logger // nil -> slog.Default()

	// Optional collaborators of the cleanup worker and the periodic jobs. The
	// cleanup worker is registered when Books is set; periodic jobs are
	// registered at Start from Settings.
	Books    *postgres.BookStore
	Covers   CoverRemover
	Settings SettingsLoader
	Audit    AuditRecorder // nil -> NopAuditRecorder (derived from AuditStore when set)

	// AuditStore enables the audit verify and retention workers and, when
	// Audit is nil, the BOOKS_PURGE recorder.
	AuditStore audit.Store

	// RegisterWorkers adds River workers to the registry. Optional: when nil
	// and Scanner and Libraries are set, RegisterDefaultWorkers (the built-in
	// LibraryScanWorker) is used.
	RegisterWorkers func(workers *river.Workers, d Deps) error
	// Reconcile runs in Start BEFORE the River client starts. Optional: nil
	// means the built-in startup reconciler (Reconcile, T014).
	Reconcile func(ctx context.Context, d Deps) error

	// ShutdownGrace bounds the hard-stop phase of Shutdown after the soft-stop
	// deadline passes. Zero means 10s.
	ShutdownGrace time.Duration
}

// RiverService is the River-backed Service.
type RiverService struct {
	pool       *pgxpool.Pool
	tasks      *postgres.TaskStore
	client     *river.Client[pgx.Tx]
	rcfg       *river.Config
	projection *Projection
	log        *slog.Logger
	deps       Deps
	reconcile  func(ctx context.Context, d Deps) error
	grace      time.Duration

	// Periodic registration state (periodic.go).
	periodicMu      sync.Mutex
	periodicApplied bool
	periodicJobs    domain.JobSettings
	periodicIDs     []string
}

var _ Service = (*RiverService)(nil)

// New builds the service: workers registry (via the hook), River client on
// the pgx pool and the task projection. It does not start anything.
func New(cfg Config) (*RiverService, error) {
	if cfg.Pool == nil || cfg.Tasks == nil {
		return nil, errors.New("jobs.New: Pool and Tasks are required")
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	grace := cfg.ShutdownGrace
	if grace <= 0 {
		grace = 10 * time.Second
	}

	// The projection needs the client (InsertTx) and the workers need the
	// projection; break the cycle by binding the client after construction.
	proj := NewProjection(cfg.Pool, cfg.Tasks, nil)
	late := &lateSubmitter{}
	if cfg.Audit == nil && cfg.AuditStore != nil {
		cfg.Audit = NewAuditRecorder(cfg.AuditStore)
	}
	deps := Deps{Pool: cfg.Pool, Tasks: cfg.Tasks, Scanner: cfg.Scanner,
		Libraries: cfg.Libraries, Projection: proj, Logger: log,
		Books: cfg.Books, Covers: cfg.Covers, Settings: cfg.Settings, Audit: cfg.Audit, AuditStore: cfg.AuditStore,
		Submitter: late}

	workers := river.NewWorkers()
	register := cfg.RegisterWorkers
	if register == nil && cfg.Scanner != nil && cfg.Libraries != nil {
		register = RegisterDefaultWorkers
	}
	if register != nil {
		if err := register(workers, deps); err != nil {
			return nil, fmt.Errorf("register workers: %w", err)
		}
	}
	reconcile := cfg.Reconcile
	if reconcile == nil {
		reconcile = Reconcile
	}
	rcfg := riverConfig(workers, newErrorHandler(cfg.Pool, log), log)
	client, err := newRiverClient(cfg.Pool, rcfg)
	if err != nil {
		return nil, fmt.Errorf("river client: %w", err)
	}
	proj.client = client

	svc := &RiverService{
		pool: cfg.Pool, tasks: cfg.Tasks, client: client, rcfg: rcfg, projection: proj,
		log: log, deps: deps, reconcile: reconcile, grace: grace,
	}
	late.svc = svc
	return svc, nil
}

// lateSubmitter lets workers built before the service reach its Submit.
type lateSubmitter struct{ svc *RiverService }

func (l *lateSubmitter) Submit(ctx context.Context, t domain.TaskType, libraryID *int64, args Args) (*domain.Task, error) {
	return l.svc.Submit(ctx, t, libraryID, args)
}

// Projection exposes the task projection (workers get it through Deps).
func (s *RiverService) Projection() *Projection { return s.projection }

// Client exposes the River client (tests, T014).
func (s *RiverService) Client() *river.Client[pgx.Tx] { return s.client }

// RiverConfig returns the configuration the River client was built with.
func (s *RiverService) RiverConfig() *river.Config { return s.rcfg }

// taskIDSetter is implemented by args that carry the task id.
type taskIDSetter interface{ WithTaskID(id string) Args }

// Submit generates the task id, inserts the River job and the QUEUED task row
// in one transaction (Projection.Submit) and returns the task.
// ErrAlreadyRunning means a run of this type is queued or running.
func (s *RiverService) Submit(ctx context.Context, t domain.TaskType, libraryID *int64, args Args) (*domain.Task, error) {
	id, err := newTaskID()
	if err != nil {
		return nil, fmt.Errorf("task id: %w", err)
	}
	if ts, ok := args.(taskIDSetter); ok {
		args = ts.WithTaskID(id)
	}
	ja, ok := args.(river.JobArgs)
	if !ok {
		return nil, fmt.Errorf("jobs: %T is not a River job args type", args)
	}
	return s.projection.Submit(ctx, id, t, libraryID, ja, &river.InsertOpts{
		MaxAttempts: MaxAttempts,
		Queue:       queueFor(t),
	})
}

func queueFor(t domain.TaskType) string {
	if t == domain.TaskTypeLibraryScan {
		return QueueScan
	}
	return QueueDefault
}

// Start runs the reconcile hook, then starts the River client. The client is
// started on a context detached from ctx: River treats cancelling its Start
// context as a hard stop, and a request- or timeout-scoped ctx must not do
// that. Stop it with Shutdown.
func (s *RiverService) Start(ctx context.Context) error {
	if s.reconcile != nil {
		if err := s.reconcile(ctx, s.deps); err != nil {
			return fmt.Errorf("startup reconcile: %w", err)
		}
	}
	if err := s.registerPeriodic(ctx); err != nil {
		return fmt.Errorf("periodic jobs: %w", err)
	}
	if err := s.client.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("start river: %w", err)
	}
	return nil
}

// Shutdown is a soft stop. Order: (1) client.Stop(ctx) stops fetching and
// waits for running jobs to finish until ctx is done; (2) if ctx ended first,
// StopAndCancel cancels job contexts (they unwind and River retries them
// within MaxAttempts) and waits up to ShutdownGrace. Call it before closing
// the pool. Safe on a never-started or already-stopped service.
func (s *RiverService) Shutdown(ctx context.Context) error {
	err := s.client.Stop(ctx)
	if err == nil {
		return nil
	}
	if ctx.Err() == nil {
		return err
	}
	s.log.Warn("jobs: soft stop timed out; cancelling running jobs")
	gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.grace)
	defer cancel()
	if err := s.client.StopAndCancel(gctx); err != nil {
		return fmt.Errorf("hard stop: %w", err)
	}
	return nil
}

func newTaskID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// VersionError reports an args version this build cannot handle. Its message
// is part of the contract (A53) and is stored verbatim as the task error.
type VersionError struct{ Version int }

func (e *VersionError) Error() string {
	return fmt.Sprintf("job version %d not supported by this build", e.Version)
}

// DispatchVersion runs the handler registered for args.Version(). An unknown
// version yields *VersionError. The worker must then write FAILED with
// err.Error() through Finish and return nil (or return the error: the error
// handler cancels the job and fails the task, so it is never retried).
func DispatchVersion[A Args](a A, handlers map[int]func(A) error) error {
	h, ok := handlers[a.Version()]
	if !ok {
		return &VersionError{Version: a.Version()}
	}
	return h(a)
}
