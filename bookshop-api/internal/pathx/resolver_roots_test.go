package pathx

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// world is the on-disk fixture of the escape matrix (contracts/roots-and-resolver.md):
//
//	base/library            primary root
//	base/library2           extra root "library2"
//	base/library2x          NOT a root (segment-safety sibling)
//	base/import, base/data  forbidden trees
//	base/outside            unrelated tree
//	base/libraries/{bookdrop,bookdrop2,scratch}  temp LIBRARIES_DIR; the first two are extra roots
type world struct {
	base, lib, lib2, lib2x, imp, data, outside string
	libs, bookdrop, bookdrop2, scratch         string
	set                                        RootSet
	r                                          *Resolver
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

func newWorld(t testing.TB) *world {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{base: base}
	w.lib = filepath.Join(base, "library")
	w.lib2 = filepath.Join(base, "library2")
	w.lib2x = filepath.Join(base, "library2x")
	w.imp = filepath.Join(base, "import")
	w.data = filepath.Join(base, "data")
	w.outside = filepath.Join(base, "outside")
	w.libs = filepath.Join(base, "libraries")
	w.bookdrop = filepath.Join(w.libs, "bookdrop")
	w.bookdrop2 = filepath.Join(w.libs, "bookdrop2")
	w.scratch = filepath.Join(w.libs, "scratch")
	for _, d := range []string{w.lib, w.lib2, w.lib2x, w.imp, w.data, w.outside, w.bookdrop, w.bookdrop2, w.scratch} {
		mustMkdir(t, d)
	}
	mustWrite(t, filepath.Join(w.lib, "a.epub"), "primary")
	mustWrite(t, filepath.Join(w.lib2, "ok", "b.epub"), "extra")
	mustWrite(t, filepath.Join(w.lib2x, "b.epub"), "sibling")
	mustWrite(t, filepath.Join(w.imp, "i.epub"), "import")
	mustWrite(t, filepath.Join(w.data, "d.db"), "data")
	mustWrite(t, filepath.Join(w.outside, "f.epub"), "outside")
	mustWrite(t, filepath.Join(w.bookdrop, "x"), "bd")
	mustWrite(t, filepath.Join(w.bookdrop2, "x"), "bd2")
	mustWrite(t, filepath.Join(w.scratch, "f.epub"), "scratch")

	w.set = RootSet{
		Primary: ContentRoot{Path: w.lib, Primary: true},
		Extras: []ContentRoot{
			{Name: "bookdrop", Path: w.bookdrop, Source: SourceParent},
			{Name: "bookdrop2", Path: w.bookdrop2, Source: SourceParent},
			{Name: "library2", Path: w.lib2, Explicit: true, Source: SourceExplicit},
		},
		LibrariesDir: w.libs,
	}
	w.r = w.resolver(t, w.set)
	return w
}

func (w *world) resolver(t testing.TB, set RootSet) *Resolver {
	t.Helper()
	r, err := NewMulti(set, w.imp, false)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// refusedErr reports whether err is an acceptable refusal: ErrOutsideRoot, or
// not-exist when allowMissing is set.
func refusedErr(err error, allowMissing bool) bool {
	if errors.Is(err, ErrOutsideRoot) {
		return true
	}
	return allowMissing && errors.Is(err, fs.ErrNotExist)
}

// assertRefused checks ResolveExisting, Open and Stat refuse p. Remove is
// checked separately (assertRemoveRefused) because a final-component link is
// unlinked itself (A29).
func assertRefused(t *testing.T, r *Resolver, p string, allowMissing bool) {
	t.Helper()
	if got, err := r.ResolveExisting(RootLibrary, p); !refusedErr(err, allowMissing) {
		t.Errorf("ResolveExisting(%q) = %q, %v; want refusal", p, got, err)
	}
	f, err := r.Open(RootLibrary, p)
	if f != nil {
		f.Close()
		t.Errorf("Open(%q) opened a file", p)
	}
	if !refusedErr(err, allowMissing) {
		t.Errorf("Open(%q) err = %v; want refusal", p, err)
	}
	if fi, err := r.Stat(RootLibrary, p); fi != nil || !refusedErr(err, allowMissing) {
		t.Errorf("Stat(%q) = %v, %v; want refusal", p, fi, err)
	}
}

func assertRemoveRefused(t *testing.T, r *Resolver, p string, allowMissing bool) {
	t.Helper()
	if err := r.Remove(RootLibrary, p); !refusedErr(err, allowMissing) {
		t.Errorf("Remove(%q) err = %v; want refusal", p, err)
	}
}

func mustExist(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if !exists(p) {
			t.Errorf("%s must still exist", p)
		}
	}
}

type matrixCase struct {
	name  string
	setup func(t *testing.T, w *world)
	// paths are refused by ResolveExisting, Open, Stat AND Remove.
	paths []string
	// linkPaths end in a final-component link: refused for reads, but Remove
	// unlinks the link itself (A29) and must leave the target alone.
	linkPaths []string
	// keep must exist after every operation.
	keep func(w *world) []string
	// missingOK accepts fs.ErrNotExist as a refusal (rows 10, 11).
	missingOK bool
}

func TestEscapeMatrix(t *testing.T) {
	cases := []matrixCase{
		{ // row 1
			name:  "row01 lexical dot-dot",
			paths: []string{"../outside/f.epub", "a/../../outside/f.epub", "..", "../library2x/b.epub"},
			keep:  func(w *world) []string { return []string{filepath.Join(w.outside, "f.epub")} },
		},
		{ // row 2
			name:  "row02 absolute outside",
			paths: []string{"/etc/passwd", "/library2x/b.epub", "/nonexistent-root/x.epub"},
			keep:  func(w *world) []string { return nil },
		},
		{ // row 2 variant, real sibling path
			name:  "row02b absolute sibling prefix",
			paths: nil,
			setup: func(t *testing.T, w *world) {},
			keep:  func(w *world) []string { return []string{filepath.Join(w.lib2x, "b.epub")} },
		},
		{ // row 3
			name: "row03 file link to outside",
			setup: func(t *testing.T, w *world) {
				mustLink(t, filepath.Join(w.outside, "f.epub"), filepath.Join(w.lib, "flink.epub"))
			},
			linkPaths: []string{"flink.epub"},
			keep:      func(w *world) []string { return []string{filepath.Join(w.outside, "f.epub")} },
		},
		{ // row 4
			name:  "row04 dir link to sibling prefix",
			setup: func(t *testing.T, w *world) { mustLink(t, w.lib2x, filepath.Join(w.lib, "dl")) },
			paths: []string{"dl/b.epub"},
			keep:  func(w *world) []string { return []string{filepath.Join(w.lib2x, "b.epub")} },
		},
		{ // row 5
			name: "row05 links to import data etc proc",
			setup: func(t *testing.T, w *world) {
				mustLink(t, w.imp, filepath.Join(w.lib, "toimport"))
				mustLink(t, w.data, filepath.Join(w.lib, "todata"))
				mustLink(t, "/etc", filepath.Join(w.lib, "toetc"))
				mustLink(t, "/proc/self/environ", filepath.Join(w.lib, "toenv"))
			},
			paths:     []string{"toimport/i.epub", "todata/d.db", "toetc/passwd"},
			linkPaths: []string{"toenv"},
			keep: func(w *world) []string {
				return []string{filepath.Join(w.imp, "i.epub"), filepath.Join(w.data, "d.db"), "/etc/passwd"}
			},
		},
		{ // row 6
			name:  "row06 link to parent of a root",
			setup: func(t *testing.T, w *world) { mustLink(t, w.base, filepath.Join(w.lib, "up")) },
			paths: []string{"up/outside/f.epub", "up/library2x/b.epub"},
			keep:  func(w *world) []string { return []string{filepath.Join(w.outside, "f.epub")} },
		},
		{ // row 7 (outside half)
			name: "row07 three-hop chain to outside",
			setup: func(t *testing.T, w *world) {
				mustLink(t, filepath.Join(w.lib, "c2"), filepath.Join(w.lib, "c1"))
				mustLink(t, filepath.Join(w.lib, "c3"), filepath.Join(w.lib, "c2"))
				mustLink(t, filepath.Join(w.outside, "f.epub"), filepath.Join(w.lib, "c3"))
			},
			linkPaths: []string{"c1"},
			keep:      func(w *world) []string { return []string{filepath.Join(w.outside, "f.epub")} },
		},
		{ // row 8
			name: "row08 dot-dot through a link",
			setup: func(t *testing.T, w *world) {
				mustLink(t, w.outside, filepath.Join(w.lib, "a", "link"))
			},
			paths: []string{"a/link/../../..", "a/link/../../../outside/f.epub"},
			keep:  func(w *world) []string { return []string{filepath.Join(w.outside, "f.epub")} },
		},
		{ // row 10
			name:      "row10 extra root absent from the set",
			setup:     func(t *testing.T, w *world) { w.r = w.resolver(t, RootSet{Primary: w.set.Primary}) },
			paths:     []string{"library2/ok/b.epub"},
			keep:      func(w *world) []string { return []string{filepath.Join(w.lib2, "ok", "b.epub")} },
			missingOK: true,
		},
		{ // row 11
			name:      "row11 name is case-sensitive",
			paths:     []string{"Library2/ok/b.epub", "LIBRARY2/ok/b.epub"},
			keep:      func(w *world) []string { return []string{filepath.Join(w.lib2, "ok", "b.epub")} },
			missingOK: true,
		},
		{ // row 14
			name:  "row14 link to LIBRARIES_DIR itself",
			setup: func(t *testing.T, w *world) { mustLink(t, w.libs, filepath.Join(w.lib, "libsl")) },
			paths: []string{"libsl", "libsl/scratch/f.epub", "libsl/bookdrop/x"},
			keep: func(w *world) []string {
				return []string{filepath.Join(w.scratch, "f.epub"), filepath.Join(w.bookdrop, "x")}
			},
		},
		{ // row 15
			name: "row15 link to a non-root sibling under LIBRARIES_DIR",
			setup: func(t *testing.T, w *world) {
				mustLink(t, w.scratch, filepath.Join(w.lib, "sc"))
				mustLink(t, w.scratch, filepath.Join(w.bookdrop, "sc"))
			},
			paths: []string{"sc/f.epub", "bookdrop/sc/f.epub"},
			keep:  func(w *world) []string { return []string{filepath.Join(w.scratch, "f.epub")} },
		},
		{ // row 16 (refused half)
			name: "row16 link into a non-root bookdrop-x",
			setup: func(t *testing.T, w *world) {
				x := filepath.Join(w.libs, "bookdrop-x")
				mustWrite(t, filepath.Join(x, "y"), "nope")
				mustLink(t, x, filepath.Join(w.bookdrop, "bx"))
			},
			paths: []string{"bookdrop/bx/y"},
			keep:  func(w *world) []string { return []string{filepath.Join(w.libs, "bookdrop-x", "y")} },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			if tc.setup != nil {
				tc.setup(t, w)
			}
			for _, p := range append(append([]string{}, tc.paths...), tc.linkPaths...) {
				assertRefused(t, w.r, p, tc.missingOK)
			}
			for _, p := range tc.paths {
				assertRemoveRefused(t, w.r, p, tc.missingOK)
			}
			for _, p := range tc.linkPaths {
				// A29: the link itself goes, never its target.
				if err := w.r.Remove(RootLibrary, p); err != nil {
					t.Errorf("Remove(%q) = %v; want the link itself unlinked", p, err)
				}
			}
			mustExist(t, tc.keep(w)...)
		})
	}
}

