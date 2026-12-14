package fswalk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// DefaultMaxDepth is the directory depth cap when Options.MaxDepth is 0.
const DefaultMaxDepth = 64

// Options tunes a walk.
type Options struct {
	ScanArchives bool // yield .zip files as archive candidates
	MaxDepth     int  // 0 means DefaultMaxDepth
	// DirSlash orders directory-like entries as name+"/" (the poll snapshot
	// key rule) instead of by plain name. A link to a directory counts as a
	// directory.
	DirSlash bool
	// OnEntry receives each book entry in global byte order of the logical
	// path (with DirSlash: of the name+"/" keyed path); an error aborts the
	// walk and is returned.
	OnEntry func(Entry) error
	// KnownDirs reports whether a logical path is a directory with children
	// already known to the caller; nil means false.
	KnownDirs func(logical string) bool
	Logger    *slog.Logger
}

type devIno struct {
	dev, ino uint64
	path     string // set only when identity is unavailable
}

type walker struct {
	ctx      context.Context
	r        *pathx.Resolver
	o        Options
	log      *slog.Logger
	maxDepth int
	col      collector
	unreach  []string
	seen     map[devIno]string
	warned   map[string]struct{}
}

// Walk enumerates book files under libraryLogical, following symlinks that
// stay inside the resolver's content roots.
func Walk(ctx context.Context, r *pathx.Resolver, libraryLogical string, o Options) (Result, error) {
	w := &walker{
		ctx: ctx, r: r, o: o, log: o.Logger, maxDepth: o.MaxDepth,
		seen: map[devIno]string{}, warned: map[string]struct{}{},
	}
	if w.log == nil {
		w.log = slog.Default()
	}
	if w.maxDepth <= 0 {
		w.maxDepth = DefaultMaxDepth
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	real, err := r.Real(libraryLogical)
	if err != nil {
		return Result{}, err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return Result{}, fmt.Errorf("fswalk: stat library %q: %w", libraryLogical, err)
	}
	logical := filepath.ToSlash(filepath.Clean(libraryLogical))
	err = w.dir(real, logical, 0, []fs.FileInfo{fi}, true)
	res := Result{Stats: w.col.snapshot(), Unreachable: w.unreach}
	if err != nil {
		return res, err
	}
	return res, nil
}

type kind int

const (
	kindSkip kind = iota
	kindDir
	kindFile
)

type item struct {
	name, logical, real string
	info                fs.FileInfo
	isLink              bool
	kind                kind
	key                 string
}

func child(dirLogical, name string) string {
	if dirLogical == "." || dirLogical == "" {
		return name
	}
	return dirLogical + "/" + name
}

func isBookName(name string, archives bool) bool {
	if _, ok := format.TypeForPath(name); ok {
		return true
	}
	return archives && format.IsArchiveContainer(name)
}

func same(a, b fs.FileInfo) bool {
	da, ia, ok1 := identity(a)
	db, ib, ok2 := identity(b)
	if ok1 && ok2 {
		return da == db && ia == ib
	}
	return os.SameFile(a, b)
}

func keyOf(fi fs.FileInfo, real string) devIno {
	if d, i, ok := identity(fi); ok {
		return devIno{dev: d, ino: i}
	}
	return devIno{path: real}
}

func (w *walker) dir(dirReal, dirLogical string, depth int, ancestors []fs.FileInfo, isRoot bool) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	des, err := os.ReadDir(dirReal)
	if err != nil {
		if isRoot {
			return fmt.Errorf("fswalk: read library %q: %w", dirLogical, err)
		}
		w.log.Warn("fswalk: directory unreadable", "path", dirLogical, "error", err)
		w.unreach = append(w.unreach, dirLogical)
		return nil
	}

	items := make([]item, 0, len(des))
	for _, de := range des {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if err := w.ctx.Err(); err != nil {
			return err
		}
		it, ok := w.resolve(dirReal, dirLogical, de)
		if !ok {
			continue
		}
		it.key = name
		if w.o.DirSlash && it.kind == kindDir {
			it.key += "/"
		}
		items = append(items, it)
	}
	if w.o.DirSlash {
		sort.SliceStable(items, func(i, j int) bool { return items[i].key < items[j].key })
	}

	for _, it := range items {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if it.kind == kindDir {
			if err := w.descend(it, depth, ancestors); err != nil {
				return err
			}
			continue
		}
		k := keyOf(it.info, it.real)
		if first, dup := w.seen[k]; dup {
			w.log.Debug("SYMLINK_DUPLICATE", "path", it.logical, "first", first)
			continue
		}
		w.seen[k] = it.logical
		if w.o.OnEntry != nil {
			e := Entry{Logical: it.logical, Real: it.real, Info: it.info, IsLink: it.isLink, Name: it.name}
			if err := w.o.OnEntry(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// resolve classifies one directory entry. ok is false when the entry is not
// walkable (special file, vanished, problem link already recorded).
func (w *walker) resolve(dirReal, dirLogical string, de fs.DirEntry) (item, bool) {
	name := de.Name()
	logical := child(dirLogical, name)
	abs := filepath.Join(dirReal, name)
	it := item{name: name, logical: logical, real: abs}

	if de.Type()&fs.ModeSymlink == 0 {
		info, err := de.Info()
		if err != nil {
			return it, false // vanished between listing and stat
		}
		switch {
		case info.IsDir():
			it.kind, it.info = kindDir, info
			return it, true
		case info.Mode().IsRegular() && isBookName(name, w.o.ScanArchives):
			it.kind, it.info = kindFile, info
			return it, true
		}
		return it, false
	}

	it.isLink = true
	real, err := w.r.ResolveExisting(pathx.RootLibrary, abs)
	if err != nil {
		if errors.Is(err, pathx.ErrOutsideRoot) {
			if st, serr := os.Stat(abs); serr == nil && !st.IsDir() && !isBookName(name, w.o.ScanArchives) {
				return it, false // a non-book file link: not our business
			}
			w.col.record(logical, ReasonEscape)
			if _, dup := w.warned[logical]; !dup {
				w.warned[logical] = struct{}{}
				w.log.Warn("SYMLINK_ESCAPE: link leaves the content roots; not followed", "path", logical)
			}
		} else {
			w.col.record(logical, ReasonDangling)
		}
		if w.o.KnownDirs != nil && w.o.KnownDirs(logical) {
			w.unreach = append(w.unreach, logical)
		}
		return it, false
	}
	info, err := os.Stat(real)
	if err != nil {
		w.col.record(logical, ReasonDangling)
		if w.o.KnownDirs != nil && w.o.KnownDirs(logical) {
			w.unreach = append(w.unreach, logical)
		}
		return it, false
	}
	switch {
	case info.IsDir():
		w.col.stats.Followed++
		it.kind, it.real, it.info = kindDir, real, info
		return it, true
	case info.Mode().IsRegular() && isBookName(name, w.o.ScanArchives):
		w.col.stats.Followed++
		it.kind, it.real, it.info = kindFile, real, info
		return it, true
	}
	return it, false
}

func (w *walker) descend(it item, depth int, ancestors []fs.FileInfo) error {
	for _, a := range ancestors {
		if same(a, it.info) {
			w.col.record(it.logical, ReasonLoop)
			return nil
		}
	}
	if depth+1 > w.maxDepth {
		w.col.record(it.logical, ReasonDepthLimit)
		return nil
	}
	next := make([]fs.FileInfo, len(ancestors)+1)
	copy(next, ancestors)
	next[len(ancestors)] = it.info
	return w.dir(it.real, it.logical, depth+1, next, false)
}
