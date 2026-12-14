package enrich_test

// T035: QueueAutoEnrich (FR-036, A13): create-or-append to the active
// METADATA_AUTO_ENRICH task, FILL_GAPS, no review, system actor, no provider
// touched. Real PostgreSQL; the queue fake writes the task row like
// Projection.SubmitTx.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type aeQueue struct {
	tasks *postgres.TaskStore
	mu    sync.Mutex
	n     int
	runs  []enrich.RefreshRun
}

func (q *aeQueue) SubmitAutoEnrichTx(ctx context.Context, tx pgx.Tx, run enrich.RefreshRun) (string, error) {
	q.mu.Lock()
	q.n++
	n := q.n
	q.runs = append(q.runs, run)
	q.mu.Unlock()
	id := fmt.Sprintf("ae-q-%d", n)
	if err := q.tasks.CreateTx(ctx, tx, id, domain.TaskTypeMetadataAutoEnrich, nil, int64(1000+n)); err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			return "", enrich.ErrAutoEnrichActive
		}
		return "", err
	}
	return id, nil
}

func newAEEnv(t *testing.T) (*rfEnv, *aeQueue) {
	t.Helper()
	e := newRFEnv(t)
	q := &aeQueue{tasks: postgres.NewTaskStore(e.pool)}
	e.svc.AutoQueue = q
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM tasks WHERE type = 'METADATA_AUTO_ENRICH'`); err != nil {
		t.Fatal(err)
	}
	return e, q
}

func TestQueueAutoEnrichCreatesFillGapsSystemRunAndAppendsToTheActiveOne(t *testing.T) {
	e, q := newAEEnv(t)
	ctx := context.Background()
	b1 := e.book(t, rfBook{title: "AE One"})
	b2 := e.book(t, rfBook{title: "AE Two"})
	b3 := e.book(t, rfBook{title: "AE Three"})

	if err := e.svc.QueueAutoEnrich(ctx, []int64{b1, b2}); err != nil {
		t.Fatalf("first QueueAutoEnrich: %v", err)
	}
	// Overlapping ids are ON CONFLICT DO NOTHING; b3 is new.
	if err := e.svc.QueueAutoEnrich(ctx, []int64{b2, b3}); err != nil {
		t.Fatalf("second QueueAutoEnrich: %v", err)
	}

	if n := count(t, e.pool, `SELECT count(*) FROM tasks WHERE type = 'METADATA_AUTO_ENRICH'`); n != 1 {
		t.Fatalf("auto tasks = %d, want 1 (append to the active one)", n)
	}
	if q.n != 1 {
		t.Errorf("queue submits = %d, want 1", q.n)
	}
	var task string
	if err := e.pool.QueryRow(ctx, `SELECT id FROM tasks WHERE type = 'METADATA_AUTO_ENRICH'`).Scan(&task); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items WHERE task_id = $1 AND outcome = 'PENDING'`, task); n != 3 {
		t.Errorf("ledger rows = %d, want 3 distinct PENDING", n)
	}
	run := q.runs[0]
	if run.Mode != metadata.ModeFillGaps || run.Review {
		t.Errorf("run = %+v, want FILL_GAPS without review", run)
	}
	// The refresh task of the fixture is untouched: a user refresh is never blocked.
	if n := count(t, e.pool, `SELECT count(*) FROM tasks WHERE type = 'METADATA_REFRESH' AND status = 'QUEUED'`); n != 1 {
		t.Errorf("refresh tasks = %d, want the fixture's 1 untouched", n)
	}
	// No audit row of any kind (no METADATA_REFRESH_START for the system actor).
	if n := count(t, e.pool, `SELECT count(*) FROM audit_log WHERE action = 'METADATA_REFRESH_START'`); n != 0 {
		t.Errorf("METADATA_REFRESH_START rows = %d, want 0", n)
	}
}

func TestQueueAutoEnrichSeesBooksOfEveryLibraryAndSkipsDeleted(t *testing.T) {
	e, _ := newAEEnv(t)
	ctx := context.Background()
	live := e.book(t, rfBook{title: "AE Live"})
	gone := e.book(t, rfBook{title: "AE Gone"})
	if _, err := e.pool.Exec(ctx, `UPDATE books SET deleted = true WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.QueueAutoEnrich(ctx, []int64{live, gone}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items i JOIN tasks t ON t.id = i.task_id
		WHERE t.type = 'METADATA_AUTO_ENRICH' AND i.book_id = $1`, live); n != 1 {
		t.Errorf("live book rows = %d, want 1", n)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items i JOIN tasks t ON t.id = i.task_id
		WHERE t.type = 'METADATA_AUTO_ENRICH' AND i.book_id = $1`, gone); n != 0 {
		t.Errorf("deleted book rows = %d, want 0", n)
	}
}

func TestQueueAutoEnrichNoIDsOrNoQueue(t *testing.T) {
	e, _ := newAEEnv(t)
	ctx := context.Background()
	if err := e.svc.QueueAutoEnrich(ctx, nil); err != nil {
		t.Fatalf("empty ids: %v", err)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM tasks WHERE type = 'METADATA_AUTO_ENRICH'`); n != 0 {
		t.Errorf("auto tasks = %d for empty ids, want 0", n)
	}
	e.svc.AutoQueue = nil
	if err := e.svc.QueueAutoEnrich(ctx, []int64{1}); err == nil {
		t.Error("QueueAutoEnrich without a queue succeeded")
	}
}