func TestEscapeMatrixAbsoluteSibling(t *testing.T) {
	w := newWorld(t)
	sib := filepath.Join(w.lib2x, "b.epub")
	assertRefused(t, w.r, sib, false)
	assertRemoveRefused(t, w.r, sib, false)
	mustExist(t, sib)
}

// Row 7, inside half: a chain that ends inside the set is accepted.
func TestEscapeMatrixChainInside(t *testing.T) {
	w := newWorld(t)
	mustLink(t, filepath.Join(w.lib, "i2"), filepath.Join(w.lib, "i1"))
	mustLink(t, filepath.Join(w.lib, "a.epub"), filepath.Join(w.lib, "i2"))
	mustLink(t, filepath.Join(w.lib2, "ok", "b.epub"), filepath.Join(w.lib, "i3"))

	for p, want := range map[string]string{
		"i1": filepath.Join(w.lib, "a.epub"),
		"i3": filepath.Join(w.lib2, "ok", "b.epub"),
	} {
		got, err := w.r.ResolveExisting(RootLibrary, p)
		if err != nil || got != want {
			t.Errorf("ResolveExisting(%q) = %q, %v; want %q", p, got, err, want)
		}
		f, err := w.r.Open(RootLibrary, p)
		if err != nil {
			t.Errorf("Open(%q): %v", p, err)
			continue
		}
		f.Close()
	}
}

