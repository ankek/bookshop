// Package pathx confines every filesystem access to the configured content and
// import roots.
//
// Gate G4 (input.md §5): this helper must exist BEFORE the first feature that
// touches a file, never retrofitted. Every filesystem operation in the
// application goes through a Resolver — the constraint is enforced here, once,
// audited, rather than by a check at each call site (input.md §4, DIRECTORY
// CONTRACT).
package pathx

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrOutsideRoot is returned when a resolved path escapes its root.
var ErrOutsideRoot = errors.New("path escapes the configured root")

// ErrReadOnly is returned when a write is attempted under safe mode.
var ErrReadOnly = errors.New("storage is in read-only (safe) mode")

// Root names one of the two confined trees.
type Root string

const (
	// RootLibrary is the content mount, /library by default. It is a mount
	// ROOT containing many libraries, not a single library.
	RootLibrary Root = "library"
	// RootImport is the import staging folder, /import by default.
	RootImport Root = "import"
)

// Resolver validates untrusted paths against a root.
//
// ReadOnly reflects the no-write storage mode (input.md §3: network/NAS
// storage is unsupported for writes). Under it every mutating helper refuses,
// so a write cannot slip through a code path that forgot to check.
type Resolver struct {
	libraryRoot string
	importRoot  string
	readOnly    bool

	// Multi-root state (feature 008). Populated by NewMulti.
	set RootSet
	// statfs and removeFn are test seams; nil selects the real implementation.
	statfs   func(string) (bool, error)
	removeFn func(string) error
	// writeHook is a test-only audit seam (T019): it records mutating
	// operations (op, path). Always nil in production.
	writeHook func(op, path string)
}

// ErrUseLogical is returned by Rel(RootLibrary, ...) once T018 forbids the
// single-root relative form. It is only declared for now (A40): Rel still works.
var ErrUseLogical = errors.New("use Logical for library paths")

// NewMulti builds a Resolver over a validated RootSet. The roots of the set
// are expected to be canonical (DiscoverRoots output); import is canonicalised
// like in New. LIBRARIES_DIR is deliberately never part of the set.
func NewMulti(set RootSet, importRoot string, readOnly bool) (*Resolver, error) {
	r, err := New(set.Primary.Path, importRoot, readOnly)
	if err != nil {
		return nil, err
	}
	set.Primary.Primary = true
	set.Primary.Path = r.libraryRoot
	r.set = set
	return r, nil
}

// Roots returns the configured content roots, primary first, then the extras
// in set order. The slice is a copy.
func (r *Resolver) Roots() []ContentRoot {
	out := make([]ContentRoot, 0, 1+len(r.set.Extras))
	out = append(out, r.set.Primary)
	return append(out, r.set.Extras...)
}

// Real maps a logical library path to an absolute path. It is purely lexical:
// the path is cleaned, absolute input and ".." escapes are refused, a first
// segment equal to an extra root name selects that root, anything else lives
// under the primary root. Symlinks are not evaluated here.
func (r *Resolver) Real(logical string) (string, error) {
	if filepath.IsAbs(logical) {
		return "", fmt.Errorf("%w: %q is absolute, not a logical path", ErrOutsideRoot, logical)
	}
	c := filepath.ToSlash(filepath.Clean(logical))
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("%w: %q escapes the root", ErrOutsideRoot, logical)
	}
	if c == "." {
		return r.set.Primary.Path, nil
	}
	first, rest, _ := strings.Cut(c, "/")
	for _, e := range r.set.Extras {
		if e.Name != "" && e.Name == first {
			if rest == "" {
				return e.Path, nil
			}
			return filepath.Join(e.Path, filepath.FromSlash(rest)), nil
		}
	}
	return filepath.Join(r.set.Primary.Path, filepath.FromSlash(c)), nil
}

// Logical maps an absolute path inside a root to its logical form (primary:
// relative, "." for the root itself; extra: name/relative). The longest
// matching root wins. Paths in no root yield ErrOutsideRoot.
func (r *Resolver) Logical(abs string) (string, error) {
	if !filepath.IsAbs(abs) {
		return "", fmt.Errorf("%w: %q is not absolute", ErrOutsideRoot, abs)
	}
	abs = filepath.Clean(abs)
	best := -1
	roots := r.Roots()
	for i, root := range roots {
		if isWithin(root.Path, abs) && (best < 0 || len(root.Path) > len(roots[best].Path)) {
			best = i
		}
	}
	if best < 0 {
		return "", fmt.Errorf("%w: %s is not under any content root", ErrOutsideRoot, abs)
	}
	root := roots[best]
	rel, err := filepath.Rel(root.Path, abs)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrOutsideRoot, err)
	}
	rel = filepath.ToSlash(rel)
	if root.Primary || root.Name == "" {
		return rel, nil
	}
	if rel == "." {
		return root.Name, nil
	}
	return root.Name + "/" + rel, nil
}

