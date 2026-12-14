package pathx

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ContentRoot is one confined content tree: the primary root or an extra root.
type ContentRoot struct {
	Name     string // basename; "" for the primary root
	Path     string // canonical real path (EvalSymlinks)
	ReadOnly bool   // READ_ONLY_STORAGE || statfs ST_RDONLY || :ro hint, fixed at startup
	Primary  bool
	Explicit bool   // from LIBRARY_EXTRA_ROOTS (true) vs auto-discovered
	Source   string // "explicit" | "parent" | "legacy"; "" for the primary
}

// RootWarning reports a discovered candidate that was skipped.
type RootWarning struct {
	Path string
	Code string // ROOT_NAME_COLLISION | ROOT_INVALID_NAME | ROOT_IS_SYMLINK
}

// RootSet is the validated set of content roots.
type RootSet struct {
	Primary  ContentRoot
	Extras   []ContentRoot // byte-order by Name, all sources
	Warnings []RootWarning
	// LibrariesDir is the canonical mount parent, "" when disabled, unused or
	// in explicit mode.
	LibrariesDir string
}

// Warning codes carried by RootWarning.Code.
const (
	WarnNameCollision = "ROOT_NAME_COLLISION"
	WarnInvalidName   = "ROOT_INVALID_NAME"
	WarnIsSymlink     = "ROOT_IS_SYMLINK"
)

// Root sources carried by ContentRoot.Source.
const (
	SourceExplicit = "explicit"
	SourceParent   = "parent"
	SourceLegacy   = "legacy"
)

// RootConfig is the input of DiscoverRoots. Nil seams select the real
// implementation.
type RootConfig struct {
	Primary         string
	ExtraEnv        string // raw LIBRARY_EXTRA_ROOTS
	ReadOnlyStorage bool
	Forbidden       []string // configured IMPORT_DIR / DATA_DIR, added to the built-in deny-list
	LibrariesDir    string   // raw LIBRARIES_DIR (default /libraries)
	LibrariesDirSet bool     // env var present and non-empty

	// LegacyBase is the directory whose children named library* are the legacy
	// discovery source. "" means "/". It exists so tests can use temp dirs.
	LegacyBase string

	MountInfo func() (io.Reader, error)
	Statfs    func(string) (bool, error)
	ReadDir   func(string) ([]fs.DirEntry, error)
	Lstat     func(string) (fs.FileInfo, error)
}

// rootNameRE is the grammar of a logical root name (FR-004).
var rootNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// builtinForbidden is the deny-list of research R-5; configured IMPORT_DIR and
// DATA_DIR are added to it.
var builtinForbidden = []string{"/", "/import", "/app/data", "/proc", "/sys", "/dev", "/etc", "/run"}

// candidate is a root proposed by one of the three sources.
type candidate struct {
	path     string // as configured/listed; used in messages and warnings
	source   string
	explicit bool
	roHint   bool
}

type discoverer struct {
	cfg       RootConfig
	forbidden []string
	primary   ContentRoot
	extras    []ContentRoot
	warnings  []RootWarning
	primEnts  map[string]struct{} // top-level names of the primary, lazily read
	names     map[string]string   // accepted extra name -> path
	mounts    MountSet
	mountsSet bool
}

