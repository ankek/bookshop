package watcher

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/bookshop-app/bookshop/internal/pathx"
)

type fakeInotify struct {
	addErr  error
	added   []string
	events  chan fsnotify.Event
	errs    chan error
	closeFn func()
}

func newFakeInotify() *fakeInotify {
	return &fakeInotify{events: make(chan fsnotify.Event, 16), errs: make(chan error, 4)}
}
func (f *fakeInotify) Add(p string) error {
	if f.addErr != nil {
		return f.addErr
	}
	f.added = append(f.added, p)
	return nil
}
func (f *fakeInotify) Events() <-chan fsnotify.Event { return f.events }
func (f *fakeInotify) Errors() <-chan error          { return f.errs }
func (f *fakeInotify) Close() error                  { return nil }

func inotifyFixture(t *testing.T) (*pathx.Resolver, string) {
	t.Helper()
	lib, imp := t.TempDir(), t.TempDir()
	res, err := pathx.New(lib, imp, false)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(res.RootPath(pathx.RootLibrary), "lib1")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return res, root
}

func TestInotifyStartFallbackReasons(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"enospc", &os.PathError{Op: "add", Path: "x", Err: syscall.ENOSPC}, ReasonInotifyLimit},
		{"emfile", syscall.EMFILE, ReasonInotifyLimit},
		{"unsupported", syscall.EOPNOTSUPP, ReasonUnsupportedFS},
		{"enosys", syscall.ENOSYS, ReasonUnsupportedFS},
		{"other", errors.New("boom"), ReasonWatcherError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, root := inotifyFixture(t)
			fk := newFakeInotify()
			fk.addErr = tc.err
			b := newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })
			_, err := b.Start([]string{root})
			var fe *FallbackError
			if !errors.As(err, &fe) || fe.Reason != tc.reason {
				t.Fatalf("err = %v, want FallbackError %s", err, tc.reason)
			}
		})
	}
}

func TestInotifyStartFactoryError(t *testing.T) {
	res, root := inotifyFixture(t)
	b := newInotifyBackendWith(res, func() (inotifyWatcher, error) { return nil, syscall.EMFILE })
	_, err := b.Start([]string{root})
	var fe *FallbackError
	if !errors.As(err, &fe) || fe.Reason != ReasonInotifyLimit {
		t.Fatalf("err = %v", err)
	}
}

func TestInotifyConfinement(t *testing.T) {
	res, root := inotifyFixture(t)
	fk := newFakeInotify()
	b := newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })

	if _, err := b.Start([]string{t.TempDir()}); !errors.Is(err, pathx.ErrOutsideRoot) {
		t.Fatalf("outside root err = %v", err)
	}
	if _, err := b.Start([]string{root}); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if len(fk.added) != 2 { // lib1 and lib1/sub
		t.Fatalf("added = %v", fk.added)
	}
	// An event outside the confined tree is ignored.
	fk.events <- fsnotify.Event{Name: "/etc/passwd", Op: fsnotify.Write}
	fk.events <- fsnotify.Event{Name: filepath.Join(root, "a.epub"), Op: fsnotify.Write}
	select {
	case c := <-b.out:
		if c.Kind != ChangeModified || c.Path != "lib1/a.epub" {
			t.Fatalf("change = %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no change")
	}
}