// Contains reports segment-safe membership of abs in any content root.
// Relative and empty paths are never contained.
func (r *Resolver) Contains(abs string) bool {
	if abs == "" || !filepath.IsAbs(abs) {
		return false
	}
	abs = filepath.Clean(abs)
	for _, root := range r.Roots() {
		if isWithin(root.Path, abs) {
			return true
		}
	}
	return false
}

// ReadOnlyAt reports whether the real path lies on read-only storage: the
// owning root is flagged read-only, or statfs of the nearest existing ancestor
// directory reports ST_RDONLY (catches :ro mounts nested under a root). A
// failing statfs is not read-only (A26).
func (r *Resolver) ReadOnlyAt(real string) bool {
	real = filepath.Clean(real)
	best := -1
	roots := r.Roots()
	for i, root := range roots {
		if isWithin(root.Path, real) && (best < 0 || len(root.Path) > len(roots[best].Path)) {
			best = i
		}
	}
	if best >= 0 && roots[best].ReadOnly {
		return true
	}
	dir := filepath.Dir(real)
	for {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		up := filepath.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	fn := r.statfs
	if fn == nil {
		fn = IsReadOnlyMount
	}
	ro, err := fn(dir)
	if err != nil {
		slog.Debug("statfs failed; treating path as writable", "path", dir, "error", err)
		return false
	}
	return ro
}

func (r *Resolver) audit(op, path string) {
	if r.writeHook != nil {
		r.writeHook(op, path)
	}
}

// New builds a Resolver. Both roots are resolved through symlinks at
// construction so that a symlinked mount does not defeat containment later.
func New(libraryRoot, importRoot string, readOnly bool) (*Resolver, error) {
	lib, err := canonicalRoot(libraryRoot)
	if err != nil {
		return nil, fmt.Errorf("library root %q: %w", libraryRoot, err)
	}
	imp, err := canonicalRoot(importRoot)
	if err != nil {
		return nil, fmt.Errorf("import root %q: %w", importRoot, err)
	}
	return &Resolver{
		libraryRoot: lib,
		importRoot:  imp,
		readOnly:    readOnly,
		set:         RootSet{Primary: ContentRoot{Path: lib, Primary: true}},
	}, nil
}

func canonicalRoot(p string) (string, error) {
	if p == "" {
		return "", errors.New("root must not be empty")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	// EvalSymlinks fails if the root does not exist yet; that is a startup
	// error worth surfacing, since a missing content root means every scan
	// would silently find nothing.
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// ReadOnly reports whether safe mode is active.
func (r *Resolver) ReadOnly() bool { return r.readOnly }

// RootPath returns the absolute path of a root.
func (r *Resolver) RootPath(root Root) string {
	if root == RootImport {
		return r.importRoot
	}
	return r.libraryRoot
}

// Resolve validates an absolute or root-relative path and returns its cleaned
// absolute form.
//
// It rejects anything that escapes the root after cleaning, which covers "..",
// absolute paths pointing elsewhere, and the prefix-collision case where
// /library-other appears to start with /library.
//
// It deliberately does NOT resolve symlinks on the candidate: a book file may
// legitimately be a symlink inside the library, and EvalSymlinks would fail on
// a path that does not exist yet (a move destination). Symlink containment is
// enforced separately by ResolveExisting.
func (r *Resolver) Resolve(root Root, candidate string) (string, error) {
	if root != RootImport {
		if filepath.IsAbs(candidate) {
			abs := filepath.Clean(candidate)
			if !r.Contains(abs) {
				return "", fmt.Errorf("%w: %s is not under any content root", ErrOutsideRoot, abs)
			}
			return abs, nil
		}
		return r.Real(candidate)
	}
	base := r.RootPath(root)

	var abs string
	if filepath.IsAbs(candidate) {
		abs = filepath.Clean(candidate)
	} else {
		abs = filepath.Join(base, candidate)
	}

	if !isWithin(base, abs) {
		return "", fmt.Errorf("%w: %s is not under %s", ErrOutsideRoot, abs, base)
	}
	return abs, nil
}

// ResolveExisting resolves a path that must already exist, and additionally
// verifies containment AFTER following symlinks.
//
// This is the check that matters for reads of user-supplied paths: a symlink
// inside /library pointing at /etc would pass Resolve but must not be served.
func (r *Resolver) ResolveExisting(root Root, candidate string) (string, error) {
	abs, err := r.Resolve(root, candidate)
	if err != nil {
		return "", err
	}

	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	if root != RootImport {
		if !r.Contains(real) || !r.linksStayInSet(abs) {
			return "", fmt.Errorf("%w: %s resolves outside the content roots", ErrOutsideRoot, abs)
		}
		return real, nil
	}
	if !isWithin(r.RootPath(root), real) {
		return "", fmt.Errorf("%w: %s resolves outside %s", ErrOutsideRoot, abs, r.RootPath(root))
	}
	return real, nil
}

// linksStayInSet verifies that every symlink met on the way from the owning
// root down to abs resolves, on its own, to a path inside the root set. A link
// into LIBRARIES_DIR (the mount parent, never a root) is refused even when the
// remainder of the path would land back inside a root (NFR-001, rows 14..15).
func (r *Resolver) linksStayInSet(abs string) bool {
	var base string
	for _, root := range r.Roots() {
		if isWithin(root.Path, abs) && len(root.Path) > len(base) {
			base = root.Path
		}
	}
	if base == "" {
		return false
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == "." {
		return err == nil
	}
	cur := base
	for seg := range strings.SplitSeq(rel, string(os.PathSeparator)) {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			return false
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		real, err := filepath.EvalSymlinks(cur)
		if err != nil || !r.Contains(real) {
			return false
		}
	}
	return true
}

// Rel returns the path relative to the root, for storage in the database.
//
// Sub-paths are stored relative so that changing the mount point does not
// require rewriting every row (reverse-engineering.md §12.4).
func (r *Resolver) Rel(root Root, abs string) (string, error) {
	resolved, err := r.Resolve(root, abs)
	if err != nil {
		return "", err
	}
	if root != RootImport {
		// Delegating alias of Logical until T018 switches ErrUseLogical on.
		return r.Logical(resolved)
	}
	return filepath.Rel(r.RootPath(root), resolved)
}

// Open opens a file for reading, confined to the root.
func (r *Resolver) Open(root Root, candidate string) (*os.File, error) {
	abs, err := r.ResolveExisting(root, candidate)
	if err != nil {
		return nil, err
	}
	return os.Open(abs)
}

// Stat stats a path, confined to the root.
func (r *Resolver) Stat(root Root, candidate string) (fs.FileInfo, error) {
	abs, err := r.ResolveExisting(root, candidate)
	if err != nil {
		return nil, err
	}
	return os.Stat(abs)
}

// Remove deletes a file, confined to the root and refused under safe mode.
//
// For library paths the PARENT directory is evaluated and confined to the
// content set, then the final component is unlinked without following it: a
// file link is removed itself, never its target (A29, R-9).
func (r *Resolver) Remove(root Root, candidate string) error {
	if r.readOnly {
		return ErrReadOnly
	}
	rm := r.removeFn
	if rm == nil {
		rm = os.Remove
	}
	if root == RootImport {
		abs, err := r.ResolveExisting(root, candidate)
		if err != nil {
			return err
		}
		r.audit("remove", abs)
		return mapRO(rm(abs))
	}
	abs, err := r.Resolve(root, candidate)
	if err != nil {
		return err
	}
	dir := filepath.Dir(abs)
	parent, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !r.Contains(parent) || !r.linksStayInSet(dir) {
		return fmt.Errorf("%w: %s resolves outside the content roots", ErrOutsideRoot, dir)
	}
	target := filepath.Join(parent, filepath.Base(abs))
	if r.ReadOnlyAt(target) {
		return ErrReadOnly
	}
	if fi, lerr := os.Lstat(target); lerr == nil && fi.Mode()&fs.ModeSymlink != 0 {
		// Remove deletes files: a link to a directory is never unlinked here.
		if si, serr := os.Stat(target); serr == nil && si.IsDir() {
			return fmt.Errorf("%w: %s is a directory link, not a file", ErrOutsideRoot, target)
		}
		if real, eerr := filepath.EvalSymlinks(target); eerr == nil && r.Contains(real) && r.ReadOnlyAt(real) {
			return ErrReadOnly
		}
	}
	r.audit("remove", target)
	return mapRO(rm(target))
}

// mapRO maps EROFS/EACCES to ErrReadOnly; other errors pass through.
func mapRO(err error) error {
	if errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EACCES) {
		return fmt.Errorf("%w: %v", ErrReadOnly, err)
	}
	return err
}

// WriteFileAtomic writes data to candidate via a temporary file in the same
// directory followed by an atomic rename.
//
// REQUIRED by input.md §4 (FILE FORMATS): every write to a user's file goes to
// a temporary file and is then atomically renamed into place. Never mutate a
// book file in place — a crash mid-write would destroy an irreplaceable file.
func (r *Resolver) WriteFileAtomic(root Root, candidate string, data []byte, perm fs.FileMode) (err error) {
	if r.readOnly {
		return ErrReadOnly
	}

	abs, err := r.Resolve(root, candidate)
	if err != nil {
		return err
	}

	if root != RootImport && r.ReadOnlyAt(abs) {
		return ErrReadOnly
	}

	dir := filepath.Dir(abs)
	r.audit("createtemp", dir)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(abs)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()

	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		return err
	}
	// fsync before rename: rename is atomic with respect to the directory
	// entry, but without the sync the file's contents may not have reached
	// disk when the rename lands.
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Chmod(perm); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	r.audit("rename", abs)
	return os.Rename(tmpName, abs)
}

// isWithin reports whether abs is base or lives beneath it.
//
// Comparing cleaned paths with a trailing separator avoids the prefix
// collision where "/library-backup" would otherwise count as inside
// "/library".
func isWithin(base, abs string) bool {
	if abs == base {
		return true
	}
	if !strings.HasSuffix(base, string(os.PathSeparator)) {
		base += string(os.PathSeparator)
	}
	return strings.HasPrefix(abs, base)
}
