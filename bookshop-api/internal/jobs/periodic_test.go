package jobs

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/settings"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type fakeSettingsStore struct {
	mu sync.Mutex
	s  domain.Settings
}

func (f *fakeSettingsStore) Load(context.Context) (domain.Settings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.s, nil
}

func (f *fakeSettingsStore) Save(_ context.Context, s domain.Settings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.s = s
	return nil
}

func periodicSvc(t *testing.T, st SettingsLoader) *RiverService {
	t.Helper()
	pool := postgres.TestPool(t)
	svc, err := New(Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool), Settings: st,
		RegisterWorkers: func(w *river.Workers, d Deps) error {
			// River refuses to Start without a worker.
			return river.AddWorkerSafely(w, &blockingWorker{proj: d.Projection, started: make(chan struct{})})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestPeriodicDisabledByDefault(t *testing.T) {
	if got := BuildPeriodicJobs(domain.DefaultSettings().Jobs); len(got) != 0 {
		t.Fatalf("default settings built %d periodic jobs, want 0", len(got))
	}
	svc := periodicSvc(t, &fakeSettingsStore{s: domain.DefaultSettings()})
	if err := svc.registerPeriodic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ids := svc.PeriodicJobIDs(); len(ids) != 0 {
		t.Fatalf("registered %v, want none", ids)
	}
}

func TestPeriodicEnabledRegistersAndChangesReRegister(t *testing.T) {
	ctx := context.Background()
	svc := periodicSvc(t, nil)
	st := domain.DefaultSettings()

	// Enable both through a snapshot.
	st.Jobs.DeletedBooksCleanup.Enabled = true
	st.Jobs.LibraryRescan = domain.LibraryRescanSettings{Enabled: true, IntervalHours: 6}
	if changed, err := svc.ApplySettings(ctx, st); err != nil || !changed {
		t.Fatalf("enable: changed=%v err=%v", changed, err)
	}
	ids := svc.PeriodicJobIDs()
	slices.Sort(ids)
	if !slices.Equal(ids, []string{PeriodicRescanID, PeriodicCleanupID}) && !slices.Equal(ids, []string{PeriodicCleanupID, PeriodicRescanID}) {
		t.Fatalf("ids = %v", ids)
	}

	// A non-jobs key does not re-register.
	st.AppName = "Other"
	st.DefaultPageSize++
	if changed, err := svc.ApplySettings(ctx, st); err != nil || changed {
		t.Fatalf("non-jobs change: changed=%v err=%v", changed, err)
	}

	// A jobs.* key does (and the same id can be re-added without a duplicate error).
	st.Jobs.LibraryRescan.IntervalHours = 12
	if changed, err := svc.ApplySettings(ctx, st); err != nil || !changed {
		t.Fatalf("interval change: changed=%v err=%v", changed, err)
	}
	if len(svc.PeriodicJobIDs()) != 2 {
		t.Fatalf("ids = %v", svc.PeriodicJobIDs())
	}

	// Disabling removes them.
	st.Jobs.DeletedBooksCleanup.Enabled = false
	st.Jobs.LibraryRescan.Enabled = false
	if changed, err := svc.ApplySettings(ctx, st); err != nil || !changed {
		t.Fatalf("disable: changed=%v err=%v", changed, err)
	}
	if ids := svc.PeriodicJobIDs(); len(ids) != 0 {
		t.Fatalf("ids = %v, want none", ids)
	}
}

func TestPeriodicScheduleFromSettings(t *testing.T) {
	js := domain.JobSettings{
		DeletedBooksCleanup: domain.DeletedBooksCleanupSettings{Enabled: true, RetentionDays: 45},
		LibraryRescan:       domain.LibraryRescanSettings{Enabled: true, IntervalHours: 6},
	}
	if got := BuildPeriodicJobs(js); len(got) != 2 {
		t.Fatalf("built %d, want 2", len(got))
	}
	// The rescan tick is fixed and hourly whatever IntervalHours says.
	if RescanTick != time.Hour || time.Duration(domain.MinLibraryRescanIntervalHrs)*time.Hour != RescanTick {
		t.Fatalf("RescanTick = %v, want the 1h minimum interval", RescanTick)
	}
	js.LibraryRescan.IntervalHours = 0
	if got := BuildPeriodicJobs(js); len(got) != 2 {
		t.Fatalf("built %d, want 2", len(got))
	}
}

// TestPeriodicSettingsServiceHook drives the same path as PUT /settings:
// settings.Service.Update notifies the observer, which calls ApplySettings.
func TestPeriodicSettingsServiceHook(t *testing.T) {
	ctx := context.Background()
	store := &fakeSettingsStore{s: domain.DefaultSettings()}
	svc := periodicSvc(t, store)
	if err := svc.registerPeriodic(ctx); err != nil {
		t.Fatal(err)
	}
	ss := settings.New(store)
	var changes []bool
	ss.OnUpdate(func(ctx context.Context, st domain.Settings) {
		c, err := svc.ApplySettings(ctx, st)
		if err != nil {
			t.Error(err)
		}
		changes = append(changes, c)
	})

	cur, _ := ss.Get(ctx)
	cur.AppName = "X"
	if err := ss.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	cur.Jobs.LibraryRescan.Enabled = true
	if err := ss.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changes, []bool{false, true}) {
		t.Fatalf("changes = %v, want [false true]", changes)
	}
	if !slices.Equal(svc.PeriodicJobIDs(), []string{PeriodicRescanID}) {
		t.Fatalf("ids = %v", svc.PeriodicJobIDs())
	}
}

func TestPeriodicRegisteredAtStart(t *testing.T) {
	st := domain.DefaultSettings()
	st.Jobs.DeletedBooksCleanup.Enabled = true
	svc := periodicSvc(t, &fakeSettingsStore{s: st})
	if err := svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = svc.Shutdown(ctx)
	})
	if !slices.Equal(svc.PeriodicJobIDs(), []string{PeriodicCleanupID}) {
		t.Fatalf("ids = %v", svc.PeriodicJobIDs())
	}
}