// DiscoverRoots validates and discovers the content roots (research R-3, R-5,
// R-19..R-21).
func DiscoverRoots(cfg RootConfig) (RootSet, error) {
	if cfg.ReadDir == nil {
		cfg.ReadDir = os.ReadDir
	}
	if cfg.Lstat == nil {
		cfg.Lstat = os.Lstat
	}
	if cfg.MountInfo == nil {
		cfg.MountInfo = openMountInfo
	}
	if cfg.Statfs == nil {
		cfg.Statfs = IsReadOnlyMount
	}
	d := &discoverer{cfg: cfg, names: map[string]string{}}

	primary, err := canonicalRoot(cfg.Primary)
	if err != nil {
		return RootSet{}, fmt.Errorf("library root %q: %w", cfg.Primary, err)
	}
	d.primary = ContentRoot{Path: primary, Primary: true, ReadOnly: d.readOnly(primary, false)}

	d.forbidden = d.forbiddenList()

	set := RootSet{Primary: d.primary}
	var libDir string
	explicitEnv := strings.TrimSpace(cfg.ExtraEnv)
	switch {
	case explicitEnv != "":
		if !strings.EqualFold(explicitEnv, "none") {
			if err := d.explicit(cfg.ExtraEnv); err != nil {
				return RootSet{}, err
			}
		}
	default:
		if libDir, err = d.mountParent(); err != nil {
			return RootSet{}, err
		}
		if err := d.discoverParentChildren(libDir); err != nil {
			return RootSet{}, err
		}
		if err := d.discoverLegacy(libDir); err != nil {
			return RootSet{}, err
		}
	}

	sort.Slice(d.extras, func(i, j int) bool { return d.extras[i].Name < d.extras[j].Name })
	set.Extras = d.extras
	set.Warnings = d.warnings
	set.LibrariesDir = libDir
	return set, nil
}

// readOnly computes the per-root flag: READ_ONLY_STORAGE, the :ro hint, or the
// statfs of the root. A failing statfs is not read-only (A26).
func (d *discoverer) readOnly(path string, hint bool) bool {
	if d.cfg.ReadOnlyStorage || hint {
		return true
	}
	ro, err := d.cfg.Statfs(path)
	if err != nil {
		slog.Debug("statfs failed; treating root as writable", "path", path, "error", err)
		return false
	}
	return ro
}

func (d *discoverer) forbiddenList() []string {
	var out []string
	add := func(p string) {
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		out = append(out, p)
		if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
			out = append(out, real)
		}
	}
	for _, p := range builtinForbidden {
		add(p)
	}
	for _, p := range d.cfg.Forbidden {
		add(p)
	}
	return out
}

// denyCheck reports a path that is, lies inside or contains a forbidden location.
func (d *discoverer) denyCheck(path string) error {
	for _, f := range d.forbidden {
		switch {
		case path == f:
			return fmt.Errorf("%s is the forbidden location %s", path, f)
		case f == "/":
			// everything lies inside "/"; only equality is an error
		case isWithin(f, path):
			return fmt.Errorf("%s lies inside the forbidden location %s", path, f)
		case isWithin(path, f):
			return fmt.Errorf("%s contains the forbidden location %s", path, f)
		}
	}
	return nil
}

// overlapCheck reports equality, nesting or containment against the primary
// and every accepted extra.
func (d *discoverer) overlapCheck(path string) error {
	others := []string{d.primary.Path}
	for _, r := range d.extras {
		others = append(others, r.Path)
	}
	for _, o := range others {
		switch {
		case path == o:
			return fmt.Errorf("%s is the same directory as root %s", path, o)
		case isWithin(o, path):
			return fmt.Errorf("%s lies inside root %s", path, o)
		case isWithin(path, o):
			return fmt.Errorf("%s contains root %s", path, o)
		}
	}
	return nil
}

// fatalChecks runs steps 3 and 4 of R-5; both are fatal in every mode. All
// violations are reported so the message names every path involved.
func (d *discoverer) fatalChecks(path string) error {
	return errors.Join(d.denyCheck(path), d.overlapCheck(path))
}

