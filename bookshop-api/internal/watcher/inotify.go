package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/fsnotify/fsnotify"

	"github.com/bookshop-app/bookshop/internal/pathx"
)

// inotifyWatcher is the slice of *fsnotify.Watcher the backend uses. It exists
// so tests can inject ENOSPC, unsupported-filesystem and runtime errors.
type inotifyWatcher interface {
	Add(path string) error
	Events() <-chan fsnotify.Event
	Errors() <-chan error
	Close() error
}

// fsnotifyAdapter adapts *fsnotify.Watcher (exported channel fields) to
// inotifyWatcher.
type fsnotifyAdapter struct{ w *fsnotify.Watcher }

func (a fsnotifyAdapter) Add(p string) error            { return a.w.Add(p) }
func (a fsnotifyAdapter) Events() <-chan fsnotify.Event { return a.w.Events }
func (a fsnotifyAdapter) Errors() <-chan error          { return a.w.Errors }
func (a fsnotifyAdapter) Close() error                  { return a.w.Close() }

func newFsnotifyWatcher() (inotifyWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return fsnotifyAdapter{w}, nil
}

// InotifyBackend implements Backend on fsnotify. Every directory is resolved
// through pathx.Resolver before it is watched, new directories are watched
// recursively, and any condition that makes inotify unusable is reported as a
// FallbackError (at Start) or on Fallback() (at runtime).
type InotifyBackend struct {
	resolver *pathx.Resolver
	newW     func() (inotifyWatcher, error)

	mu       sync.Mutex
	w        inotifyWatcher
	out      chan Change
	fallback chan *FallbackError
	done     chan struct{}
	closed   bool
	wg       sync.WaitGroup
}

// NewInotifyBackend builds a backend whose watched directories are confined
// to the library root of res.
func NewInotifyBackend(res *pathx.Resolver) *InotifyBackend {
	return &InotifyBackend{resolver: res, newW: newFsnotifyWatcher}
}

// newInotifyBackendWith injects the watcher factory (tests).
func newInotifyBackendWith(res *pathx.Resolver, f func() (inotifyWatcher, error)) *InotifyBackend {
	return &InotifyBackend{resolver: res, newW: f}
}

// Mechanism implements Backend.
func (b *InotifyBackend) Mechanism() string { return MechanismInotify }

// Fallback delivers at most one FallbackError if the backend dies at runtime
// (after Start succeeded). The change channel is closed right after.
func (b *InotifyBackend) Fallback() <-chan *FallbackError { return b.fallback }

// Start implements Backend. roots are absolute library folders under the
// resolver's library root; emitted Change paths are relative to the library content
// root (book_files.file_sub_path form, slash separated).
func (b *InotifyBackend) Start(roots []string) (<-chan Change, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.w != nil || b.closed {
		return nil, errors.New("watcher: inotify backend already started")
	}
	w, err := b.newW()
	if err != nil {
		return nil, classifyInotifyErr(err)
	}
	cleanRoots := make([]string, 0, len(roots))
	for _, r := range roots {
		abs, err := b.resolver.Resolve(pathx.RootLibrary, r)
		if err != nil {
			_ = w.Close()
			return nil, fmt.Errorf("watcher: root %q: %w", r, err)
		}
		cleanRoots = append(cleanRoots, abs)
	}
	for _, r := range cleanRoots {
		if _, err := b.addTree(w, r, nil); err != nil {
			_ = w.Close()
			return nil, classifyInotifyErr(err)
		}
	}
	b.w = w
	b.out = make(chan Change, 256)
	b.fallback = make(chan *FallbackError, 1)
	b.done = make(chan struct{})
	b.wg.Add(1)
	go b.loop(w, cleanRoots)
	return b.out, nil
}

// Close implements Backend. Safe to call more than once.
func (b *InotifyBackend) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	w, done := b.w, b.done
	b.mu.Unlock()
	if w == nil {
		return nil
	}
	close(done)
	err := w.Close()
	b.wg.Wait()
	return err
}

// Run is a convenience for callers holding a context: it closes the backend
// when ctx is cancelled.
func (b *InotifyBackend) Run(ctx context.Context) {
	go func() {
		<-ctx.Done()
		_ = b.Close()
	}()
}