type fakeSubmitter struct {
	svc *RiverService
	got []int64
}

func (f *fakeSubmitter) Submit(ctx context.Context, tt domain.TaskType, lib *int64, a Args) (*domain.Task, error) {
	f.got = append(f.got, *lib)
	return f.svc.Submit(ctx, tt, lib, a)
}

func rescanLib(t *testing.T, pool *pgxpool.Pool, name string) int64 {
	t.Helper()
	id, err := postgres.NewLibraryStore(pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: name, Paths: []string{"."}, OrganizationMode: domain.ModeBookPerFile,
		AllowedFormats: []domain.FileType{domain.FileTypeEPUB}, FormatPriority: []domain.FileType{domain.FileTypeEPUB},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func rescanEnv(t *testing.T) (*LibraryRescanWorker, *fakeSubmitter, *pgxpool.Pool, *bytes.Buffer) {
	t.Helper()
	svc, pool, _ := svcNew(t) // client not started: submitted scans stay QUEUED
	if _, err := pool.Exec(context.Background(), `TRUNCATE tasks, libraries RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	st := domain.DefaultSettings()
	st.Jobs.LibraryRescan = domain.LibraryRescanSettings{Enabled: true, IntervalHours: 24}
	var buf bytes.Buffer
	sub := &fakeSubmitter{svc: svc}
	w := NewLibraryRescanWorker(Deps{
		Libraries: postgres.NewLibraryStore(pool), Tasks: postgres.NewTaskStore(pool), Submitter: sub,
		Settings: &fakeSettingsStore{s: st}, Logger: slog.New(slog.NewTextHandler(&buf, nil)),
	})
	return w, sub, pool, &buf
}

// completeScans finishes every active scan task, as a worker would.
func completeScans(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE tasks SET status='COMPLETED', finished_at=now() WHERE status IN ('QUEUED','RUNNING')`); err != nil {
		t.Fatal(err)
	}
}

func TestRescanRotatesThroughLibraries(t *testing.T) {
	w, sub, pool, _ := rescanEnv(t)
	ctx := context.Background()
	a, b := rescanLib(t, pool, "A"), rescanLib(t, pool, "B")

	for i := range 2 {
		if err := w.rescanV1(ctx); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
		completeScans(t, pool)
	}
	// Both never scanned: A (name order) first, then B; no starvation.
	if !slices.Equal(sub.got, []int64{a, b}) {
		t.Fatalf("scanned %v, want [%d %d]", sub.got, a, b)
	}
	// Both are now fresh: nothing is due.
	if err := w.rescanV1(ctx); err != nil || len(sub.got) != 2 {
		t.Fatalf("third tick: err=%v submits=%v", err, sub.got)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE type='LIBRARY_SCAN'`).Scan(&n)
	if n != 2 {
		t.Fatalf("tasks = %d, want 2", n)
	}
}

func TestRescanPicksOldestWhenAllDue(t *testing.T) {
	w, sub, pool, _ := rescanEnv(t)
	ctx := context.Background()
	a, b := rescanLib(t, pool, "A"), rescanLib(t, pool, "B")
	// A was scanned 3 days ago, B 2 days ago: both due, A is older.
	for id, ago := range map[int64]string{a: "72 hours", b: "48 hours"} {
		if _, err := pool.Exec(ctx, `INSERT INTO tasks (id, type, status, library_id, started_at, finished_at)
			VALUES ($1, 'LIBRARY_SCAN', 'COMPLETED', $2, now() - $3::interval, now() - $3::interval)`,
			"old-"+ago[:2], id, ago); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.rescanV1(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sub.got, []int64{a}) {
		t.Fatalf("scanned %v, want [%d]", sub.got, a)
	}
}

func TestRescanRecentlyScannedNotResubmitted(t *testing.T) {
	w, sub, pool, buf := rescanEnv(t)
	ctx := context.Background()
	a := rescanLib(t, pool, "A")
	if _, err := pool.Exec(ctx, `INSERT INTO tasks (id, type, status, library_id, started_at, finished_at)
		VALUES ('recent', 'LIBRARY_SCAN', 'FAILED', $1, now() - interval '1 hour', now())`, a); err != nil {
		t.Fatal(err)
	}
	if err := w.rescanV1(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sub.got) != 0 {
		t.Fatalf("submitted %v for a library scanned within the interval", sub.got)
	}
	_ = buf
}

func TestRescanSkipsWhileScanActive(t *testing.T) {
	w, sub, pool, buf := rescanEnv(t)
	ctx := context.Background()
	rescanLib(t, pool, "A")
	rescanLib(t, pool, "B")

	// A manual scan of B is active, so A's due scan hits the one-active index.
	bID := int64(0)
	_ = pool.QueryRow(ctx, `SELECT id FROM libraries WHERE name='B'`).Scan(&bID)
	if _, err := sub.svc.Submit(ctx, domain.TaskTypeLibraryScan, &bID, ScanArgs{V: ScanArgsVersion, LibraryID: bID}); err != nil {
		t.Fatal(err)
	}
	if err := w.rescanV1(ctx); err != nil {
		t.Fatalf("rescan while active returned %v, want nil", err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE type='LIBRARY_SCAN'`).Scan(&n)
	if n != 1 {
		t.Fatalf("tasks = %d, want still 1", n)
	}
	out := buf.String()
	if !strings.Contains(out, "periodic rescan skipped: a scan is already active") || !strings.Contains(out, "level=INFO") {
		t.Fatalf("expected an info skip log, got %q", out)
	}
}

// auditPeriodicSvc is periodicSvc with an audit store, as in production.
func auditPeriodicSvc(t *testing.T, st SettingsLoader) *RiverService {
	t.Helper()
	pool := postgres.TestPool(t)
	svc, err := New(Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool), Settings: st,
		AuditStore: audit.NewStore(pool),
		RegisterWorkers: func(w *river.Workers, d Deps) error {
			if err := RegisterAuditWorkers(w, d); err != nil {
				return err
			}
			return river.AddWorkerSafely(w, &blockingWorker{proj: d.Projection, started: make(chan struct{})})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestPeriodicAuditRetentionAlwaysRegisteredWithAuditStore(t *testing.T) {
	ctx := context.Background()
	st := &fakeSettingsStore{s: domain.DefaultSettings()}
	svc := auditPeriodicSvc(t, st)
	if svc.deps.Audit == nil {
		t.Fatal("BOOKS_PURGE recorder not derived from AuditStore")
	}
	if err := svc.registerPeriodic(ctx); err != nil {
		t.Fatal(err)
	}
	// All jobs.* settings are off by default; the audit retention job is not
	// gated by any of them.
	if ids := svc.PeriodicJobIDs(); !slices.Equal(ids, []string{PeriodicAuditRetentionID}) {
		t.Fatalf("registered %v, want [%s]", ids, PeriodicAuditRetentionID)
	}

	// Enabling a job re-registers and keeps the audit job.
	next := domain.DefaultSettings()
	next.Jobs.DeletedBooksCleanup.Enabled = true
	if changed, err := svc.ApplySettings(ctx, next); err != nil || !changed {
		t.Fatalf("apply: changed=%v err=%v", changed, err)
	}
	ids := svc.PeriodicJobIDs()
	slices.Sort(ids)
	if !slices.Equal(ids, []string{PeriodicAuditRetentionID, PeriodicCleanupID}) {
		t.Fatalf("registered %v", ids)
	}
	if got := BuildAuditRetentionJob(); got == nil || AuditRetentionInterval != 24*time.Hour {
		t.Fatalf("audit retention job must run daily")
	}
}

// audit.retentionDays is read when the job runs, so a settings change takes
// effect on the next run without re-registering.
func TestAuditRetentionDaysFollowsSettingsChange(t *testing.T) {
	ctx := context.Background()
	st := &fakeSettingsStore{s: domain.DefaultSettings()}
	w := NewAuditRetentionWorker(Deps{Settings: st})
	args := AuditRetentionArgs{V: AuditRetentionArgsVersion} // what the periodic job inserts

	if d, err := w.retentionDays(ctx, args); err != nil || d != int(domain.DefaultAuditRetentionDays) {
		t.Fatalf("default: %d %v", d, err)
	}
	cur := domain.DefaultSettings()
	cur.Audit.RetentionDays = 45
	_ = st.Save(ctx, cur)
	if d, _ := w.retentionDays(ctx, args); d != 45 {
		t.Fatalf("after change: %d, want 45", d)
	}
	cur.Audit.RetentionDays = 1 // below A23 minimum
	_ = st.Save(ctx, cur)
	if d, _ := w.retentionDays(ctx, args); d != int(domain.MinAuditRetentionDays) {
		t.Fatalf("below min: %d, want %d", d, domain.MinAuditRetentionDays)
	}
}