// Row 9: a link in the primary root pointing into an extra root.
func TestEscapeMatrixLinkIntoExtra(t *testing.T) {
	w := newWorld(t)
	mustLink(t, filepath.Join(w.lib2, "ok"), filepath.Join(w.lib, "x"))

	got, err := w.r.ResolveExisting(RootLibrary, "x/b.epub")
	want := filepath.Join(w.lib2, "ok", "b.epub")
	if err != nil || got != want {
		t.Fatalf("ResolveExisting = %q, %v; want %q", got, err, want)
	}
	f, err := w.r.Open(RootLibrary, "x/b.epub")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	f.Close()
	if fi, err := w.r.Stat(RootLibrary, "x/b.epub"); err != nil || fi.Size() != int64(len("extra")) {
		t.Fatalf("Stat = %v, %v", fi, err)
	}
	// a file reached through a directory link is a real file and is removed
	if err := w.r.Remove(RootLibrary, "x/b.epub"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if exists(want) {
		t.Fatal("file reached through a directory link must be removed")
	}
}

// Logical names resolve into extras too.
func TestEscapeMatrixLogicalExtra(t *testing.T) {
	w := newWorld(t)
	want := filepath.Join(w.lib2, "ok", "b.epub")
	for _, p := range []string{"library2/ok/b.epub", want} {
		got, err := w.r.ResolveExisting(RootLibrary, p)
		if err != nil || got != want {
			t.Errorf("ResolveExisting(%q) = %q, %v; want %q", p, got, err, want)
		}
	}
}

// Row 12: TOCTOU is documented (NFR-009); the opened path is the evaluated real
// path, and a retargeted link is re-evaluated on every call.
func TestEscapeMatrixToctouDocumented(t *testing.T) {
	w := newWorld(t)
	link := filepath.Join(w.lib, "t")
	mustLink(t, filepath.Join(w.lib, "a.epub"), link)

	real, err := w.r.ResolveExisting(RootLibrary, "t")
	if err != nil || real != filepath.Join(w.lib, "a.epub") {
		t.Fatalf("ResolveExisting = %q, %v", real, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	mustLink(t, filepath.Join(w.outside, "f.epub"), link)

	if f, err := w.r.Open(RootLibrary, "t"); err == nil || !errors.Is(err, ErrOutsideRoot) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("Open after retarget err = %v; want ErrOutsideRoot", err)
	}
	// the previously evaluated real path is what a caller holding it opens
	b, err := os.ReadFile(real)
	if err != nil || string(b) != "primary" {
		t.Fatalf("real path content = %q, %v", b, err)
	}
}

// Row 13: odd inputs have defined behaviour and never panic.
func TestEscapeMatrixOddInputs(t *testing.T) {
	w := newWorld(t)
	odd := []string{"", ".", "/", "a/", "a.epub/", "a\x00b", "a\\b", `..\outside`, strings.Repeat("a/", 3000) + "z", strings.Repeat("x", 5000)}
	for _, p := range odd {
		func() {
			defer func() {
				if v := recover(); v != nil {
					t.Errorf("panic for %q: %v", p, v)
				}
			}()
			got, err := w.r.ResolveExisting(RootLibrary, p)
			if err == nil && !w.r.Contains(got) {
				t.Errorf("ResolveExisting(%q) = %q is outside the set", p, got)
			}
			if f, err := w.r.Open(RootLibrary, p); err == nil {
				f.Close()
			}
			_, _ = w.r.Stat(RootLibrary, p)
			if real, err := w.r.Real(p); err == nil && !w.r.Contains(real) {
				t.Errorf("Real(%q) = %q is outside the set", p, real)
			}
		}()
	}
	if _, err := w.r.ResolveExisting(RootLibrary, "a\x00b"); err == nil {
		t.Error("NUL byte must be refused")
	}
}

// Row 16 (accepted half) and segment safety.
func TestEscapeMatrixBookdropSiblings(t *testing.T) {
	w := newWorld(t)
	x2 := filepath.Join(w.bookdrop2, "x")

	if w.r.Contains(x2) != true {
		t.Error("bookdrop2/x is inside the set")
	}
	if got, err := w.r.Logical(x2); err != nil || got != "bookdrop2/x" {
		t.Errorf("Logical(bookdrop2/x) = %q, %v; want bookdrop2/x", got, err)
	}
	if got, err := w.r.Real("bookdrop2/x"); err != nil || got != x2 {
		t.Errorf("Real(bookdrop2/x) = %q, %v; want %q", got, err, x2)
	}
	if got, err := w.r.Real("bookdrop/x"); err != nil || got != filepath.Join(w.bookdrop, "x") {
		t.Errorf("Real(bookdrop/x) = %q, %v", got, err)
	}
	// a link from bookdrop into bookdrop2 is accepted: both are roots
	mustLink(t, w.bookdrop2, filepath.Join(w.bookdrop, "tobd2"))
	got, err := w.r.ResolveExisting(RootLibrary, "bookdrop/tobd2/x")
	if err != nil || got != x2 {
		t.Errorf("ResolveExisting via link = %q, %v; want %q", got, err, x2)
	}
	f, err := w.r.Open(RootLibrary, "bookdrop/tobd2/x")
	if err != nil {
		t.Fatalf("Open via link: %v", err)
	}
	f.Close()
	// LIBRARIES_DIR itself and its non-root children are not members
	for _, p := range []string{w.libs, w.scratch, filepath.Join(w.libs, "bookdrop-x")} {
		if w.r.Contains(p) {
			t.Errorf("Contains(%q) must be false", p)
		}
	}
}

func TestRealLogical(t *testing.T) {
	w := newWorld(t)

	realCases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"a.epub", filepath.Join(w.lib, "a.epub"), false},
		{"sub/dir/b.epub", filepath.Join(w.lib, "sub", "dir", "b.epub"), false},
		{"library2", w.lib2, false},
		{"library2/ok/b.epub", filepath.Join(w.lib2, "ok", "b.epub"), false},
		{"bookdrop/x", filepath.Join(w.bookdrop, "x"), false},
		{"library2x/b.epub", filepath.Join(w.lib, "library2x", "b.epub"), false}, // not an extra: primary path
		{"Library2/x", filepath.Join(w.lib, "Library2", "x"), false},             // case-sensitive
		{"sub/../library2/ok/b.epub", filepath.Join(w.lib2, "ok", "b.epub"), false},
		{"../outside/x", "", true},
		{"a/../../outside", "", true},
		{"library2/../../outside", "", true},
		{"/etc/passwd", "", true},
		{w.lib2 + "/ok/b.epub", "", true}, // absolute is not a logical path
	}
	for _, tc := range realCases {
		t.Run("Real/"+tc.in, func(t *testing.T) {
			got, err := w.r.Real(tc.in)
			if tc.wantErr {
				if !errors.Is(err, ErrOutsideRoot) {
					t.Fatalf("Real(%q) = %q, %v; want ErrOutsideRoot", tc.in, got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Real(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}

	for _, in := range []string{"", "."} {
		got, err := w.r.Real(in)
		if err != nil || got != w.lib {
			t.Errorf("Real(%q) = %q, %v; want the primary root %q", in, got, err, w.lib)
		}
	}

	logicalCases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{filepath.Join(w.lib, "a.epub"), "a.epub", false},
		{filepath.Join(w.lib, "sub", "b.epub"), "sub/b.epub", false}, // primary is unprefixed
		{w.lib2, "library2", false},
		{filepath.Join(w.lib2, "ok", "b.epub"), "library2/ok/b.epub", false}, // extra is prefixed
		{filepath.Join(w.bookdrop, "x"), "bookdrop/x", false},
		{filepath.Join(w.lib2x, "b.epub"), "", true}, // segment-safe
		{filepath.Join(w.outside, "f.epub"), "", true},
		{w.libs, "", true},
		{filepath.Join(w.scratch, "f.epub"), "", true},
		{"/etc/passwd", "", true},
	}
	for _, tc := range logicalCases {
		t.Run("Logical/"+tc.in, func(t *testing.T) {
			got, err := w.r.Logical(tc.in)
			if tc.wantErr {
				if !errors.Is(err, ErrOutsideRoot) {
					t.Fatalf("Logical(%q) = %q, %v; want ErrOutsideRoot", tc.in, got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Logical(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}

	if got, err := w.r.Logical(w.lib); err != nil || (got != "" && got != ".") {
		t.Errorf("Logical(primary root) = %q, %v; want \"\" or \".\"", got, err)
	}
}

func TestRealLogicalRoundTrip(t *testing.T) {
	w := newWorld(t)
	for _, abs := range []string{
		filepath.Join(w.lib, "a.epub"),
		filepath.Join(w.lib, "deep", "er", "x.epub"),
		filepath.Join(w.lib2, "ok", "b.epub"),
		filepath.Join(w.bookdrop2, "x"),
		w.lib2,
	} {
		l, err := w.r.Logical(abs)
		if err != nil {
			t.Fatalf("Logical(%q): %v", abs, err)
		}
		back, err := w.r.Real(l)
		if err != nil || back != abs {
			t.Errorf("Real(Logical(%q)) = %q, %v (logical %q)", abs, back, err, l)
		}
	}
}

// Roots never nest in production, but longest-match must hold if a set ever did.
func TestRealLogicalLongestRootWins(t *testing.T) {
	w := newWorld(t)
	inner := filepath.Join(w.lib, "inner")
	mustWrite(t, filepath.Join(inner, "f.epub"), "x")
	set := RootSet{
		Primary: ContentRoot{Path: w.lib, Primary: true},
		Extras:  []ContentRoot{{Name: "inner", Path: inner}},
	}
	r := w.resolver(t, set)
	got, err := r.Logical(filepath.Join(inner, "f.epub"))
	if err != nil || got != "inner/f.epub" {
		t.Errorf("Logical = %q, %v; want inner/f.epub (longest root wins)", got, err)
	}
	got, err = r.Logical(filepath.Join(w.lib, "a.epub"))
	if err != nil || got != "a.epub" {
		t.Errorf("Logical = %q, %v; want a.epub", got, err)
	}
}

func TestContains(t *testing.T) {
	w := newWorld(t)
	cases := []struct {
		p    string
		want bool
	}{
		{w.lib, true},
		{filepath.Join(w.lib, "a.epub"), true},
		{filepath.Join(w.lib, "no", "such", "file"), true}, // lexical, existence not required
		{w.lib2, true},
		{filepath.Join(w.lib2, "ok", "b.epub"), true},
		{w.bookdrop, true},
		{filepath.Join(w.bookdrop2, "x"), true},
		{w.lib2x, false},
		{filepath.Join(w.lib2x, "b.epub"), false},
		{w.lib + "-backup/x", false},
		{w.lib2 + "x", false},
		{w.imp, false},
		{w.data, false},
		{w.outside, false},
		{w.libs, false},
		{w.scratch, false},
		{w.base, false},
		{filepath.Dir(w.lib), false},
		{"/", false},
		{"", false},
		{"library2/ok/b.epub", false}, // relative is never a member
		{w.lib + "/../outside/f.epub", false},
	}
	for _, tc := range cases {
		if got := w.r.Contains(tc.p); got != tc.want {
			t.Errorf("Contains(%q) = %v; want %v", tc.p, got, tc.want)
		}
	}
}

func TestRootsAccessor(t *testing.T) {
	w := newWorld(t)
	rs := w.r.Roots()
	if len(rs) != 4 {
		t.Fatalf("Roots() len = %d; want 4 (primary + 3 extras)", len(rs))
	}
	if !rs[0].Primary || rs[0].Path != w.lib {
		t.Errorf("Roots()[0] = %+v; want the primary first", rs[0])
	}
	var names []string
	for _, e := range rs[1:] {
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != "bookdrop,bookdrop2,library2" {
		t.Errorf("extra names = %v", names)
	}
}

func TestNewMultiKeepsSingleRootBehaviour(t *testing.T) {
	w := newWorld(t)
	r := w.resolver(t, RootSet{Primary: w.set.Primary})
	if len(r.Roots()) != 1 {
		t.Fatalf("Roots() len = %d; want 1", len(r.Roots()))
	}
	if got, err := r.ResolveExisting(RootLibrary, "a.epub"); err != nil || got != filepath.Join(w.lib, "a.epub") {
		t.Errorf("ResolveExisting = %q, %v", got, err)
	}
}
