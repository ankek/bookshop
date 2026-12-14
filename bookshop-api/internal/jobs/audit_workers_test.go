package jobs

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func auditReset(t *testing.T) (*audit.PGStore, *pgxpool.Pool) {
	t.Helper()
	pool := postgres.TestPool(t)
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE audit_log, audit_checkpoints RESTART IDENTITY`); err != nil {
		t.Fatal(err)
	}
	return audit.NewStore(pool), pool
}

func auditAppend(t *testing.T, s audit.Store, n int) {
	t.Helper()
	for i := range n {
		if _, err := s.Append(context.Background(), audit.Entry{
			Action: audit.ActionLoginSuccess, Actor: "alice", Details: map[string]any{"seq": i},
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
}

// auditSvc starts a real service with only the audit workers registered.
// It reuses the caller's pool: postgres.TestPool truncates every table.
func auditSvc(t *testing.T, pool *pgxpool.Pool, store audit.Store) *RiverService {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE river_job RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{
		Pool: pool, Tasks: postgres.NewTaskStore(pool), AuditStore: store,
		RegisterWorkers: RegisterAuditWorkers,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, c := context.WithTimeout(context.Background(), 15*time.Second)
		defer c()
		_ = svc.Shutdown(ctx)
	})
	return svc
}

func auditRunVerify(t *testing.T, svc *RiverService) *domain.Task {
	t.Helper()
	ctx := context.Background()
	task, err := svc.Submit(ctx, domain.TaskTypeAuditVerify, nil, AuditVerifyArgs{V: AuditVerifyArgsVersion})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	tasks := postgres.NewTaskStore(svc.pool)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		got, err := tasks.ByID(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status.Terminal() {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish", task.ID)
	return nil
}

func TestAuditVerifyWorkerIntactChainCompletes(t *testing.T) {
	store, pool := auditReset(t)
	auditAppend(t, store, 20)
	got := auditRunVerify(t, auditSvc(t, pool, store))
	if got.Status != domain.TaskCompleted || got.Error != nil {
		t.Fatalf("status = %s error = %v, want COMPLETED", got.Status, got.Error)
	}
}

func TestAuditVerifyWorkerTamperedRowFailsWithExactMessage(t *testing.T) {
	store, pool := auditReset(t)
	auditAppend(t, store, 10)
	var id int64
	if err := pool.QueryRow(context.Background(),
		`UPDATE audit_log SET details = '{"seq": 999}' WHERE id = (SELECT id FROM audit_log ORDER BY id OFFSET 4 LIMIT 1) RETURNING id`).
		Scan(&id); err != nil {
		t.Fatal(err)
	}
	got := auditRunVerify(t, auditSvc(t, pool, store))
	want := "audit chain broken at id " + itoa(id)
	if got.Status != domain.TaskFailed || got.Error == nil || *got.Error != want {
		t.Fatalf("status = %s error = %v, want FAILED %q", got.Status, got.Error, want)
	}
	if got.Attempt != 1 {
		t.Errorf("attempt = %d, want 1 (no retry)", got.Attempt)
	}
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func TestAuditRetentionWorkerPurgesWritesRowAndVerifyStaysOK(t *testing.T) {
	ctx := context.Background()
	store, pool := auditReset(t)
	auditAppend(t, store, 5)
	time.Sleep(20 * time.Millisecond)
	boundary := time.Now()
	time.Sleep(20 * time.Millisecond)
	auditAppend(t, store, 3)

	w := NewAuditRetentionWorker(Deps{Pool: pool, Tasks: postgres.NewTaskStore(pool),
		AuditStore: store, Settings: fakeSettings{domain.DefaultSettings()}})
	// "now" is chosen so the 7-day window ends at boundary: the first five
	// rows are expired, the last three are not.
	w.now = func() time.Time { return boundary.Add(7 * 24 * time.Hour) }
	job := &river.Job[AuditRetentionArgs]{JobRow: &rivertype.JobRow{},
		Args: AuditRetentionArgs{V: AuditRetentionArgsVersion, RetentionDays: 7}}
	if err := w.Work(ctx, job); err != nil {
		t.Fatalf("work: %v", err)
	}

	var checkpoints, purgeRows, total int
	var actor string
	var count float64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_checkpoints`).Scan(&checkpoints); err != nil {
		t.Fatal(err)
	}
	if checkpoints != 1 {
		t.Errorf("checkpoints = %d, want 1", checkpoints)
	}
	if err := pool.QueryRow(ctx,
		`SELECT count(*), coalesce(max(actor), ''), coalesce(max((details->>'count')::numeric), 0)
		   FROM audit_log WHERE action = $1`, audit.ActionAuditPurge).Scan(&purgeRows, &actor, &count); err != nil {
		t.Fatal(err)
	}
	if purgeRows != 1 || actor != "system" || count != 5 {
		t.Errorf("AUDIT_PURGE rows=%d actor=%q count=%v, want 1 system 5", purgeRows, actor, count)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 3+1 {
		t.Errorf("rows after purge = %d, want 4 (3 kept + AUDIT_PURGE)", total)
	}

	if broken, err := store.Verify(ctx); err != nil || broken != nil {
		t.Fatalf("verify after purge: broken=%v err=%v", broken, err)
	}
	assertTaskRows(t, pool, domain.TaskTypeAuditRetentionPurge, "COMPLETED", 1)
	// Through the task worker too.
	if got := auditRunVerify(t, auditSvc(t, pool, store)); got.Status != domain.TaskCompleted {
		t.Errorf("verify task = %s (%v), want COMPLETED", got.Status, got.Error)
	}

	// Nothing left to purge: no second checkpoint or AUDIT_PURGE row.
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_checkpoints`).Scan(&checkpoints); err != nil || checkpoints != 1 {
		t.Errorf("checkpoints after empty run = %d err=%v, want 1", checkpoints, err)
	}
}

func TestAuditRetentionWorkerUsesSettingsAndMinimum(t *testing.T) {
	ctx := context.Background()
	store, _ := auditReset(t)
	st := domain.DefaultSettings()
	st.Audit.RetentionDays = 1 // below the A23 minimum
	w := NewAuditRetentionWorker(Deps{AuditStore: store, Settings: fakeSettings{st}})
	if days, err := w.retentionDays(ctx, AuditRetentionArgs{V: 1}); err != nil || days != int(domain.MinAuditRetentionDays) {
		t.Errorf("days = %d err=%v, want %d", days, err, domain.MinAuditRetentionDays)
	}
	st.Audit.RetentionDays = 90
	w = NewAuditRetentionWorker(Deps{AuditStore: store, Settings: fakeSettings{st}})
	if days, _ := w.retentionDays(ctx, AuditRetentionArgs{V: 1}); days != 90 {
		t.Errorf("days = %d, want 90", days)
	}
}

func TestAuditPeriodicRetentionRegisteredWhenStoreSet(t *testing.T) {
	store, pool := auditReset(t)
	svc := auditSvc(t, pool, store)
	if _, err := svc.ApplySettings(context.Background(), domain.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	if ids := svc.PeriodicJobIDs(); !slices.Contains(ids, PeriodicAuditRetentionID) {
		t.Fatalf("periodic ids = %v, want %s", ids, PeriodicAuditRetentionID)
	}
}

func TestCleanupRecordsBooksPurgeAsSystemWithCount(t *testing.T) {
	ctx := context.Background()
	store, pool := auditReset(t)
	libID := svcLibrary(t, pool)
	books := postgres.NewBookStore(pool)
	covers, err := cover.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, n := range []string{"x.epub", "y.epub"} {
		id, err := books.InsertBook(ctx, postgres.NewBook{LibraryID: libID,
			Files: []postgres.NewFile{{SubPath: n, FileName: n, FileType: domain.FileTypeEPUB, SizeBytes: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		if _, err := pool.Exec(ctx,
			`UPDATE books SET deleted = true, deleted_at = now() - interval '60 days' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(covers.Path(id), []byte("img"), 0o644)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM books WHERE id = ANY($1)`, ids) })

	w := NewDeletedBooksCleanupWorker(Deps{Pool: pool, Tasks: postgres.NewTaskStore(pool), Books: books,
		Covers: covers, Audit: NewAuditRecorder(store)})
	job := &river.Job[CleanupArgs]{JobRow: &rivertype.JobRow{}, Args: CleanupArgs{V: 1, RetentionDays: 30}}
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}

	assertTaskRows(t, pool, domain.TaskTypeBooksPurge, "COMPLETED", 1)
	var processed int64
	if err := pool.QueryRow(ctx, `SELECT processed FROM tasks WHERE type = 'BOOKS_PURGE'`).Scan(&processed); err != nil || processed != 2 {
		t.Errorf("BOOKS_PURGE processed = %d err=%v, want 2", processed, err)
	}
	var actor string
	var count, retention int
	if err := pool.QueryRow(ctx,
		`SELECT actor, (details->>'count')::int, (details->>'retentionDays')::int
		   FROM audit_log WHERE action = $1`, audit.ActionBooksPurge).Scan(&actor, &count, &retention); err != nil {
		t.Fatalf("BOOKS_PURGE row: %v", err)
	}
	if actor != "system" || count != 2 || retention != 30 {
		t.Errorf("actor=%q count=%d retentionDays=%d, want system 2 30", actor, count, retention)
	}
	if broken, err := store.Verify(ctx); err != nil || broken != nil {
		t.Errorf("verify: %v %v", broken, err)
	}
}

func assertTaskRows(t *testing.T, pool *pgxpool.Pool, typ domain.TaskType, status string, want int) {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM tasks WHERE type = $1 AND status = $2`, string(typ), status).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Errorf("%s tasks with status %s = %d, want %d", typ, status, n, want)
	}
}

