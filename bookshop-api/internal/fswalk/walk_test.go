package fswalk

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/pathx"
)

// fixture is a real temp tree behind a pathx.NewMulti resolver:
//
//	base/library    primary root (logical ".")
//	base/library2   extra root "library2"
//	base/outside    in no root
//	base/import     import root
type fixture struct {
	base, lib, lib2, outside string
	r                        *pathx.Resolver
}

func mustMkdir(t testing.TB, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t testing.TB, p, body string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mustLink creates a symlink or skips the test where symlinks are unsupported.
func mustLink(t testing.TB, target, link string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(link))
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{base: base}
	f.lib = filepath.Join(base, "library")
	f.lib2 = filepath.Join(base, "library2")
	f.outside = filepath.Join(base, "outside")
	imp := filepath.Join(base, "import")
	for _, d := range []string{f.lib, f.lib2, f.outside, imp} {
		mustMkdir(t, d)
	}
	set := pathx.RootSet{
		Primary: pathx.ContentRoot{Path: f.lib, Primary: true},
		Extras:  []pathx.ContentRoot{{Name: "library2", Path: f.lib2, Explicit: true, Source: pathx.SourceExplicit}},
	}
	f.r, err = pathx.NewMulti(set, imp, false)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// walk runs Walk with a 2 s context and fails the test when it does not
// return (NFR-002: every walk terminates).
func (f *fixture) walk(t testing.TB, library string, o Options) ([]Entry, Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var entries []Entry
	user := o.OnEntry
	o.OnEntry = func(e Entry) error {
		entries = append(entries, e)
		if user != nil {
			return user(e)
		}
		return nil
	}
	if o.Logger == nil {
		o.Logger = quiet()
	}
	type out struct {
		res Result
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := Walk(ctx, f.r, library, o)
		done <- out{res, err}
	}()
	select {
	case o := <-done:
		if ctx.Err() != nil && o.err == nil {
			t.Fatalf("walk of %q outlived its 2 s budget", library)
		}
		return entries, o.res, o.err
	case <-time.After(3 * time.Second):
		t.Fatalf("walk of %q did not terminate", library)
		return nil, Result{}, nil
	}
}

func logicals(es []Entry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Logical)
	}
	return out
}

func assertLogicals(t *testing.T, es []Entry, want ...string) {
	t.Helper()
	got := logicals(es)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("entries = %q, want %q", got, want)
	}
}

func assertCounts(t *testing.T, s Stats, followed, escaped, loops, dangling int) {
	t.Helper()
	if s.Followed != followed || s.Escaped != escaped || s.Loops != loops || s.Dangling != dangling {
		t.Errorf("counts followed/escaped/loops/dangling = %d/%d/%d/%d, want %d/%d/%d/%d",
			s.Followed, s.Escaped, s.Loops, s.Dangling, followed, escaped, loops, dangling)
	}
}

func assertItems(t *testing.T, s Stats, want ...Item) {
	t.Helper()
	if len(s.Items) > MaxItems {
		t.Errorf("len(Items) = %d, exceeds %d", len(s.Items), MaxItems)
	}
	if !sort.SliceIsSorted(s.Items, func(i, j int) bool { return s.Items[i].Path < s.Items[j].Path }) {
		t.Errorf("Items not sorted by path: %v", s.Items)
	}
	if len(s.Items) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(s.Items, want) {
		t.Errorf("Items = %v, want %v", s.Items, want)
	}
}

func assertUnreachable(t *testing.T, res Result, want ...string) {
	t.Helper()
	if len(res.Unreachable) == 0 && len(want) == 0 {
		return
	}
	got := append([]string(nil), res.Unreachable...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Unreachable = %q, want %q", got, want)
	}
}

