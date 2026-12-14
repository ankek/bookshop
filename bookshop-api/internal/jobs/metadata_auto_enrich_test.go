package jobs_test

// T035: the METADATA_AUTO_ENRICH job (FR-036, A13, NFR-03). Real PostgreSQL and
// River, fake providers. One live service per top-level test.

import (
	"context"
	"errors"
	"testing"

	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

func (e *mrEnv) autoQueue() {
	e.enr.AutoQueue = jobs.NewMetadataRefreshQueue(e.svc.Projection())
}

func (e *mrEnv) autoTask(t *testing.T) (id, status string) {
	t.Helper()
	if err := e.pool.QueryRow(context.Background(),
		`SELECT id, status FROM tasks WHERE type = 'METADATA_AUTO_ENRICH' ORDER BY started_at NULLS LAST, id LIMIT 1`).Scan(&id, &status); err != nil {
		t.Fatalf("auto task: %v", err)
	}
	return id, status
}

func TestMetadataAutoEnrichWorkerFillsGapsAsSystemWithoutReviewOrAudit(t *testing.T) {
	e := newMREnv(t, 4)
	e.autoQueue()
	e.ol.set(mrFound(provider.OpenLibrary))
	e.start(t)

	if err := e.enr.QueueAutoEnrich(context.Background(), e.books); err != nil {
		t.Fatalf("QueueAutoEnrich: %v", err)
	}
	id, _ := e.autoTask(t)
	e.waitStatus(t, id, "COMPLETED")

	status, processed, total := e.taskStatus(t, id)
	if status != "COMPLETED" || processed != 4 || total != 4 {
		t.Errorf("task = %s %d/%d, want COMPLETED 4/4", status, processed, total)
	}
	// FILL_GAPS and no review: the weak (authorless, 60) match still applies
	// only when >= threshold 80, so it becomes a proposal-free outcome set; what
	// matters is that no OVERWRITE happened and nothing needs a reviewer.
	var kind string
	if err := e.pool.QueryRow(context.Background(), `SELECT kind FROM river_job WHERE kind LIKE 'metadata_%' ORDER BY id LIMIT 1`).Scan(&kind); err != nil || kind != jobs.KindMetadataAutoEnrich {
		t.Errorf("job kind = %q (%v), want %s", kind, err, jobs.KindMetadataAutoEnrich)
	}
	if n := e.n(t, `SELECT count(*) FROM audit_log WHERE action = 'METADATA_REFRESH_START'`); n != 0 {
		t.Errorf("METADATA_REFRESH_START rows = %d, want 0", n)
	}
	if n := e.n(t, `SELECT count(*) FROM tasks WHERE type = 'METADATA_REFRESH'`); n != 0 {
		t.Errorf("refresh tasks = %d, want 0", n)
	}
	if n := e.n(t, `SELECT count(*) FROM metadata_refresh_items WHERE task_id = $1 AND outcome = 'PENDING'`, id); n != 0 {
		t.Errorf("pending rows = %d after completion, want 0", n)
	}
}

func TestMetadataAutoEnrichAppendsToTheActiveRunAndNeverBlocksAUserRefresh(t *testing.T) {
	e := newMREnv(t, 5) // not started: the auto task stays QUEUED (active)
	e.autoQueue()
	ctx := context.Background()

	if err := e.enr.QueueAutoEnrich(ctx, e.books[:2]); err != nil {
		t.Fatal(err)
	}
	if err := e.enr.QueueAutoEnrich(ctx, e.books[1:4]); err != nil {
		t.Fatal(err)
	}
	if n := e.n(t, `SELECT count(*) FROM tasks WHERE type = 'METADATA_AUTO_ENRICH'`); n != 1 {
		t.Fatalf("auto tasks = %d, want 1", n)
	}
	if n := e.n(t, `SELECT count(*) FROM river_job WHERE kind = 'metadata_auto_enrich'`); n != 1 {
		t.Errorf("auto jobs = %d, want 1", n)
	}
	id, _ := e.autoTask(t)
	if got := len(e.outcomes(t, id)); got != 4 {
		t.Errorf("ledger rows = %d, want 4 distinct books", got)
	}

	// A user refresh runs next to the active auto run (separate type, A13).
	res, err := e.enr.StartRefresh(ctx, enrich.StartRefreshInput{
		User: mrAdmin, LibraryID: &e.lib, Mode: metadata.ModeOverwrite,
	})
	if err != nil {
		t.Fatalf("StartRefresh while an auto run is active: %v", err)
	}
	if res.TaskID == id {
		t.Error("user refresh reused the auto task")
	}
	// A second user refresh is still the usual 409.
	in := mrFillGaps(60)
	in.LibraryID = &e.lib
	if _, err := e.enr.StartRefresh(ctx, in); !errors.Is(err, enrich.ErrRefreshAlreadyRunning) {
		t.Errorf("second user refresh = %v, want ErrRefreshAlreadyRunning", err)
	}
}

func TestMetadataAutoEnrichOffEnqueuesNothingAndTouchesNoProvider(t *testing.T) {
	// The setting gate lives in the cmd decorator (never calls QueueAutoEnrich
	// when off). With nothing queued and a live service, no task, job, ledger
	// row or provider call may appear.
	e := newMREnv(t, 3)
	e.autoQueue()
	e.ol.set(mrFound(provider.OpenLibrary))
	e.start(t)

	if n := e.n(t, `SELECT count(*) FROM tasks WHERE type = 'METADATA_AUTO_ENRICH'`); n != 0 {
		t.Errorf("auto tasks = %d, want 0", n)
	}
	if n := e.n(t, `SELECT count(*) FROM river_job WHERE kind = 'metadata_auto_enrich'`); n != 0 {
		t.Errorf("auto jobs = %d, want 0", n)
	}
	if e.ol.searchCount() != 0 || e.gb.searchCount() != 0 {
		t.Errorf("provider searches = %d/%d, want 0", e.ol.searchCount(), e.gb.searchCount())
	}
}