// explicit handles LIBRARY_EXTRA_ROOTS entries (R-5).
func (d *discoverer) explicit(raw string) error {
	parentReal := d.explicitModeParent()
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		path, hint := entry, false
		if i := strings.LastIndex(entry, ":"); i >= 0 {
			if entry[i+1:] != "ro" {
				return fmt.Errorf("LIBRARY_EXTRA_ROOTS entry %q: unsupported suffix %q (only :ro is allowed)", entry, entry[i:])
			}
			path, hint = entry[:i], true
		}
		if !filepath.IsAbs(path) {
			return fmt.Errorf("LIBRARY_EXTRA_ROOTS entry %q: path must be absolute", entry)
		}
		path = filepath.Clean(path)
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("LIBRARY_EXTRA_ROOTS entry %q: %w", entry, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("LIBRARY_EXTRA_ROOTS entry %q: %s is not a directory", entry, path)
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("LIBRARY_EXTRA_ROOTS entry %q: %w", entry, err)
		}
		if parentReal != "" && real == parentReal {
			return fmt.Errorf("LIBRARY_EXTRA_ROOTS entry %q: %s is the mount parent LIBRARIES_DIR, not a library", entry, real)
		}
		c := candidate{path: path, source: SourceExplicit, explicit: true, roHint: hint}
		if _, err := d.accept(c, real); err != nil {
			return fmt.Errorf("LIBRARY_EXTRA_ROOTS entry %q: %w", entry, err)
		}
	}
	return nil
}

// explicitModeParent returns the canonical LIBRARIES_DIR when it names an
// existing directory, "" otherwise. It is only used for the A59 comparison;
// nothing else about the value is validated in explicit mode.
func (d *discoverer) explicitModeParent() string {
	v := strings.TrimSpace(d.cfg.LibrariesDir)
	if v == "" || strings.EqualFold(v, "none") || !filepath.IsAbs(v) {
		return ""
	}
	real, err := filepath.EvalSymlinks(v)
	if err != nil {
		return ""
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return ""
	}
	return real
}

// accept runs steps 3..6 of R-5 for a candidate whose canonical path is real.
// Explicit candidates fail on name problems; discovered ones are skipped with a
// warning (ok == false, nil error).
func (d *discoverer) accept(c candidate, real string) (bool, error) {
	if err := d.fatalChecks(real); err != nil {
		return false, err
	}
	name := filepath.Base(c.path)
	if !rootNameRE.MatchString(name) {
		if c.explicit {
			return false, fmt.Errorf("root name %q of %s is invalid (want %s)", name, c.path, rootNameRE)
		}
		d.warn(c.path, WarnInvalidName)
		return false, nil
	}
	if other, taken := d.names[name]; taken {
		if c.explicit {
			return false, fmt.Errorf("root name %q of %s collides with %s", name, c.path, other)
		}
		d.warn(c.path, WarnNameCollision)
		return false, nil
	}
	ents, err := d.primaryEntries()
	if err != nil {
		return false, err
	}
	if _, taken := ents[name]; taken {
		if c.explicit {
			return false, fmt.Errorf("root name %q of %s collides with the entry %s in the library root", name, c.path, filepath.Join(d.primary.Path, name))
		}
		d.warn(c.path, WarnNameCollision)
		return false, nil
	}
	d.names[name] = c.path
	d.extras = append(d.extras, ContentRoot{
		Name:     name,
		Path:     real,
		ReadOnly: d.readOnly(real, c.roHint),
		Explicit: c.explicit,
		Source:   c.source,
	})
	return true, nil
}

func (d *discoverer) warn(path, code string) {
	slog.Warn("skipping discovered library root", "path", path, "code", code)
	d.warnings = append(d.warnings, RootWarning{Path: path, Code: code})
}

func (d *discoverer) primaryEntries() (map[string]struct{}, error) {
	if d.primEnts != nil {
		return d.primEnts, nil
	}
	ents, err := d.cfg.ReadDir(d.primary.Path)
	if err != nil {
		return nil, fmt.Errorf("list library root %s: %w", d.primary.Path, err)
	}
	d.primEnts = make(map[string]struct{}, len(ents))
	for _, e := range ents {
		d.primEnts[e.Name()] = struct{}{}
	}
	return d.primEnts, nil
}

