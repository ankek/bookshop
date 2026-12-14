package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// RescanArgsVersion is the current RescanArgs schema version.
const RescanArgsVersion = 1

// KindLibraryRescan is the stable River kind for the periodic rescan trigger.
const KindLibraryRescan = "library_rescan"

// RescanArgs are the arguments of the periodic rescan trigger. It is a
// periodic job, so it has no task row; the LIBRARY_SCAN tasks it submits do.
type RescanArgs struct {
	V int `json:"v"`
}

// Version returns the args schema version.
func (a RescanArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (RescanArgs) Kind() string { return KindLibraryRescan }

// Submitter is the part of Service the rescan worker needs. It is the same
// Submit path the API uses, so the scans it starts are ordinary LIBRARY_SCAN
// tasks (FR-J-10) that keep the scanner's zero-file guard.
type Submitter interface {
	Submit(ctx context.Context, t domain.TaskType, libraryID *int64, args Args) (*domain.Task, error)
}

// LibraryRescanWorker turns one hourly periodic tick into a LIBRARY_SCAN for
// the most overdue library. An active scan makes the tick a logged no-op.
type LibraryRescanWorker struct {
	river.WorkerDefaults[RescanArgs]
	deps Deps
}

// NewLibraryRescanWorker builds the worker. d.Submitter, d.Libraries and
// d.Tasks are required; d.Settings (optional) supplies the due interval.
func NewLibraryRescanWorker(d Deps) *LibraryRescanWorker { return &LibraryRescanWorker{deps: d} }

// RegisterRescanWorker adds the rescan worker to the River registry.
func RegisterRescanWorker(w *river.Workers, d Deps) error {
	if d.Submitter == nil || d.Libraries == nil || d.Tasks == nil {
		return errors.New("jobs: LibraryRescanWorker needs Submitter, Libraries and Tasks")
	}
	return river.AddWorkerSafely(w, NewLibraryRescanWorker(d))
}

// Work implements river.Worker.
func (w *LibraryRescanWorker) Work(ctx context.Context, job *river.Job[RescanArgs]) error {
	return DispatchVersion(job.Args, map[int]func(RescanArgs) error{
		1: func(RescanArgs) error { return w.rescanV1(ctx) },
	})
}

func (w *LibraryRescanWorker) log() *slog.Logger {
	if w.deps.Logger != nil {
		return w.deps.Logger
	}
	return slog.Default()
}

// rescanV1 handles one hourly tick. LIBRARY_SCAN is limited to one active run,
// so a tick submits exactly one scan: the most overdue library. Never-scanned
// libraries go first, then the oldest last scan; libraries scanned within the
// interval are left alone. Because each scan makes its library the freshest,
// consecutive ticks walk through all libraries instead of starving the rest.
func (w *LibraryRescanWorker) rescanV1(ctx context.Context) error {
	interval := time.Duration(domain.DefaultLibraryRescanIntervalHrs) * time.Hour
	if w.deps.Settings != nil {
		st, err := w.deps.Settings.Load(ctx)
		if err != nil {
			return fmt.Errorf("load settings: %w", err)
		}
		if !st.Jobs.LibraryRescan.Enabled {
			w.log().DebugContext(ctx, "periodic rescan disabled; skipping")
			return nil
		}
		hours := max(st.Jobs.LibraryRescan.IntervalHours, domain.MinLibraryRescanIntervalHrs)
		interval = time.Duration(hours) * time.Hour
	}

	libs, err := w.deps.Libraries.List(ctx, &domain.User{Admin: true})
	if err != nil {
		return fmt.Errorf("list libraries: %w", err)
	}
	last, err := w.deps.Tasks.LastScanByLibrary(ctx)
	if err != nil {
		return err
	}

	var (
		pick   *domain.Library
		pickAt time.Time // zero = never scanned
	)
	cutoff := time.Now().Add(-interval)
	for _, lib := range libs {
		at, scanned := last[lib.ID]
		if scanned && at.After(cutoff) {
			continue
		}
		if pick == nil || (!pickAt.IsZero() && (!scanned || at.Before(pickAt))) {
			pick, pickAt = lib, at
		}
	}
	if pick == nil {
		w.log().DebugContext(ctx, "periodic rescan: no library is due")
		return nil
	}

	id := pick.ID
	_, err = w.deps.Submitter.Submit(ctx, domain.TaskTypeLibraryScan, &id,
		ScanArgs{V: ScanArgsVersion, LibraryID: id})
	switch {
	case errors.Is(err, ErrAlreadyRunning):
		w.log().InfoContext(ctx, "periodic rescan skipped: a scan is already active", "library_id", id)
		return nil
	case err != nil:
		return fmt.Errorf("submit rescan of library %d: %w", id, err)
	}
	w.log().InfoContext(ctx, "periodic rescan submitted", "library_id", id)
	return nil
}
