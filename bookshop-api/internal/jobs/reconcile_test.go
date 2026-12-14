package jobs_test

// T007 (TDD red): the startup reconciler. A tasks row left non-terminal with no
// River job behind it (a crash between the two writes, or a purged job) is
// marked FAILED when the service starts, and a new scan is accepted
// afterwards. Message source: research.md ("interrupted; no pending retry")
// and tasks.md T014.

import (
	"context"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const reconcileMessage = "interrupted; no pending retry"

func TestReconcileOrphanTaskRowsAreFailedAtStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   string
		run  bool // advance the row to RUNNING before the "crash"
	}{
		{"queued", "00000000-0000-4000-8000-0000000000c1", false},
		{"running", "00000000-0000-4000-8000-0000000000c2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := postgres.TestPool(t)
			libID, root := semLibrary(t, pool, 3)
			ctx := context.Background()
			store := postgres.NewTaskStore(pool)

			// A task row with no river job at all (job_id points nowhere).
			if err := store.CreateTx(ctx, pool, tc.id, domain.TaskTypeLibraryScan, &libID, 987654321); err != nil {
				t.Fatalf("seed orphan row: %v", err)
			}
			if tc.run {
				if err := store.Start(ctx, tc.id); err != nil {
					t.Fatalf("mark RUNNING: %v", err)
				}
			}

			svc := semStart(t, pool, root)

			got := semWaitTask(t, pool, tc.id, "orphan row FAILED", func(x *domain.Task) bool {
				return x.Status.Terminal()
			})
			if got.Status != domain.TaskFailed {
				t.Fatalf("status = %s, want FAILED", got.Status)
			}
			if got.Error == nil || *got.Error != reconcileMessage {
				msg := "<nil>"
				if got.Error != nil {
					msg = *got.Error
				}
				t.Errorf("error = %q, want %q", msg, reconcileMessage)
			}

			// The active-run slot is free again: a new scan is accepted.
			if _, err := svc.Submit(ctx, domain.TaskTypeLibraryScan, &libID,
				jobs.ScanArgs{V: jobs.ScanArgsVersion, LibraryID: libID}); err != nil {
				t.Fatalf("new scan after reconcile: %v", err)
			}
		})
	}
}
