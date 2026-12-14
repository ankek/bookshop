package jobs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// Stable ids of the periodic jobs; they key re-registration.
const (
	PeriodicCleanupID = "deleted_books_cleanup"
	PeriodicRescanID  = "library_rescan"

	// PeriodicAuditRetentionID is always on when an audit store is present:
	// audit.retentionDays has no enabled flag (data-model.md), only a window.
	PeriodicAuditRetentionID = "audit_retention"
)

// CleanupInterval is the fixed schedule of the deleted-books cleanup: daily.
// There is no schedule editor (DEC-015); only enabled/retention are settings.
const CleanupInterval = 24 * time.Hour

// RescanTick is the fixed tick of the rescan trigger. IntervalHours is the
// per-library due threshold the worker applies on each tick, not the River
// interval; the tick equals the minimum interval (1h).
const RescanTick = time.Hour

// BuildPeriodicJobs returns the periodic jobs for a settings snapshot. Both are
// disabled by default, so the default snapshot yields none.
func BuildPeriodicJobs(js domain.JobSettings) []*river.PeriodicJob {
	var out []*river.PeriodicJob
	if js.DeletedBooksCleanup.Enabled {
		// Retention is resolved from the settings at run time (RetentionDays 0).
		out = append(out, river.NewPeriodicJob(
			river.PeriodicInterval(CleanupInterval),
			func() (river.JobArgs, *river.InsertOpts) {
				return CleanupArgs{V: CleanupArgsVersion}, &river.InsertOpts{Queue: QueueDefault}
			},
			&river.PeriodicJobOpts{ID: PeriodicCleanupID},
		))
	}
	if js.LibraryRescan.Enabled {
		out = append(out, river.NewPeriodicJob(
			river.PeriodicInterval(RescanTick),
			func() (river.JobArgs, *river.InsertOpts) {
				return RescanArgs{V: RescanArgsVersion}, &river.InsertOpts{Queue: QueueDefault}
			},
			&river.PeriodicJobOpts{ID: PeriodicRescanID},
		))
	}
	return out
}

// ApplySettings makes the registered periodic jobs match s.Jobs. It reports
// whether anything was re-registered: a snapshot whose jobs.* keys equal the
// last applied one (a change to any other setting) is a no-op.
func (s *RiverService) ApplySettings(_ context.Context, st domain.Settings) (bool, error) {
	s.periodicMu.Lock()
	defer s.periodicMu.Unlock()

	if s.periodicApplied && s.periodicJobs == st.Jobs {
		return false, nil
	}
	bundle := s.client.PeriodicJobs()
	bundle.RemoveManyByID(s.periodicIDs)
	s.periodicIDs = nil

	jobs := BuildPeriodicJobs(st.Jobs)
	auditOn := s.deps.AuditStore != nil
	if auditOn {
		jobs = append(jobs, BuildAuditRetentionJob())
	}
	if _, err := bundle.AddManySafely(jobs); err != nil {
		s.periodicApplied = false
		return false, fmt.Errorf("register periodic jobs: %w", err)
	}
	// River exposes no id on the job, so recompute them from the settings.
	if st.Jobs.DeletedBooksCleanup.Enabled {
		s.periodicIDs = append(s.periodicIDs, PeriodicCleanupID)
	}
	if st.Jobs.LibraryRescan.Enabled {
		s.periodicIDs = append(s.periodicIDs, PeriodicRescanID)
	}
	if auditOn {
		s.periodicIDs = append(s.periodicIDs, PeriodicAuditRetentionID)
	}
	s.periodicJobs, s.periodicApplied = st.Jobs, true
	s.log.Info("periodic jobs registered", "cleanup", st.Jobs.DeletedBooksCleanup.Enabled,
		"rescan", st.Jobs.LibraryRescan.Enabled, "audit_retention", auditOn)
	return true, nil
}

// PeriodicJobIDs returns the ids of the currently registered periodic jobs.
func (s *RiverService) PeriodicJobIDs() []string {
	s.periodicMu.Lock()
	defer s.periodicMu.Unlock()
	return slices.Clone(s.periodicIDs)
}

// registerPeriodic applies the stored settings snapshot; called from Start.
func (s *RiverService) registerPeriodic(ctx context.Context) error {
	if s.deps.Settings == nil {
		return nil
	}
	st, err := s.deps.Settings.Load(ctx)
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}
	_, err = s.ApplySettings(ctx, st)
	return err
}