func TestInotifyEventTranslation(t *testing.T) {
	res, root := inotifyFixture(t)
	fk := newFakeInotify()
	b := newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })
	out, err := b.Start([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	fk.events <- fsnotify.Event{Name: filepath.Join(root, "sub", "b.pdf"), Op: fsnotify.Create}
	fk.events <- fsnotify.Event{Name: filepath.Join(root, "sub", "b.pdf"), Op: fsnotify.Chmod}
	fk.events <- fsnotify.Event{Name: filepath.Join(root, "sub", "b.pdf"), Op: fsnotify.Rename}
	fk.events <- fsnotify.Event{Name: filepath.Join(root, "sub", "c.pdf"), Op: fsnotify.Remove}
	want := []Change{
		{Kind: ChangeCreated, Path: "lib1/sub/b.pdf"},
		{Kind: ChangeDeleted, Path: "lib1/sub/b.pdf"},
		{Kind: ChangeDeleted, Path: "lib1/sub/c.pdf"},
	}
	for _, w := range want {
		select {
		case c := <-out:
			if c != w {
				t.Fatalf("got %+v want %+v", c, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timeout waiting for %+v", w)
		}
	}
}

func TestInotifyRuntimeError(t *testing.T) {
	cases := []struct {
		err    error
		reason string
	}{
		{syscall.ENOSPC, ReasonInotifyLimit},
		{fsnotify.ErrEventOverflow, ReasonWatcherError},
		{errors.New("read failed"), ReasonWatcherError},
	}
	for _, tc := range cases {
		res, root := inotifyFixture(t)
		fk := newFakeInotify()
		b := newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })
		out, err := b.Start([]string{root})
		if err != nil {
			t.Fatal(err)
		}
		fk.errs <- tc.err
		select {
		case fe := <-b.Fallback():
			if fe.Reason != tc.reason {
				t.Fatalf("reason = %s want %s", fe.Reason, tc.reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no fallback signal")
		}
		select {
		case _, ok := <-out:
			if ok {
				t.Fatal("unexpected change")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("change channel not closed")
		}
		_ = b.Close()
	}
}

func TestInotifyRealFsnotify(t *testing.T) {
	res, root := inotifyFixture(t)
	b := NewInotifyBackend(res)
	out, err := b.Start([]string{root})
	if err != nil {
		var fe *FallbackError
		if errors.As(err, &fe) {
			t.Skipf("inotify unavailable: %s", fe.Reason)
		}
		t.Fatal(err)
	}
	defer b.Close()

	wait := func(path string, kinds ...ChangeKind) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case c := <-out:
				if c.Path != path {
					continue
				}
				if slices.Contains(kinds, c.Kind) {
					return
				}
			case <-deadline:
				t.Fatalf("timeout waiting for %s", path)
			}
		}
	}

	if err := os.WriteFile(filepath.Join(root, "top.epub"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wait("lib1/top.epub", ChangeCreated)

	// New subdirectory, then a file inside it: must be picked up recursively.
	nested := filepath.Join(root, "Author", "Series")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(nested, "book.pdf"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	wait("lib1/Author/Series/book.pdf", ChangeCreated, ChangeModified)

	if err := os.Remove(filepath.Join(root, "top.epub")); err != nil {
		t.Fatal(err)
	}
	wait("lib1/top.epub", ChangeDeleted)

	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-out; ok {
		t.Fatal("channel should be closed after Close")
	}
}

// TestInotifyProbeNameFiltered covers FR-014 / SC-006: events for the
// writability-probe temp file (isWritable's ".bookshop-write-check-*") must not
// surface as a Change, while a normal book still does.
func TestInotifyProbeNameFiltered(t *testing.T) {
	const probe = pathx.WriteProbePrefix + "123"
	cases := []struct {
		name string
		rel  []string
		op   fsnotify.Op
	}{
		{"root create", []string{probe}, fsnotify.Create},
		{"root write", []string{probe}, fsnotify.Write},
		{"root remove", []string{probe}, fsnotify.Remove},
		{"sub create", []string{"sub", probe}, fsnotify.Create},
		{"sub write", []string{"sub", probe}, fsnotify.Write},
		{"sub remove", []string{"sub", probe}, fsnotify.Remove},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, root := inotifyFixture(t)
			fk := newFakeInotify()
			b := newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })
			out, err := b.Start([]string{root})
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			fk.events <- fsnotify.Event{Name: filepath.Join(append([]string{root}, tc.rel...)...), Op: tc.op}
			// Sentinel: events are handled in order, so once the book Change
			// arrives, any probe Change would already have been delivered first.
			fk.events <- fsnotify.Event{Name: filepath.Join(root, "book.epub"), Op: fsnotify.Create}
			select {
			case c := <-out:
				want := Change{Kind: ChangeCreated, Path: "lib1/book.epub"}
				if c != want {
					t.Fatalf("probe event leaked a change: got %+v, want first change %+v", c, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("no change for book.epub")
			}
		})
	}
}

// TestInotifyProbeNameControlBook: a normal book Create still emits ChangeCreated.
func TestInotifyProbeNameControlBook(t *testing.T) {
	res, root := inotifyFixture(t)
	fk := newFakeInotify()
	b := newInotifyBackendWith(res, func() (inotifyWatcher, error) { return fk, nil })
	out, err := b.Start([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	fk.events <- fsnotify.Event{Name: filepath.Join(root, "book.epub"), Op: fsnotify.Create}
	select {
	case c := <-out:
		if want := (Change{Kind: ChangeCreated, Path: "lib1/book.epub"}); c != want {
			t.Fatalf("got %+v want %+v", c, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no change")
	}
}