func TestWalkYieldsBooksInByteOrder(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "b.epub"), "b")
	mustWrite(t, filepath.Join(f.lib, "a", "x.epub"), "x")
	mustWrite(t, filepath.Join(f.lib, "c", "y.PDF"), "y")
	mustWrite(t, filepath.Join(f.lib, "d.cbz"), "d")
	mustWrite(t, filepath.Join(f.lib, "cover.jpg"), "jpg")
	mustWrite(t, filepath.Join(f.lib, "notes.txt"), "txt")

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "a/x.epub", "b.epub", "c/y.PDF", "d.cbz")
	assertCounts(t, res.Stats, 0, 0, 0, 0)
	assertUnreachable(t, res)
}

func TestWalkEntryFieldsForRegularFile(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.lib, "sub", "one.epub")
	mustWrite(t, p, "12345")

	entries, _, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Logical != "sub/one.epub" || e.Real != p || e.Name != "one.epub" || e.IsLink {
		t.Errorf("entry = %+v", e)
	}
	if e.Info == nil || e.Info.Size() != 5 {
		t.Errorf("Info = %v, want size 5", e.Info)
	}
}

func TestWalkExtraRootLibraryUsesRootNamePrefix(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "a.epub"), "a")
	mustWrite(t, filepath.Join(f.lib2, "ok", "b.epub"), "b")

	entries, _, err := f.walk(t, "library2", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "library2/ok/b.epub")
	if len(entries) == 1 && entries[0].Real != filepath.Join(f.lib2, "ok", "b.epub") {
		t.Errorf("Real = %q", entries[0].Real)
	}
}

func TestWalkSubdirectoryLibrary(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "shelf", "a.epub"), "a")
	mustWrite(t, filepath.Join(f.lib, "other", "b.epub"), "b")

	entries, _, err := f.walk(t, "shelf", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "shelf/a.epub")
}

func TestWalkArchivesOnlyWhenEnabled(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "a.epub"), "a")
	mustWrite(t, filepath.Join(f.lib, "pack.zip"), "not really a zip")

	off, _, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, off, "a.epub")
	on, _, err := f.walk(t, ".", Options{ScanArchives: true})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, on, "a.epub", "pack.zip")
}

func TestWalkMissingLibraryRootIsAnError(t *testing.T) {
	f := newFixture(t)
	_, _, err := f.walk(t, "nope", Options{})
	if err == nil {
		t.Fatal("want an error for a library root that cannot be listed")
	}
}

func TestWalkCancelledContextAborts(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "a.epub"), "a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := 0
	_, err := Walk(ctx, f.r, ".", Options{Logger: quiet(), OnEntry: func(Entry) error { called++; return nil }})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if called != 0 {
		t.Errorf("OnEntry called %d times after cancel", called)
	}
}

func TestWalkOnEntryErrorAborts(t *testing.T) {
	f := newFixture(t)
	for _, n := range []string{"a.epub", "b.epub", "c.epub"} {
		mustWrite(t, filepath.Join(f.lib, n), n)
	}
	stop := errors.New("stop here")
	calls := 0
	_, _, err := f.walk(t, ".", Options{OnEntry: func(Entry) error { calls++; return stop }})
	if !errors.Is(err, stop) {
		t.Fatalf("err = %v, want the OnEntry error", err)
	}
	if calls != 1 {
		t.Errorf("OnEntry called %d times, want 1", calls)
	}
}

func TestWalkCustomMaxDepth(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "d0", "one.epub"), "1")
	mustWrite(t, filepath.Join(f.lib, "d0", "d1", "two.epub"), "2")
	mustWrite(t, filepath.Join(f.lib, "d0", "d1", "d2", "three.epub"), "3")

	entries, res, err := f.walk(t, ".", Options{MaxDepth: 2})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "d0/d1/two.epub", "d0/one.epub")
	assertCounts(t, res.Stats, 0, 0, 1, 0)
}

func TestWalkIsDeterministic(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "a.epub"), "a")
	mustLink(t, "missing.epub", filepath.Join(f.lib, "z.epub"))
	_, r1, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, r2, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r1, r2) {
		t.Errorf("two walks differ: %+v vs %+v", r1, r2)
	}
	assertCounts(t, r1.Stats, 0, 0, 0, 1)
}