func TestCleanupDisabledCreatesNoTaskRow(t *testing.T) {
	ctx := context.Background()
	pool := postgres.TestPool(t)
	w := NewDeletedBooksCleanupWorker(Deps{Pool: pool, Tasks: postgres.NewTaskStore(pool),
		Books: postgres.NewBookStore(pool), Settings: fakeSettings{domain.DefaultSettings()}})
	job := &river.Job[CleanupArgs]{JobRow: &rivertype.JobRow{}, Args: CleanupArgs{V: 1}}
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tasks`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("disabled cleanup left %d task rows (err=%v), want 0", n, err)
	}
}

func TestCleanupSkipsWhileSameTypeActive(t *testing.T) {
	ctx := context.Background()
	pool := postgres.TestPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO tasks (id, type, status) VALUES ('active-1', 'BOOKS_PURGE', 'RUNNING')`); err != nil {
		t.Fatal(err)
	}
	w := NewDeletedBooksCleanupWorker(Deps{Pool: pool, Tasks: postgres.NewTaskStore(pool),
		Books: postgres.NewBookStore(pool)})
	job := &river.Job[CleanupArgs]{JobRow: &rivertype.JobRow{ID: 7}, Args: CleanupArgs{V: 1, RetentionDays: 30}}
	if err := w.Work(ctx, job); err != nil {
		t.Fatalf("work: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE type = 'BOOKS_PURGE'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("BOOKS_PURGE rows = %d err=%v, want only the pre-existing one", n, err)
	}
}

type failingAuditStore struct{ audit.Store }

func (failingAuditStore) Purge(context.Context, time.Time) (int64, error) {
	return 0, errors.New("boom")
}

func TestAuditRetentionFailureMarksTaskFailed(t *testing.T) {
	ctx := context.Background()
	pool := postgres.TestPool(t)
	w := NewAuditRetentionWorker(Deps{Pool: pool, Tasks: postgres.NewTaskStore(pool), AuditStore: failingAuditStore{}})
	job := &river.Job[AuditRetentionArgs]{JobRow: &rivertype.JobRow{}, Args: AuditRetentionArgs{V: 1}}
	if err := w.Work(ctx, job); err == nil {
		t.Fatal("want the purge error returned so River retries")
	}
	assertTaskRows(t, pool, domain.TaskTypeAuditRetentionPurge, "FAILED", 1)
	var msg string
	if err := pool.QueryRow(ctx, `SELECT error FROM tasks WHERE type = 'AUDIT_RETENTION_PURGE'`).Scan(&msg); err != nil ||
		msg != "purge audit log: boom" {
		t.Errorf("error = %q err=%v", msg, err)
	}
}
