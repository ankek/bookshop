package scanner

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ChangeKind classifies one filesystem change handed to ReconcileChanges.
type ChangeKind int

const (
	// ChangeCreated and ChangeModified both mean "this path should be
	// present": new file -> attach to its book or create one; known file that
	// was flagged missing -> present again, restoring a hidden book.
	ChangeCreated ChangeKind = iota + 1
	ChangeModified
	// ChangeDeleted means the path is gone: flag the file missing and hide
	// its book once no file remains.
	ChangeDeleted
	// ChangeRenamed is delete(OldSubPath) + create(SubPath).
	ChangeRenamed
)

// FileChange is one change in a watcher change set. SubPaths are in the
// book_files.file_sub_path form (relative to the library content root).
//
// watcher.Change maps 1:1: Kind by name (Created/Modified/Deleted/Renamed),
// Path -> SubPath, OldPath -> OldSubPath.
type FileChange struct {
	Kind       ChangeKind
	SubPath    string
	OldSubPath string
}

// ReconcileChanges applies a debounced change set to the index through the
// same implementation a full Scan uses (attach-to-existing, restore-by-id,
// missing-flag, hide, and the T027 events).
//
// Disk is the source of truth for each path, not the change kind: a created
// or modified path that no longer exists is treated as deleted, and a deleted
// path that exists again is left alone, so stale or reordered events cannot
// destroy data. Paths that are not allowed book files are ignored. It does
// not apply the mass-disappearance guard (the watcher Guard does, before
// calling this) but it does refuse when a library path is unreachable.
func (s *Scanner) ReconcileChanges(ctx context.Context, lib *domain.Library, changes []FileChange) (Result, error) {
	var result Result
	if len(changes) == 0 {
		return result, nil
	}

	ctx, release := s.withSession(ctx)
	defer release()

	paths := make([]string, 0, len(lib.Paths))
	for _, p := range lib.Paths {
		paths = append(paths, p.Path)
	}
	if !PathsReachable(s.Paths, paths) {
		slog.ErrorContext(ctx, "refusing to reconcile changes: a library path is unreachable",
			"libraryId", lib.ID)
		return result, ErrLibraryUnreachable
	}

	existing, err := s.Books.ExistingFiles(ctx, lib.ID)
	if err != nil {
		return result, err
	}

	// Normalize to a set of candidate paths (renames split in two).
	candidates := map[string]struct{}{}
	for _, c := range changes {
		if c.SubPath != "" {
			candidates[c.SubPath] = struct{}{}
		}
		if c.Kind == ChangeRenamed && c.OldSubPath != "" {
			candidates[c.OldSubPath] = struct{}{}
		}
	}

	allowed := allowedSet(lib.AllowedFormats)

	// Zips (scan-and-watch contract, watcher half). A watched rename of a
	// known archive re-keys its rows through MoveArchive BEFORE anything is
	// grouped, so file ids and book ids survive; the rows are reloaded so the
	// rest of the pass sees them under the new path.
	archivesOn := s.archivesEnabled(lib)
	var archiveRows map[string]domain.Archive
	if archivesOn {
		if archiveRows, err = s.Archives.ArchivesFor(ctx, lib.ID); err != nil {
			return result, err
		}
		bySub := entriesBySub(existing)
		movedAny := false
		for _, c := range changes {
			if c.Kind != ChangeRenamed || c.SubPath == "" || c.OldSubPath == "" || c.SubPath == c.OldSubPath {
				continue
			}
			if s.archiveMove(ctx, lib, c, archiveRows, bySub) {
				movedAny = true
			}
		}
		if movedAny {
			if existing, err = s.Books.ExistingFiles(ctx, lib.ID); err != nil {
				return result, err
			}
			if archiveRows, err = s.Archives.ArchivesFor(ctx, lib.ID); err != nil {
				return result, err
			}
		}
	}
	bySub := entriesBySub(existing)

	// Renames carry book identity: when the old path is a known row and the
	// new path exists (and is not already a row), the row is moved in place so
	// book id, read status and edits survive. The moved file stays on its
	// original book, whatever directory it landed in, so it is not regrouped.
	// A full Scan has no rename information, so there a rename is
	// delete(old)+create(new); that is acceptable and not handled here.
	var moves []fileMove
	moved := map[domain.FileKey]struct{}{} // old and new paths handled as moves
	for _, c := range changes {
		if c.Kind != ChangeRenamed || c.SubPath == "" || c.OldSubPath == "" || c.SubPath == c.OldSubPath {
			continue
		}
		old, known := existing[domain.FileKey{SubPath: c.OldSubPath}]
		if !known {
			continue // unknown old path: falls back to create(SubPath)
		}
		if _, newKnown := existing[domain.FileKey{SubPath: c.SubPath}]; newKnown {
			continue // already a row: old is deleted below, new is a no-op
		}
		if _, dup := moved[domain.FileKey{SubPath: c.OldSubPath}]; dup {
			continue
		}
		ff, present, err := s.statBook(c.SubPath)
		if err != nil || !present || !allowed[ff.FileType] {
			continue // new path gone: plain delete(old)
		}
		// Old must really be gone. A case-only rename on a case-insensitive
		// filesystem makes the old spelling "exist", so it is exempt.
		if !strings.EqualFold(c.OldSubPath, c.SubPath) {
			if _, oldPresent, err := s.statBook(c.OldSubPath); err != nil || oldPresent {
				continue
			}
		}
		moves = append(moves, fileMove{old: old, to: ff})
		moved[domain.FileKey{SubPath: c.OldSubPath}] = struct{}{}
		moved[domain.FileKey{SubPath: c.SubPath}] = struct{}{}
	}

	changedPresent := map[domain.FileKey]FoundFile{}
	var gone []int64
	var zipCandidates []ArchiveCandidate
	var goneZips []string
	for sub := range candidates {
		key := domain.FileKey{SubPath: sub}
		if _, ok := moved[key]; ok {
			continue
		}
		if archivesOn && format.IsArchiveContainer(sub) {
			if _, loose := format.TypeForPath(sub); !loose {
				c, present, err := s.statArchive(sub)
				switch {
				case err != nil:
					slog.WarnContext(ctx, "skipping change: cannot stat", "path", sub, "error", err)
				case present:
					zipCandidates = append(zipCandidates, c)
				default:
					// A gone zip contributes every present entry row.
					for _, k := range bySub[sub] {
						if e := existing[k]; !e.Missing {
							gone = append(gone, e.FileID)
						}
					}
					goneZips = append(goneZips, sub)
				}
				continue
			}
		}
		ff, present, err := s.statBook(sub)
		if err != nil {
			// Cannot tell: change nothing for this path.
			slog.WarnContext(ctx, "skipping change: cannot stat", "path", sub, "error", err)
			continue
		}
		if present {
			if allowed[ff.FileType] {
				changedPresent[key] = ff
			}
			continue
		}
		if e, ok := existing[key]; ok && !e.Missing {
			gone = append(gone, e.FileID)
		}
	}
	// Present zips: a single-zip expansion (fast path included) emits the
	// entries; entry rows the zip no longer holds go missing. An unreadable
	// zip preserves everything it had.
	var ax archiveExpansion
	if len(zipCandidates) > 0 {
		if ax, err = s.expandArchives(ctx, lib, zipCandidates, archiveRows, existing); err != nil {
			return result, err
		}
		emitted := map[domain.FileKey]struct{}{}
		for _, f := range ax.found {
			if allowed[f.FileType] {
				changedPresent[f.Key()] = f
				emitted[f.Key()] = struct{}{}
			}
		}
		for _, c := range zipCandidates {
			for _, k := range bySub[c.SubPath] {
				e := existing[k]
				if e.Missing {
					continue
				}
				if _, ok := emitted[k]; ok {
					continue
				}
				if _, ok := ax.preserved[k]; ok {
					continue
				}
				gone = append(gone, e.FileID)
			}
		}
	}
	result.FilesFound = int64(len(changedPresent) + len(moves))

	// A new file must join the book its siblings already belong to, so the
	// group is built from the changed files plus the known present files in
	// the same directories; only groups holding a changed file are applied.
	dirs := map[string]struct{}{}
	for _, ff := range changedPresent {
		dirs[ff.Dir()] = struct{}{}
	}
	pool := make([]FoundFile, 0, len(changedPresent))
	for _, ff := range changedPresent {
		pool = append(pool, ff)
	}
	goneSet := map[int64]struct{}{}
	for _, id := range gone {
		goneSet[id] = struct{}{}
	}
	for key, e := range existing {
		// Entry rows of a changed zip arrive through expandArchives above;
		// they are never regrouped from the siblings pool.
		if key.Entry != "" {
			continue
		}
		sub := key.SubPath
		if _, ok := changedPresent[key]; ok || e.Missing {
			continue
		}
		if _, ok := moved[key]; ok {
			continue
		}
		if _, ok := goneSet[e.FileID]; ok {
			continue
		}
		if _, ok := dirs[filepath.Dir(sub)]; !ok {
			continue
		}
		ft, ok := format.TypeForPath(sub)
		if !ok {
			continue
		}
		pool = append(pool, FoundFile{SubPath: sub, FileName: filepath.Base(sub), FileType: ft, Size: e.Size, ModUnix: e.ModUnix})
	}

	var groups []Group
	for _, g := range GroupFiles(pool, lib.OrganizationMode) {
		for _, f := range g.Files {
			if _, ok := changedPresent[f.Key()]; ok {
				groups = append(groups, g)
				break
			}
		}
	}

	result, err = s.apply(ctx, lib, groups, moves, existing, gone, int64(len(pool)), nil, result)
	if err != nil {
		return result, err
	}
	if archivesOn {
		for _, a := range ax.upserts {
			if err := s.Archives.UpsertArchive(ctx, a); err != nil {
				return result, err
			}
		}
		if len(goneZips) > 0 {
			sort.Strings(goneZips)
			if err := s.Archives.DeleteArchives(ctx, lib.ID, goneZips); err != nil {
				return result, err
			}
		}
	}
	return result, nil
}

