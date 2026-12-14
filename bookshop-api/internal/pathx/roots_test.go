package pathx

import (
	"bytes"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// rootsEnv is a throwaway layout: base/library is the primary root, and
// base/import, base/data stand for IMPORT_DIR and DATA_DIR. Everything is
// synthetic; the seams (mountinfo, statfs) never depend on the host.
type rootsEnv struct {
	t       *testing.T
	base    string
	mounts  []string
	roPaths map[string]bool
	cfg     RootConfig
}

func newRootsEnv(t *testing.T) *rootsEnv {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &rootsEnv{t: t, base: base, roPaths: map[string]bool{}}
	for _, d := range []string{"library", "import", "data"} {
		e.mkdir(d)
	}
	e.cfg = RootConfig{
		Primary:      e.p("library"),
		Forbidden:    []string{e.p("import"), e.p("data")},
		LibrariesDir: "none", // mount parent off unless a test turns it on
		LegacyBase:   base,
		MountInfo:    func() (io.Reader, error) { return strings.NewReader(e.mountinfo()), nil },
		Statfs:       func(p string) (bool, error) { return e.roPaths[p], nil },
	}
	return e
}

func (e *rootsEnv) p(rel ...string) string { return filepath.Join(append([]string{e.base}, rel...)...) }

func (e *rootsEnv) mkdir(rel string) string {
	e.t.Helper()
	p := e.p(rel)
	if err := os.MkdirAll(p, 0o755); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *rootsEnv) touch(rel string) string {
	e.t.Helper()
	p := e.p(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *rootsEnv) symlink(target, rel string) string {
	e.t.Helper()
	p := e.p(rel)
	if err := os.Symlink(target, p); err != nil {
		e.t.Skipf("symlinks unavailable: %v", err)
	}
	return p
}

// mount registers a mountinfo entry for the given absolute path.
func (e *rootsEnv) mount(abs string) { e.mounts = append(e.mounts, abs) }

func (e *rootsEnv) mountinfo() string {
	var b strings.Builder
	b.WriteString("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n")
	for i, m := range e.mounts {
		esc := strings.NewReplacer(" ", `\040`, "\t", `\011`, "\n", `\012`, `\`, `\134`).Replace(m)
		b.WriteString(strings.Join([]string{itoa(100 + i), "22", "98:0", "/", esc, "rw", "-", "ext4", "/dev/x", "rw"}, " "))
		b.WriteString("\n")
	}
	return b.String()
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var d []byte
	for ; i > 0; i /= 10 {
		d = append([]byte{byte('0' + i%10)}, d...)
	}
	return string(d)
}

func (e *rootsEnv) discover() (RootSet, error) { return DiscoverRoots(e.cfg) }

func (e *rootsEnv) mustDiscover() RootSet {
	e.t.Helper()
	set, err := e.discover()
	if err != nil {
		e.t.Fatalf("DiscoverRoots: unexpected error: %v", err)
	}
	return set
}

func (e *rootsEnv) mustFail(wantInErr ...string) error {
	e.t.Helper()
	_, err := e.discover()
	if err == nil {
		e.t.Fatalf("DiscoverRoots: want a startup error mentioning %q, got nil", wantInErr)
	}
	for _, w := range wantInErr {
		if !strings.Contains(err.Error(), w) {
			e.t.Errorf("error %q does not mention %q", err, w)
		}
	}
	return err
}

func names(set RootSet) []string {
	out := []string{}
	for _, r := range set.Extras {
		out = append(out, r.Name)
	}
	return out
}

func wantNames(t *testing.T, set RootSet, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := names(set); !reflect.DeepEqual(got, want) {
		t.Fatalf("extras = %v, want %v", got, want)
	}
}

func findExtra(t *testing.T, set RootSet, name string) ContentRoot {
	t.Helper()
	for _, r := range set.Extras {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("extra %q not found in %v", name, names(set))
	return ContentRoot{}
}

func wantWarning(t *testing.T, set RootSet, path, code string) {
	t.Helper()
	for _, w := range set.Warnings {
		if w.Path == path && w.Code == code {
			return
		}
	}
	t.Fatalf("warning {%s %s} not found in %v", path, code, set.Warnings)
}

func wantNoWarnings(t *testing.T, set RootSet) {
	t.Helper()
	if len(set.Warnings) != 0 {
		t.Fatalf("want no warnings, got %v", set.Warnings)
	}
}

// captureLogs swaps the default slog logger for a buffer for one test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func wantLog(t *testing.T, buf *bytes.Buffer, level, substr string) {
	t.Helper()
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.Contains(line, "level="+level) && strings.Contains(line, substr) {
			return
		}
	}
	t.Fatalf("no %s log line containing %q in:\n%s", level, substr, buf.String())
}

// --- primary ---------------------------------------------------------------

func TestRootsPrimaryOnly(t *testing.T) {
	e := newRootsEnv(t)
	set := e.mustDiscover()
	if !set.Primary.Primary || set.Primary.Name != "" || set.Primary.Source != "" {
		t.Fatalf("primary = %+v, want Primary=true Name=\"\" Source=\"\"", set.Primary)
	}
	if set.Primary.Path != e.p("library") {
		t.Fatalf("primary path = %q, want %q", set.Primary.Path, e.p("library"))
	}
	wantNames(t, set)
	if set.LibrariesDir != "" {
		t.Fatalf("LibrariesDir = %q, want empty when disabled", set.LibrariesDir)
	}
}

func TestRootsPrimarySymlinkCanonicalised(t *testing.T) {
	e := newRootsEnv(t)
	e.cfg.Primary = e.symlink(e.p("library"), "primary-link")
	set := e.mustDiscover()
	if set.Primary.Path != e.p("library") {
		t.Fatalf("primary path = %q, want canonical %q", set.Primary.Path, e.p("library"))
	}
}

func TestRootsPrimaryReadOnlyComputedLikeExtras(t *testing.T) {
	t.Run("READ_ONLY_STORAGE marks primary and extras", func(t *testing.T) {
		e := newRootsEnv(t)
		x := e.mkdir("lib2")
		e.cfg.ExtraEnv = x
		e.cfg.ReadOnlyStorage = true
		set := e.mustDiscover()
		if !set.Primary.ReadOnly || !findExtra(t, set, "lib2").ReadOnly {
			t.Fatalf("READ_ONLY_STORAGE must mark every root read-only: %+v", set)
		}
	})
	t.Run("statfs marks only the affected root", func(t *testing.T) {
		e := newRootsEnv(t)
		x := e.mkdir("lib2")
		e.cfg.ExtraEnv = x
		e.roPaths[e.p("library")] = true
		set := e.mustDiscover()
		if !set.Primary.ReadOnly {
			t.Fatal("primary on a read-only mount must be read-only")
		}
		if findExtra(t, set, "lib2").ReadOnly {
			t.Fatal("extra on a writable mount must stay writable")
		}
	})
	t.Run("statfs failure is not read-only", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.Statfs = func(string) (bool, error) { return true, os.ErrPermission }
		set := e.mustDiscover()
		if set.Primary.ReadOnly {
			t.Fatal("a failing statfs must not mark the root read-only (A26)")
		}
	})
	t.Run("writable by default", func(t *testing.T) {
		e := newRootsEnv(t)
		if e.mustDiscover().Primary.ReadOnly {
			t.Fatal("primary must default to writable")
		}
	})
}

// --- explicit mode ---------------------------------------------------------

func TestRootsExplicitAccepted(t *testing.T) {
	e := newRootsEnv(t)
	x := e.mkdir("disks/library2")
	e.cfg.ExtraEnv = x
	set := e.mustDiscover()
	wantNames(t, set, "library2")
	r := set.Extras[0]
	if r.Path != x || !r.Explicit || r.Primary || r.Source != SourceExplicit || r.ReadOnly {
		t.Fatalf("explicit root = %+v", r)
	}
	wantNoWarnings(t, set)
}

func TestRootsExplicitReadOnlyHint(t *testing.T) {
	e := newRootsEnv(t)
	a, b := e.mkdir("a"), e.mkdir("b")
	e.cfg.ExtraEnv = a + ":ro," + b
	set := e.mustDiscover()
	if !findExtra(t, set, "a").ReadOnly {
		t.Error(":ro hint must mark the root read-only")
	}
	if findExtra(t, set, "b").ReadOnly {
		t.Error("root without hint must stay writable")
	}
}

func TestRootsExplicitMissingOrNotDirectory(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = e.p("nope")
		e.mustFail(e.p("nope"))
	})
	t.Run("not a directory", func(t *testing.T) {
		e := newRootsEnv(t)
		f := e.touch("file.txt")
		e.cfg.ExtraEnv = f
		e.mustFail(f)
	})
	t.Run("relative", func(t *testing.T) {
		e := newRootsEnv(t)
		e.mkdir("rel")
		e.cfg.ExtraEnv = "rel"
		e.mustFail("rel")
	})
}

func TestRootsExplicitForbiddenLocations(t *testing.T) {
	t.Run("built-in deny-list", func(t *testing.T) {
		for _, p := range []string{"/", "/proc", "/sys", "/dev", "/etc"} {
			if _, err := os.Stat(p); err != nil {
				continue
			}
			e := newRootsEnv(t)
			e.cfg.ExtraEnv = p
			e.mustFail(p)
		}
	})
	t.Run("inside a forbidden path", func(t *testing.T) {
		if _, err := os.Stat("/proc/self"); err != nil {
			t.Skip("no /proc")
		}
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = "/proc/self"
		e.mustFail("/proc")
	})
	t.Run("configured IMPORT_DIR and DATA_DIR are forbidden", func(t *testing.T) {
		for _, d := range []string{"import", "data"} {
			e := newRootsEnv(t)
			e.cfg.ExtraEnv = e.p(d)
			e.mustFail(e.p(d))
		}
	})
	t.Run("inside a configured forbidden path", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = e.mkdir("import/sub")
		e.mustFail(e.p("import"))
	})
	t.Run("containing a configured forbidden path", func(t *testing.T) {
		e := newRootsEnv(t)
		holder := e.mkdir("holder")
		imp := e.mkdir("holder/imp")
		e.cfg.Forbidden = []string{imp}
		e.cfg.ExtraEnv = holder
		e.mustFail(imp)
	})
}

func TestRootsExplicitOverlapAndNesting(t *testing.T) {
	t.Run("equals primary", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = e.p("library")
		e.mustFail(e.p("library"))
	})
	t.Run("inside primary", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = e.mkdir("library/sub")
		e.mustFail(e.p("library"))
	})
	t.Run("containing primary", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = e.base
		e.mustFail(e.p("library"))
	})
	t.Run("two extras nested", func(t *testing.T) {
		e := newRootsEnv(t)
		outer := e.mkdir("outer")
		inner := e.mkdir("outer/inner")
		e.cfg.ExtraEnv = outer + "," + inner
		e.mustFail(outer, inner)
	})
	t.Run("sibling prefix is not nesting", func(t *testing.T) {
		e := newRootsEnv(t)
		a, b := e.mkdir("library2"), e.mkdir("library2x")
		e.cfg.ExtraEnv = a + "," + b
		wantNames(t, e.mustDiscover(), "library2", "library2x")
	})
}

func TestRootsExplicitInvalidName(t *testing.T) {
	long := strings.Repeat("a", 65)
	for _, name := range []string{"bad name", ".hidden", "-lead", "semi;colon", long} {
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = e.mkdir("disks/" + name)
		e.mustFail(name)
	}
	t.Run("longest valid name", func(t *testing.T) {
		e := newRootsEnv(t)
		name := strings.Repeat("a", 64)
		e.cfg.ExtraEnv = e.mkdir("disks/" + name)
		wantNames(t, e.mustDiscover(), name)
	})
	t.Run("allowed punctuation", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.ExtraEnv = e.mkdir("disks/A1._-b")
		wantNames(t, e.mustDiscover(), "A1._-b")
	})
}

func TestRootsExplicitNameCollision(t *testing.T) {
	t.Run("with a primary top-level directory", func(t *testing.T) {
		e := newRootsEnv(t)
		e.mkdir("library/library2")
		x := e.mkdir("disks/library2")
		e.cfg.ExtraEnv = x
		e.mustFail(x, e.p("library", "library2"))
	})
	t.Run("with a primary top-level file", func(t *testing.T) {
		e := newRootsEnv(t)
		e.touch("library/library2")
		x := e.mkdir("disks/library2")
		e.cfg.ExtraEnv = x
		e.mustFail(x)
	})
	t.Run("case-sensitive: different case is not a collision", func(t *testing.T) {
		e := newRootsEnv(t)
		e.mkdir("library/Library2")
		e.cfg.ExtraEnv = e.mkdir("disks/library2")
		wantNames(t, e.mustDiscover(), "library2")
	})
	t.Run("with another extra", func(t *testing.T) {
		e := newRootsEnv(t)
		a := e.mkdir("d1/disk")
		b := e.mkdir("d2/disk")
		e.cfg.ExtraEnv = a + "," + b
		e.mustFail(a, b)
	})
}

func TestRootsExplicitSuffixErrors(t *testing.T) {
	for _, suffix := range []string{":rw", ":x", ":rwx"} {
		e := newRootsEnv(t)
		entry := e.mkdir("disk") + suffix
		e.cfg.ExtraEnv = entry
		e.mustFail(entry)
	}
}

func TestRootsExplicitDuplicateEntry(t *testing.T) {
	t.Run("same path twice", func(t *testing.T) {
		e := newRootsEnv(t)
		x := e.mkdir("disk")
		e.cfg.ExtraEnv = x + "," + x
		e.mustFail(x)
	})
	t.Run("same path with and without :ro", func(t *testing.T) {
		e := newRootsEnv(t)
		x := e.mkdir("disk")
		e.cfg.ExtraEnv = x + ":ro," + x
		e.mustFail(x)
	})
	t.Run("duplicate after canonicalisation", func(t *testing.T) {
		e := newRootsEnv(t)
		x := e.mkdir("disk")
		l := e.symlink(x, "disk-link")
		e.cfg.ExtraEnv = x + "," + l
		e.mustFail("disk")
	})
}

func TestRootsExplicitNoneDisables(t *testing.T) {
	for _, v := range []string{"none", "NONE", "None", "  none  "} {
		e := newRootsEnv(t)
		e.mkdir("library2")
		e.mount(e.p("library2")) // would be discovered if auto-discovery ran
		e.cfg.ExtraEnv = v
		set := e.mustDiscover()
		wantNames(t, set)
		if set.LibrariesDir != "" {
			t.Errorf("%q: LibrariesDir = %q, want empty", v, set.LibrariesDir)
		}
	}
}

func TestRootsExplicitEmptyEntriesIgnored(t *testing.T) {
	e := newRootsEnv(t)
	a, b := e.mkdir("a"), e.mkdir("b")
	e.cfg.ExtraEnv = " ,, " + a + " , ," + b + ",,"
	wantNames(t, e.mustDiscover(), "a", "b")
}

func TestRootsExplicitSymlinkedRootCanonicalised(t *testing.T) {
	e := newRootsEnv(t)
	real := e.mkdir("real2")
	link := e.symlink(real, "alias2")
	e.cfg.ExtraEnv = link
	set := e.mustDiscover()
	if len(set.Extras) != 1 || set.Extras[0].Path != real {
		t.Fatalf("extras = %+v, want one root with canonical path %q", set.Extras, real)
	}
}

func TestRootsExplicitSortedByName(t *testing.T) {
	e := newRootsEnv(t)
	z, a, m := e.mkdir("z/zeta"), e.mkdir("a/alpha"), e.mkdir("m/Mid")
	e.cfg.ExtraEnv = z + "," + a + "," + m
	wantNames(t, e.mustDiscover(), "Mid", "alpha", "zeta") // byte order: uppercase first
}

// --- legacy /library* discovery -------------------------------------------

func TestRootsLegacyDiscoversMounts(t *testing.T) {
	e := newRootsEnv(t)
	x := e.mkdir("library2")
	e.mount(x)
	set := e.mustDiscover()
	wantNames(t, set, "library2")
	r := set.Extras[0]
	if r.Explicit || r.Source != SourceLegacy || r.Path != x || r.ReadOnly {
		t.Fatalf("legacy root = %+v", r)
	}
	wantNoWarnings(t, set)
}

func TestRootsLegacyIgnoresNonMountWithInfo(t *testing.T) {
	e := newRootsEnv(t)
	e.mkdir("library3") // directory, not in mountinfo
	buf := captureLogs(t)
	set := e.mustDiscover()
	wantNames(t, set)
	wantNoWarnings(t, set)
	wantLog(t, buf, "INFO", "library3")
}

func TestRootsLegacyIgnoresOtherNamesAndPrimary(t *testing.T) {
	e := newRootsEnv(t)
	e.mkdir("other")
	e.mount(e.p("other"))
	e.mount(e.p("library")) // the primary is a mount point too
	wantNames(t, e.mustDiscover())
}

func TestRootsLegacySiblingPrefixNotNested(t *testing.T) {
	e := newRootsEnv(t)
	a, b := e.mkdir("library2"), e.mkdir("library2x")
	e.mount(a)
	e.mount(b)
	wantNames(t, e.mustDiscover(), "library2", "library2x")
}

func TestRootsLegacySymlinkAtBaseIgnoredSilently(t *testing.T) {
	e := newRootsEnv(t)
	target := e.mkdir("elsewhere")
	l := e.symlink(target, "library9")
	e.mount(l)
	set := e.mustDiscover()
	wantNames(t, set)
	wantNoWarnings(t, set) // A60: no ROOT_IS_SYMLINK for legacy
}

func TestRootsLegacyInvalidNameSkipped(t *testing.T) {
	e := newRootsEnv(t)
	x := e.mkdir("library my disk") // mountinfo carries it as \040
	e.mount(x)
	set := e.mustDiscover()
	wantNames(t, set)
	wantWarning(t, set, x, WarnInvalidName)
}

func TestRootsLegacyCollisionWithPrimaryEntrySkipped(t *testing.T) {
	e := newRootsEnv(t)
	e.mkdir("library/library2")
	x := e.mkdir("library2")
	e.mount(x)
	set := e.mustDiscover()
	wantNames(t, set)
	wantWarning(t, set, x, WarnNameCollision)
}

func TestRootsLegacyFatalRules(t *testing.T) {
	t.Run("containing primary", func(t *testing.T) {
		e := newRootsEnv(t)
		holder := e.mkdir("library2")
		inner := e.mkdir("library2/primary")
		e.cfg.Primary = inner
		e.mount(holder)
		e.mustFail(holder)
	})
	t.Run("inside primary", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.Primary = e.base
		x := e.mkdir("library2")
		e.mount(x)
		e.mustFail(x)
	})
	t.Run("forbidden location", func(t *testing.T) {
		e := newRootsEnv(t)
		x := e.mkdir("library2")
		e.mount(x)
		e.cfg.Forbidden = append(e.cfg.Forbidden, x)
		e.mustFail(x)
	})
}

func TestRootsLegacyReadOnlyOnlyFromStatfs(t *testing.T) {
	e := newRootsEnv(t)
	a, b := e.mkdir("library2"), e.mkdir("library3")
	e.mount(a)
	e.mount(b)
	e.roPaths[a] = true
	set := e.mustDiscover()
	if !findExtra(t, set, "library2").ReadOnly || findExtra(t, set, "library3").ReadOnly {
		t.Fatalf("read-only must follow statfs per root: %+v", set.Extras)
	}
	e.cfg.ReadOnlyStorage = true
	set = e.mustDiscover()
	if !findExtra(t, set, "library3").ReadOnly {
		t.Fatal("READ_ONLY_STORAGE must mark every discovered root")
	}
}

func TestRootsMountinfoFailureNoLegacyRoots(t *testing.T) {
	e := newRootsEnv(t)
	e.mkdir("library2")
	e.cfg.MountInfo = func() (io.Reader, error) { return nil, os.ErrNotExist }
	set := e.mustDiscover()
	wantNames(t, set)
}

func TestRootsReadDirFailureOnLegacyBaseIsNotFatal(t *testing.T) {
	e := newRootsEnv(t)
	e.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
		if p == e.base {
			return nil, os.ErrPermission
		}
		return os.ReadDir(p)
	}
	wantNames(t, e.mustDiscover())
}

// --- mount parent (LIBRARIES_DIR) -----------------------------------------

func (e *rootsEnv) parent() string {
	e.t.Helper()
	d := e.mkdir("libraries")
	e.cfg.LibrariesDir = d
	e.cfg.LibrariesDirSet = true
	return d
}

func TestMountParentChildrenAcceptedWithoutMount(t *testing.T) {
	e := newRootsEnv(t)
	parent := e.parent()
	e.mkdir("libraries/bookdrop")
	e.mkdir("libraries/scratch")
	e.mount(parent + "/bookdrop") // one is a mount, one is not
	buf := captureLogs(t)
	set := e.mustDiscover()
	wantNames(t, set, "bookdrop", "scratch")
	for _, r := range set.Extras {
		if r.Explicit || r.Source != SourceParent || r.Path != filepath.Join(parent, r.Name) || r.ReadOnly {
			t.Errorf("parent root = %+v", r)
		}
	}
	wantNoWarnings(t, set)
	wantLog(t, buf, "INFO", "scratch") // not a mount point -> INFO
	if set.LibrariesDir != parent {
		t.Fatalf("LibrariesDir = %q, want %q", set.LibrariesDir, parent)
	}
}

func TestMountParentFilesAndDotEntriesIgnoredSilently(t *testing.T) {
	e := newRootsEnv(t)
	e.parent()
	e.touch("libraries/notes.txt")
	e.mkdir("libraries/.hidden")
	e.mkdir("libraries/.git")
	e.mkdir("libraries/real")
	set := e.mustDiscover()
	wantNames(t, set, "real")
	wantNoWarnings(t, set)
}

func TestMountParentSymlinkChildSkipped(t *testing.T) {
	e := newRootsEnv(t)
	e.parent()
	target := e.mkdir("elsewhere")
	link := e.symlink(target, "libraries/linked")
	badLink := e.symlink(target, "libraries/bad name") // invalid name AND a link
	set := e.mustDiscover()
	wantNames(t, set)
	wantWarning(t, set, link, WarnIsSymlink)
	wantWarning(t, set, badLink, WarnIsSymlink) // symlink check precedes the name check (A60)
	for _, w := range set.Warnings {
		if w.Code == WarnInvalidName {
			t.Errorf("symlink child must not also yield %s: %v", WarnInvalidName, w)
		}
	}
}

func TestMountParentInvalidChildNameSkipped(t *testing.T) {
	e := newRootsEnv(t)
	e.parent()
	bad := e.mkdir("libraries/bad name")
	e.mkdir("libraries/good")
	set := e.mustDiscover()
	wantNames(t, set, "good")
	wantWarning(t, set, bad, WarnInvalidName)
}

func TestMountParentCollisionWithPrimaryEntrySkipped(t *testing.T) {
	e := newRootsEnv(t)
	e.parent()
	e.mkdir("library/clash")
	clash := e.mkdir("libraries/clash")
	e.mkdir("libraries/fine")
	set := e.mustDiscover()
	wantNames(t, set, "fine")
	wantWarning(t, set, clash, WarnNameCollision)
}

func TestMountParentBeatsLegacyOfSameName(t *testing.T) { // SC-009, FR-047
	e := newRootsEnv(t)
	parent := e.parent()
	child := e.mkdir("libraries/library2")
	legacy := e.mkdir("library2")
	e.mount(legacy)
	e.mount(child)
	set := e.mustDiscover()
	wantNames(t, set, "library2")
	r := set.Extras[0]
	if r.Path != child || r.Source != SourceParent {
		t.Fatalf("winner = %+v, want the mount-parent child under %s", r, parent)
	}
	wantWarning(t, set, legacy, WarnNameCollision)
	if len(set.Warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly the legacy collision", set.Warnings)
	}
}

func TestMountParentExcludedFromLegacyEvenWhenMountPoint(t *testing.T) {
	e := newRootsEnv(t)
	parent := e.parent() // base/libraries starts with "library"
	e.mount(parent)
	set := e.mustDiscover()
	wantNames(t, set) // not a root, no child
	wantNoWarnings(t, set)
}

func TestMountParentExcludedFromLegacyWhenParentDisabledToo(t *testing.T) {
	// With the parent disabled it is just another library* directory; it is the
	// legacy source, so only mounts count. Not a mount -> ignored.
	e := newRootsEnv(t)
	e.mkdir("libraries")
	e.cfg.LibrariesDir = "NoNe"
	wantNames(t, e.mustDiscover())
}

func TestMountParentSortedAcrossSources(t *testing.T) {
	e := newRootsEnv(t)
	e.parent()
	e.mkdir("libraries/zeta")
	e.mkdir("libraries/alpha")
	l := e.mkdir("library2")
	e.mount(l)
	set := e.mustDiscover()
	wantNames(t, set, "alpha", "library2", "zeta")
	if findExtra(t, set, "alpha").Source != SourceParent || findExtra(t, set, "library2").Source != SourceLegacy {
		t.Fatalf("sources wrong: %+v", set.Extras)
	}
}

func TestMountParentVolumeAtParentItself(t *testing.T) { // A53
	e := newRootsEnv(t)
	parent := e.parent()
	e.mount(parent)
	e.mkdir("libraries/one")
	e.mkdir("libraries/two")
	set := e.mustDiscover()
	wantNames(t, set, "one", "two")
	if set.LibrariesDir != parent {
		t.Fatalf("LibrariesDir = %q", set.LibrariesDir)
	}
}

func TestMountParentNoReadOnlyHintOnlyStatfsOrEnv(t *testing.T) {
	e := newRootsEnv(t)
	parent := e.parent()
	rw, ro := e.mkdir("libraries/rw"), e.mkdir("libraries/ro")
	e.mount(rw)
	e.mount(ro)
	set := e.mustDiscover()
	if findExtra(t, set, "ro").ReadOnly || findExtra(t, set, "rw").ReadOnly {
		t.Fatal("no :ro hint exists in discovery: both must be writable without statfs/env")
	}
	e.roPaths[ro] = true
	set = e.mustDiscover()
	if !findExtra(t, set, "ro").ReadOnly || findExtra(t, set, "rw").ReadOnly {
		t.Fatalf("statfs must decide per child: %+v", set.Extras)
	}
	e.roPaths = map[string]bool{}
	e.cfg.ReadOnlyStorage = true
	set = e.mustDiscover()
	if !findExtra(t, set, "rw").ReadOnly {
		t.Fatal("READ_ONLY_STORAGE must mark mount-parent children")
	}
	_ = parent
}

func TestMountParentSeamsInjected(t *testing.T) {
	e := newRootsEnv(t)
	parent := e.parent()
	e.mkdir("libraries/real")
	var listed []string
	e.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
		listed = append(listed, p)
		return os.ReadDir(p)
	}
	var lstated []string
	e.cfg.Lstat = func(p string) (fs.FileInfo, error) {
		lstated = append(lstated, p)
		return os.Lstat(p)
	}
	e.mustDiscover()
	if !contains(listed, parent) {
		t.Errorf("ReadDir seam not used for the mount parent: %v", listed)
	}
	if !contains(lstated, filepath.Join(parent, "real")) {
		t.Errorf("Lstat seam not used for children: %v", lstated)
	}
}

func contains(l []string, s string) bool {
	return slices.Contains(l, s)
}

func TestMountParentReadDirFailureIsStartupError(t *testing.T) {
	e := newRootsEnv(t)
	parent := e.parent()
	e.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
		if p == parent {
			return nil, os.ErrPermission
		}
		return os.ReadDir(p)
	}
	e.mustFail(parent)
}

func TestMountParentRootsAreNeverNestedOrOverlapping(t *testing.T) {
	e := newRootsEnv(t)
	e.parent()
	e.mkdir("libraries/bookdrop")
	e.mkdir("libraries/bookdrop2")
	e.mkdir("libraries/bookdrop-x")
	set := e.mustDiscover()
	wantNames(t, set, "bookdrop", "bookdrop-x", "bookdrop2")
}

func TestMountParentChildCanonicalised(t *testing.T) {
	e := newRootsEnv(t)
	e.parent()
	e.mkdir("libraries/d")
	set := e.mustDiscover()
	if r := findExtra(t, set, "d"); r.Path != e.p("libraries", "d") {
		t.Fatalf("path = %q", r.Path)
	}
}

// --- LIBRARIES_DIR validation ---------------------------------------------

func TestLibrariesDirMissing(t *testing.T) {
	t.Run("default value: INFO and no roots", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.LibrariesDir = e.p("libraries") // does not exist
		e.cfg.LibrariesDirSet = false
		buf := captureLogs(t)
		set := e.mustDiscover()
		wantNames(t, set)
		if set.LibrariesDir != "" {
			t.Fatalf("LibrariesDir = %q, want empty", set.LibrariesDir)
		}
		wantLog(t, buf, "INFO", "libraries")
	})
	t.Run("env set explicitly: startup error", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.LibrariesDir = e.p("libraries")
		e.cfg.LibrariesDirSet = true
		e.mustFail(e.p("libraries"))
	})
	t.Run("not a directory, default", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.LibrariesDir = e.touch("libraries")
		wantNames(t, e.mustDiscover())
	})
	t.Run("not a directory, env set", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.LibrariesDir = e.touch("libraries")
		e.cfg.LibrariesDirSet = true
		e.mustFail(e.p("libraries"))
	})
}

func TestLibrariesDirRelativeIsError(t *testing.T) {
	for _, set := range []bool{false, true} {
		e := newRootsEnv(t)
		e.cfg.LibrariesDir = "libraries"
		e.cfg.LibrariesDirSet = set
		e.mustFail("libraries")
	}
}

func TestLibrariesDirNoneDisablesWithoutReading(t *testing.T) {
	for _, v := range []string{"none", "NONE", "None", " none "} {
		e := newRootsEnv(t)
		parent := e.mkdir("libraries")
		e.mkdir("libraries/child")
		e.cfg.LibrariesDir = v
		e.cfg.LibrariesDirSet = true
		e.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
			if p == parent {
				t.Errorf("%q: the disabled mount parent must not be read", v)
			}
			return os.ReadDir(p)
		}
		set := e.mustDiscover()
		wantNames(t, set)
		if set.LibrariesDir != "" {
			t.Errorf("%q: LibrariesDir = %q, want empty", v, set.LibrariesDir)
		}
	}
}

func TestLibrariesDirForbiddenOverlapIsStartupError(t *testing.T) {
	cases := []struct {
		name string
		prep func(e *rootsEnv) string // returns the LIBRARIES_DIR value
	}{
		{"deny-listed /etc", func(e *rootsEnv) string { return "/etc" }},
		{"deny-listed /proc", func(e *rootsEnv) string { return "/proc" }},
		{"root /", func(e *rootsEnv) string { return "/" }},
		{"equals primary", func(e *rootsEnv) string { return e.p("library") }},
		{"inside primary", func(e *rootsEnv) string { return e.mkdir("library/mounts") }},
		{"containing primary", func(e *rootsEnv) string { return e.base }},
		{"equals IMPORT_DIR", func(e *rootsEnv) string { return e.p("import") }},
		{"inside IMPORT_DIR", func(e *rootsEnv) string { return e.mkdir("import/x") }},
		{"equals DATA_DIR", func(e *rootsEnv) string { return e.p("data") }},
		{"inside DATA_DIR", func(e *rootsEnv) string { return e.mkdir("data/x") }},
		{"containing DATA_DIR", func(e *rootsEnv) string {
			holder := e.mkdir("holder")
			d := e.mkdir("holder/data")
			e.cfg.Forbidden = []string{d}
			return holder
		}},
	}
	for _, c := range cases {
		for _, set := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				e := newRootsEnv(t)
				v := c.prep(e)
				if _, err := os.Stat(v); err != nil {
					t.Skipf("fixture path missing on this host: %v", err)
				}
				e.cfg.LibrariesDir = v
				e.cfg.LibrariesDirSet = set
				e.mustFail()
			})
		}
	}
}

func TestLibrariesDirExplicitModeDoesNotUseParent(t *testing.T) {
	t.Run("LIBRARY_EXTRA_ROOTS set", func(t *testing.T) {
		e := newRootsEnv(t)
		parent := e.parent()
		e.mkdir("libraries/child")
		x := e.mkdir("disks/x")
		e.cfg.ExtraEnv = x
		e.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
			if p == parent {
				t.Error("explicit mode must not read the mount parent")
			}
			return os.ReadDir(p)
		}
		set := e.mustDiscover()
		wantNames(t, set, "x")
		if set.LibrariesDir != "" {
			t.Fatalf("LibrariesDir = %q, want empty in explicit mode", set.LibrariesDir)
		}
	})
	t.Run("none counts as explicit", func(t *testing.T) {
		e := newRootsEnv(t)
		e.parent()
		e.mkdir("libraries/child")
		e.cfg.ExtraEnv = "none"
		set := e.mustDiscover()
		wantNames(t, set)
		if set.LibrariesDir != "" {
			t.Fatalf("LibrariesDir = %q", set.LibrariesDir)
		}
	})
	t.Run("parent is not validated in explicit mode", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.LibrariesDir = "relative/nonsense"
		e.cfg.LibrariesDirSet = true
		e.cfg.ExtraEnv = e.mkdir("disks/x")
		wantNames(t, e.mustDiscover(), "x")
	})
	t.Run("forbidden parent is not an error in explicit mode", func(t *testing.T) {
		e := newRootsEnv(t)
		e.cfg.LibrariesDir = "/etc"
		e.cfg.LibrariesDirSet = true
		e.cfg.ExtraEnv = e.mkdir("disks/x")
		wantNames(t, e.mustDiscover(), "x")
	})
}

func TestLibrariesDirExplicitEntryBelowAccepted(t *testing.T) { // A56
	e := newRootsEnv(t)
	e.parent()
	x := e.mkdir("libraries/below")
	e.cfg.ExtraEnv = x + ":ro"
	set := e.mustDiscover()
	wantNames(t, set, "below")
	if set.LibrariesDir != "" {
		t.Fatalf("LibrariesDir = %q, want empty in explicit mode", set.LibrariesDir)
	}
}

func TestLibrariesDirExplicitEntryEqualIsError(t *testing.T) { // A59
	for _, set := range []bool{false, true} {
		e := newRootsEnv(t)
		parent := e.parent()
		e.cfg.LibrariesDirSet = set
		e.cfg.ExtraEnv = parent
		e.mustFail(parent, "mount parent")
	}
}

func TestLibrariesDirIsCanonical(t *testing.T) {
	e := newRootsEnv(t)
	real := e.mkdir("real-libs")
	e.mkdir("real-libs/child")
	link := e.symlink(real, "libs-link")
	e.cfg.LibrariesDir = link
	e.cfg.LibrariesDirSet = true
	set := e.mustDiscover()
	if set.LibrariesDir != real {
		t.Fatalf("LibrariesDir = %q, want canonical %q", set.LibrariesDir, real)
	}
	wantNames(t, set, "child")
	if p := set.Extras[0].Path; p != filepath.Join(real, "child") {
		t.Fatalf("child path = %q, want it listed from the canonical parent", p)
	}
}

func TestLibrariesDirNeverARootOrExtra(t *testing.T) {
	e := newRootsEnv(t)
	parent := e.parent()
	e.mount(parent)
	set := e.mustDiscover()
	for _, r := range set.Extras {
		if r.Path == parent {
			t.Fatalf("mount parent %q must never be a root", parent)
		}
	}
	if set.Primary.Path == parent {
		t.Fatal("mount parent must never be the primary")
	}
}
