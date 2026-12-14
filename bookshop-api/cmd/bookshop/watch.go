package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// watchDeps are the collaborators of the library watcher Manager.
type watchDeps struct {
	Libraries  *postgres.LibraryStore
	Resolver   *pathx.Resolver
	Gate       watcher.Gate
	Suppressor watcher.EventFilter
	Sync       *jobs.SyncSubmitter
	Sink       watcher.LibraryHealthSink
}

// newWatchManager builds the Manager over the index and filesystem. Locker is
// deliberately left unset: the sync worker holds the shared LibraryLock while
// it applies a change set, and the Manager taking it too would make the gate
// discard the Manager's own pending events on every flush. The Gate still
// drops events while a scan or sync owns the library.
func newWatchManager(d watchDeps) (*watcher.Manager, error) {
	cfg := watcher.ManagerConfig{
		Libraries: func(ctx context.Context) ([]domain.Library, error) {
			libs, err := d.Libraries.All(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]domain.Library, 0, len(libs))
			for _, l := range libs {
				out = append(out, *l)
			}
			return out, nil
		},
		Roots: func(lib domain.Library) ([]string, error) {
			roots := make([]string, 0, len(lib.Paths))
			for _, p := range lib.Paths {
				abs, err := d.Resolver.Resolve(pathx.RootLibrary, p.Path)
				if err != nil {
					return nil, err
				}
				roots = append(roots, abs)
			}
			return roots, nil
		},
		KnownFiles: d.Libraries.KnownFileCount,
		LoadKnown: func(ctx context.Context, id int64, remember func(string, int64, time.Time)) error {
			return d.Libraries.StreamKnownFiles(ctx, id, remember)
		},
		KnownUnder: d.Libraries.KnownUnder,
		KnownAmong: d.Libraries.KnownAmong,
		NewInotify: watcher.NewInotifyFactory(d.Resolver),
		NewPoll: watcher.NewPollFactory(d.Resolver, func(ctx context.Context, id int64) (watcher.PollSnapshot, error) {
			c, err := d.Libraries.OpenWatchSnapshot(ctx, id)
			if err != nil {
				return nil, err // never a typed-nil cursor inside the interface
			}
			return c, nil
		}, nil),
		NewDebouncer: func(domain.Library) *watcher.Debouncer {
			return watcher.NewDebouncer(watcher.DebouncerConfig{Stat: func(sub string) (watcher.FileStat, error) {
				abs, err := d.Resolver.Resolve(pathx.RootLibrary, sub)
				if err != nil {
					return watcher.FileStat{}, err
				}
				fi, err := os.Stat(abs)
				if err != nil {
					return watcher.FileStat{}, err
				}
				return watcher.FileStat{Size: fi.Size(), ModTime: fi.ModTime()}, nil
			}})
		},
		Gate:       d.Gate,
		Suppressor: d.Suppressor,
		Apply: func(ctx context.Context, libraryID int64, changes []watcher.Change) error {
			sc, err := toSyncChanges(changes)
			if err != nil {
				return err
			}
			return d.Sync.Submit(ctx, libraryID, sc)
		},
		Sink: d.Sink,
	}
	return watcher.NewManager(cfg)
}

// toSyncChanges maps watcher changes to LIBRARY_SYNC job changes.
func toSyncChanges(in []watcher.Change) ([]jobs.SyncChange, error) {
	out := make([]jobs.SyncChange, 0, len(in))
	for _, c := range in {
		var k string
		switch c.Kind {
		case watcher.ChangeCreated:
			k = jobs.SyncCreated
		case watcher.ChangeModified:
			k = jobs.SyncModified
		case watcher.ChangeDeleted:
			k = jobs.SyncDeleted
		case watcher.ChangeRenamed:
			k = jobs.SyncRenamed
		default:
			return nil, fmt.Errorf("unknown watcher change kind %d for %q", c.Kind, c.Path)
		}
		out = append(out, jobs.SyncChange{Kind: k, Path: c.Path, OldPath: c.OldPath})
	}
	return out, nil
}

// latchClearer is the narrow seam of *watcher.Manager used by the scan hook.
type latchClearer interface {
	FullScanSucceeded(libraryID int64) error
}

// scanSucceededHook returns the jobs.WithScanSucceeded callback (A99). The
// Manager is created after the job service, so it is late-bound through ref;
// a scan that completes before ref is stored is a no-op. The callback runs
// while the library lock may be held and so never blocks.
func scanSucceededHook(ref *atomic.Pointer[watcher.Manager]) func(int64) {
	return scanSucceededHookFor(func() latchClearer {
		if m := ref.Load(); m != nil {
			return m
		}
		return nil // not a typed-nil interface
	})
}

func scanSucceededHookFor(get func() latchClearer) func(int64) {
	return func(id int64) {
		m := get()
		if m == nil {
			return
		}
		if err := m.FullScanSucceeded(id); err != nil {
			slog.Warn("clear watcher latch after scan", "library", id, "error", err)
		}
	}
}

// scanWorkerOptions are the scan-worker options main wires in.
func scanWorkerOptions(ref *atomic.Pointer[watcher.Manager]) []jobs.ScanWorkerOption {
	return []jobs.ScanWorkerOption{jobs.WithScanSucceeded(scanSucceededHook(ref))}
}