// entriesBySub indexes the entry rows of every zip by zip sub-path, plus the
// loose CBX row of a COMIC zip (Entry "" at a .zip path), so a gone or
// changed zip accounts for it too.
func entriesBySub(existing map[domain.FileKey]postgres.ExistingFile) map[string][]domain.FileKey {
	out := map[string][]domain.FileKey{}
	for k := range existing {
		if k.Entry != "" || format.IsArchiveContainer(k.SubPath) {
			out[k.SubPath] = append(out[k.SubPath], k)
		}
	}
	return out
}

// archiveMove re-keys a known archive for a watched rename. It reports whether
// the rows moved. Anything that is not a clean move (unknown old path, new
// path already known, new zip absent, old zip still present, a collision)
// returns false and falls back to delete(old) + create(new).
func (s *Scanner) archiveMove(
	ctx context.Context,
	lib *domain.Library,
	c FileChange,
	archiveRows map[string]domain.Archive,
	bySub map[string][]domain.FileKey,
) bool {
	if !format.IsArchiveContainer(c.OldSubPath) || !format.IsArchiveContainer(c.SubPath) {
		return false
	}
	_, oldRow := archiveRows[c.OldSubPath]
	if !oldRow && len(bySub[c.OldSubPath]) == 0 {
		return false
	}
	if _, taken := archiveRows[c.SubPath]; taken || len(bySub[c.SubPath]) > 0 {
		return false
	}
	if _, present, err := s.statArchive(c.SubPath); err != nil || !present {
		return false
	}
	if !strings.EqualFold(c.OldSubPath, c.SubPath) {
		if _, present, err := s.statArchive(c.OldSubPath); err != nil || present {
			return false
		}
	}
	if err := s.Archives.MoveArchive(ctx, lib.ID, c.OldSubPath, c.SubPath); err != nil {
		slog.WarnContext(ctx, "archive move refused; treating as delete and create",
			"from", c.OldSubPath, "to", c.SubPath, "error", err)
		return false
	}
	return true
}