func (d *discoverer) mountSet() MountSet {
	if !d.mountsSet {
		d.mounts = ReadMountSet(d.cfg.MountInfo)
		d.mountsSet = true
	}
	return d.mounts
}

// mountParent validates LIBRARIES_DIR (R-20) and returns its canonical path,
// or "" when the mount parent is disabled or absent.
func (d *discoverer) mountParent() (string, error) {
	v := strings.TrimSpace(d.cfg.LibrariesDir)
	set := d.cfg.LibrariesDirSet
	if v == "" {
		v, set = "/libraries", false
	}
	if strings.EqualFold(v, "none") {
		return "", nil
	}
	if !filepath.IsAbs(v) {
		return "", fmt.Errorf("LIBRARIES_DIR %q: must be an absolute path or \"none\"", v)
	}
	v = filepath.Clean(v)
	info, err := os.Stat(v)
	if err != nil || !info.IsDir() {
		if set {
			if err == nil {
				err = errors.New("not a directory")
			}
			return "", fmt.Errorf("LIBRARIES_DIR %s: %w", v, err)
		}
		slog.Info("no mount parent: LIBRARIES_DIR does not exist or is not a directory", "path", v)
		return "", nil
	}
	real, err := filepath.EvalSymlinks(v)
	if err != nil {
		return "", fmt.Errorf("LIBRARIES_DIR %s: %w", v, err)
	}
	if err := d.fatalChecks(real); err != nil {
		return "", fmt.Errorf("LIBRARIES_DIR %s: %w", v, err)
	}
	return real, nil
}

// discoverParentChildren lists the mount parent (R-19 source 1, R-21).
func (d *discoverer) discoverParentChildren(parent string) error {
	if parent == "" {
		return nil
	}
	ents, err := d.cfg.ReadDir(parent)
	if err != nil {
		return fmt.Errorf("LIBRARIES_DIR %s: cannot list: %w", parent, err)
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(parent, name)
		info, err := d.cfg.Lstat(path)
		if err != nil {
			slog.Warn("skipping mount-parent child that cannot be examined", "path", path, "error", err)
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			slog.Warn("mount-parent child is a symlink", "path", path)
			d.warnings = append(d.warnings, RootWarning{Path: path, Code: WarnIsSymlink})
			continue
		}
		if !info.IsDir() {
			continue
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			slog.Warn("skipping mount-parent child that cannot be resolved", "path", path, "error", err)
			continue
		}
		if !d.mountSet().IsMountPoint(path) {
			slog.Info("mount-parent child is not a mount point; accepting it as a library root", "path", path)
		}
		if _, err := d.accept(candidate{path: path, source: SourceParent}, real); err != nil {
			return fmt.Errorf("mount-parent child %s: %w", path, err)
		}
	}
	return nil
}

// discoverLegacy finds library* mount points directly under LegacyBase (R-3).
func (d *discoverer) discoverLegacy(parent string) error {
	base := d.cfg.LegacyBase
	if base == "" {
		base = "/"
	}
	ents, err := d.cfg.ReadDir(base)
	if err != nil {
		slog.Warn("cannot list the legacy library base; no legacy roots", "path", base, "error", err)
		return nil
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "library") {
			continue
		}
		path := filepath.Join(base, name)
		info, err := d.cfg.Lstat(path)
		if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			continue // links and non-directories at the base are ignored silently (A60)
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		if path == d.primary.Path || real == d.primary.Path || (parent != "" && (path == parent || real == parent)) {
			continue
		}
		ms := d.mountSet()
		if !ms.IsMountPoint(path) && !ms.IsMountPoint(real) {
			slog.Info("ignoring library* directory that is not a mount point", "path", path)
			continue
		}
		if _, err := d.accept(candidate{path: path, source: SourceLegacy}, real); err != nil {
			return fmt.Errorf("discovered library root %s: %w", path, err)
		}
	}
	return nil
}