// addTree watches dir and every directory below it, confined through the
// resolver. Symlinked directories are not followed. If onFile is non-nil it is
// called for each regular file found (used to cover the create/watch race).
func (b *InotifyBackend) addTree(w inotifyWatcher, dir string, onFile func(abs string)) (int, error) {
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir {
				return err
			}
			return nil // vanished or unreadable below the root: skip
		}
		if !d.IsDir() {
			if onFile != nil && d.Type().IsRegular() {
				onFile(p)
			}
			return nil
		}
		abs, rerr := b.resolver.Resolve(pathx.RootLibrary, p)
		if rerr != nil {
			return filepath.SkipDir
		}
		if aerr := w.Add(abs); aerr != nil {
			if isFallbackErr(aerr) || p == dir {
				return aerr
			}
			return filepath.SkipDir // raced with removal
		}
		n++
		return nil
	})
	return n, err
}

func (b *InotifyBackend) loop(w inotifyWatcher, roots []string) {
	defer b.wg.Done()
	defer close(b.out)
	events, errs := w.Events(), w.Errors()
	for {
		select {
		case <-b.done:
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if !b.handle(w, roots, ev) {
				return
			}
		case err, ok := <-errs:
			if !ok {
				return
			}
			b.fail(classifyInotifyErr(err))
			return
		}
	}
}

func (b *InotifyBackend) fail(fe *FallbackError) {
	select {
	case b.fallback <- fe:
	default:
	}
}

func (b *InotifyBackend) emit(c Change) bool {
	select {
	case b.out <- c:
		return true
	case <-b.done:
		return false
	}
}

// handle translates one event. It returns false when the backend must stop.
func (b *InotifyBackend) handle(w inotifyWatcher, roots []string, ev fsnotify.Event) bool {
	// The writability probe's temp file (A142) is not library content; drop
	// every op on it. true keeps the loop running.
	if strings.HasPrefix(filepath.Base(ev.Name), pathx.WriteProbePrefix) {
		return true
	}
	abs, err := b.resolver.Resolve(pathx.RootLibrary, ev.Name)
	if err != nil {
		return true // outside confinement: ignore
	}
	rel, ok := b.subPath(roots, abs)
	if !ok {
		return true
	}
	switch {
	case ev.Has(fsnotify.Create):
		if isRealDir(abs) {
			// New directory: watch it recursively and report files already in
			// it (they may have been created before the watch was added).
			_, aerr := b.addTree(w, abs, func(f string) {
				if r, ok := b.subPath(roots, f); ok {
					b.emit(Change{Kind: ChangeCreated, Path: r})
				}
			})
			if aerr != nil && isFallbackErr(aerr) {
				b.fail(classifyInotifyErr(aerr))
				return false
			}
			return true
		}
		return b.emit(Change{Kind: ChangeCreated, Path: rel})
	case ev.Has(fsnotify.Write):
		return b.emit(Change{Kind: ChangeModified, Path: rel})
	case ev.Has(fsnotify.Remove), ev.Has(fsnotify.Rename):
		// inotify reports the old name as Rename and the new one as Create,
		// so a rename is a delete here; the debouncer pairs them if it can.
		return b.emit(Change{Kind: ChangeDeleted, Path: rel})
	}
	return true // Chmod and anything else: ignored
}

// subPath reports whether abs lies strictly inside one of roots and returns it
// in book_files.file_sub_path form: relative to the library CONTENT root, not to
// the library folder. Those differ whenever a library's path is not "." (a
// library over "Fiction" stores "Fiction/a.epub"), and the debouncer, the sync
// job and the index all key on the content-root form. The folder itself is not
// reported.
func (b *InotifyBackend) subPath(roots []string, abs string) (string, bool) {
	for _, r := range roots {
		rel, err := filepath.Rel(r, abs)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			continue
		}
		sub, err := b.resolver.Rel(pathx.RootLibrary, abs)
		if err != nil {
			continue
		}
		return filepath.ToSlash(sub), true
	}
	return "", false
}

func isRealDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

// isFallbackErr reports errors that mean inotify itself is unusable (as
// opposed to one directory racing with deletion).
func isFallbackErr(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EMFILE) ||
		errors.Is(err, syscall.ENFILE) || isUnsupportedFS(err)
}

func isUnsupportedFS(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EINVAL)
}

// classifyInotifyErr maps an fsnotify error to a FallbackError with its reason.
func classifyInotifyErr(err error) *FallbackError {
	switch {
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		return &FallbackError{Reason: ReasonInotifyLimit}
	case isUnsupportedFS(err):
		return &FallbackError{Reason: ReasonUnsupportedFS}
	default:
		return &FallbackError{Reason: ReasonWatcherError}
	}
}