// statArchive stats one library sub-path as a zip candidate. present is false
// for a missing file, a directory or a hidden file.
func (s *Scanner) statArchive(sub string) (ArchiveCandidate, bool, error) {
	name := filepath.Base(sub)
	if strings.HasPrefix(name, ".") || !format.IsArchiveContainer(sub) {
		return ArchiveCandidate{}, false, nil
	}
	info, err := s.Paths.Stat(pathx.RootLibrary, sub)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ArchiveCandidate{}, false, nil
		}
		return ArchiveCandidate{}, false, err
	}
	if info.IsDir() {
		return ArchiveCandidate{}, false, nil
	}
	return ArchiveCandidate{SubPath: sub, Name: name, Size: info.Size(), ModUnix: info.ModTime().Unix()}, true, nil
}

// statBook stats one library sub-path. present is false for a missing file,
// a directory, a hidden file or a non-book extension.
func (s *Scanner) statBook(sub string) (FoundFile, bool, error) {
	name := filepath.Base(sub)
	if strings.HasPrefix(name, ".") {
		return FoundFile{}, false, nil
	}
	ft, ok := format.TypeForPath(sub)
	if !ok {
		return FoundFile{}, false, nil
	}
	info, err := s.Paths.Stat(pathx.RootLibrary, sub)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return FoundFile{}, false, nil
		}
		return FoundFile{}, false, err
	}
	if info.IsDir() {
		return FoundFile{}, false, nil
	}
	return FoundFile{
		SubPath: sub, FileName: name, FileType: ft,
		Size: info.Size(), ModUnix: info.ModTime().Unix(),
	}, true, nil
}

// apply is the single reconcile implementation behind Scan and
// ReconcileChanges: it applies groups of present files (attach to an existing
// book, restore by id, create), clears missing flags, restores books, then
// flags goneFileIDs missing and hides the books left empty. Events fire here,
// once per affected book.
func (s *Scanner) apply(
	ctx context.Context,
	lib *domain.Library,
	groups []Group,
	moves []fileMove,
	existing map[domain.FileKey]postgres.ExistingFile,
	goneFileIDs []int64,
	total int64,
	progress Progress,
	result Result,
) (Result, error) {
	var processedFiles int64
	var restore, reappeared, updated []int64

	// Moves first: identity carry-over for renamed files.
	for _, m := range moves {
		if err := s.Books.MoveFile(ctx, m.old.FileID, toNewFile(m.to)); err != nil {
			slog.WarnContext(ctx, "skipping move", "from", m.old.SubPath, "to", m.to.SubPath, "error", err)
			continue
		}
		result.FilesMoved++
		if m.old.Deleted {
			restore = append(restore, m.old.BookID)
		} else {
			updated = append(updated, m.old.BookID)
		}
	}

	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			// A cancelled run leaves consistent state: every group already
			// processed was committed in its own transaction.
			return result, err
		}

		if progress != nil {
			progress(processedFiles, total, g.Files[0].Display())
		}

		if err := s.reconcileGroup(ctx, lib, g, existing, &result, &restore, &reappeared, &updated); err != nil {
			// One unreadable book must not abandon the rest of the library.
			slog.WarnContext(ctx, "skipping book", "key", g.Key, "error", err)
		}
		processedFiles += int64(len(g.Files))
	}

	if progress != nil {
		progress(total, total, "")
	}

	// Clear the missing flag before restoring the books, so a book is never
	// visible with every one of its files still marked absent.
	if err := s.Books.MarkFilesPresent(ctx, reappeared); err != nil {
		return result, err
	}

	n, err := s.Books.RestoreBooks(ctx, restore)
	if err != nil {
		return result, err
	}
	result.BooksRestored = n
	if n > 0 && s.Events != nil {
		s.Events.BooksAdded(ctx, lib.ID, uniqueIDs(restore)...)
	}

	// One update per affected book, after the writes committed; restored
	// books were announced as adds above.
	if s.Events != nil && len(updated) > 0 {
		restoredSet := map[int64]struct{}{}
		for _, id := range restore {
			restoredSet[id] = struct{}{}
		}
		var ups []int64
		for _, id := range uniqueIDs(updated) {
			if _, r := restoredSet[id]; !r {
				ups = append(ups, id)
			}
		}
		if len(ups) > 0 {
			s.Events.BooksUpdated(ctx, lib.ID, ups...)
		}
	}

	if err := s.removeVanished(ctx, lib.ID, goneFileIDs, &result); err != nil {
		return result, err
	}
	return result, nil
}

// fileMove is a rename carried out in place on an existing file row.
type fileMove struct {
	old postgres.ExistingFile
	to  FoundFile
}
