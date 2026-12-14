package scanner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/fswalk"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ErrLibraryUnreachable is the unmounted-NAS guard.
//
// If a scan enumerates zero files in a library that currently holds books, it
// aborts and changes nothing. This is the single most important safety
// property in M1: the alternative is destroying a user's entire library
// because a disk was not mounted (reverse-engineering.md §6.1, §19;
// input.md §2B).
var ErrLibraryUnreachable = errors.New("library path not accessible")

// BookRepo is the storage the scanner writes through.
type BookRepo interface {
	ExistingFiles(ctx context.Context, libraryID int64) (map[domain.FileKey]postgres.ExistingFile, error)
	InsertBook(ctx context.Context, b postgres.NewBook) (int64, error)
	AttachFile(ctx context.Context, bookID int64, f postgres.NewFile) error
	SoftDeleteBooks(ctx context.Context, bookIDs []int64) (int64, []postgres.Promotion, error)
	UpsertCover(ctx context.Context, bookID int64, hash string, width, height int32) error
	RestoreBooks(ctx context.Context, bookIDs []int64) (int64, error)
	MarkFilesMissing(ctx context.Context, fileIDs []int64) error
	MarkFilesPresent(ctx context.Context, fileIDs []int64) error
	MoveFile(ctx context.Context, fileID int64, f postgres.NewFile) error
	BooksWithoutFiles(ctx context.Context, libraryID int64) ([]int64, error)
	RefreshCover(ctx context.Context, bookID int64, put func() (postgres.CoverImage, bool)) (changed bool, err error)
	RefreshFile(ctx context.Context, fileID int64, size int64, modifiedAt time.Time, drm bool, hash string) (drmChanged bool, err error)
	RefreshBookMetadata(ctx context.Context, bookID int64, m domain.BookMetadata, authors, categories []string) (changed bool, err error)
}

// CoverWriter stores an extracted cover image on disk.
type CoverWriter interface {
	Put(bookID int64, data []byte) (cover.Info, error)
}

// Progress reports scan progress to a task.
type Progress func(processed, total int64, currentFile string)

// Scanner walks a library and reconciles it against the database.
type Scanner struct {
	Paths      *pathx.Resolver
	Books      BookRepo
	Extractors *format.Registry
	// Covers is optional. When nil the scan records books without cover art
	// rather than failing, which is what the scanner's own tests rely on.
	Covers CoverWriter
	// Events is optional. When set, committed book changes are announced to
	// connected clients (book-add, book-update, books-remove).
	Events Events
	// Audit is optional. When set, every keeper promotion caused by a book the
	// scan soft-deleted is appended as a system-actor audit row (FR-028).
	Audit audit.Store
	// Health is optional. When set, the library-health frame is refreshed after
	// a promotion (FR-037).
	Health HealthEvents
	// LinkHealth is optional. When set, a successful full scan stores its
	// symlink Stats here (A34); a refused or failed scan leaves it untouched.
	// (Named LinkHealth because Health is the library-health event sink.)
	LinkHealth *fswalk.HealthStore
	// ExtractTimeout bounds each extractor call (default 30s).
	ExtractTimeout time.Duration
	// MaxExtractSize skips extraction for files larger than this many bytes
	// (default 512 MiB).
	MaxExtractSize int64
	// Archives is the library_archives store. Unused until the archive scan
	// lands; nil for loose-only scanners.
	Archives ArchiveRepo
	// Opener opens zip entries for extraction (runExtractor) under the scan's session.
	Opener *archive.Opener
	// TempDir is DATA_DIR/tmp, where the Opener spills inflated entries.
	TempDir string

	// indexReads counts central-directory reads (see IndexReads).
	indexReads atomic.Int64
}

// Result summarizes what a scan changed.
type Result struct {
	FilesFound    int64
	BooksCreated  int64
	FilesAttached int64
	BooksRestored int64
	BooksRemoved  int64
	FilesRemoved  int64
	// FilesMoved counts renames applied in place (ReconcileChanges only).
	FilesMoved   int64
	CoversStored int64

	// Stats are the symlink counters of the scan's walk (FR-020); zero until
	// the follow-walker lands.
	Stats fswalk.Stats
	// Unreachable are logical directory prefixes the walk could not list or
	// follow; known files under them are never treated as gone (A35).
	Unreachable []string
}

// Scan reconciles a library with what is on disk.
//
// Reconciliation, not rebuild: unchanged books are untouched, new files next
// to an existing book are attached to it, genuinely new books are created, and
// books whose files no longer exist are hidden and retained (input.md §2B).
func (s *Scanner) Scan(ctx context.Context, lib *domain.Library, progress Progress) (Result, error) {
	var result Result

	// R-3: one scan-scoped session, so each zip's central directory is parsed
	// once however many of its entries are extracted.
	ctx, release := s.withSession(ctx)
	defer release()

	paths := make([]string, 0, len(lib.Paths))
	for _, p := range lib.Paths {
		paths = append(paths, p.Path)
	}

	existing, err := s.Books.ExistingFiles(ctx, lib.ID)
	if err != nil {
		return result, err
	}

	archivesOn := s.archivesEnabled(lib)
	wr, err := walkLibrary(ctx, s.Paths, paths, archivesOn, knownDirSet(existing))
	found, candidates := wr.found, wr.candidates
	if err != nil {
		// A path that cannot even be resolved is the unreachable case, not an
		// empty library.
		return result, fmt.Errorf("%w: %v", ErrLibraryUnreachable, err)
	}

	// Zips: entries join the found files; an unreadable zip's known rows are
	// preserved (not gone) and count as found for the guard (A9).
	var archiveRows map[string]domain.Archive
	if s.Archives != nil {
		if archiveRows, err = s.Archives.ArchivesFor(ctx, lib.ID); err != nil {
			return result, err
		}
	}
	var ax archiveExpansion
	if archivesOn {
		if ax, err = s.expandArchives(ctx, lib, candidates, archiveRows, existing); err != nil {
			return result, err
		}
		found = append(found, ax.found...)
	}
	result.FilesFound = int64(len(found))
	result.Stats = wr.stats
	result.Unreachable = wr.unreachable

	// A35: known files under a directory the walk could not list (an
	// unreachable link or folder) are neither found nor gone. They count as
	// found for the zero-file guard so one broken link cannot trip it.
	underUnreachable := func(sub string) bool { return underPrefix(sub, wr.unreachable) }
	keptUnreachable := 0
	for _, e := range existing {
		if underUnreachable(e.SubPath) {
			keptUnreachable++
		}
	}

	// THE GUARD. Zero files where books already exist means the storage is
	// gone, not that the user deleted everything. Abort before touching a
	// single row.
	//
	// With archives off, rows that live inside or at a zip are expected to
	// vanish (FR-040: the next scan treats them as gone), so they do not count
	// as "books exist": a zip-only library must still be hidden, not refused.
	// With archives on the guard counts every row, so an unmounted zip-only
	// library still trips it.
	known := len(existing)
	if !archivesOn {
		known = countNonArchiveRows(existing)
	}
	if len(found)+len(ax.preserved)+ax.indexed+keptUnreachable == 0 && known > 0 {
		slog.ErrorContext(ctx, "refusing to reconcile: scan found no files where books exist",
			"libraryId", lib.ID, "knownFiles", known)
		return result, ErrLibraryUnreachable
	}

	// Even with files found, every configured path must be reachable: one
	// unmounted path among several would otherwise delete that path's books.
	if !PathsReachable(s.Paths, paths) {
		slog.ErrorContext(ctx, "refusing to reconcile: a library path is unreachable",
			"libraryId", lib.ID)
		return result, ErrLibraryUnreachable
	}

	allowed := allowedSet(lib.AllowedFormats)
	kept := make([]FoundFile, 0, len(found))
	for _, f := range found {
		if allowed[f.FileType] {
			kept = append(kept, f)
		}
	}
	found = kept

	groups := GroupFiles(found, lib.OrganizationMode)

	// Progress is counted in FILES, not in books, because that is the contract
	// the client renders and api-structure.md §7.3 documents: its example pairs
	// total 1502 with §7.2's fileCount 1502, not with bookCount 1284. The unit
	// also has to agree with currentFile, which names a file. Counting groups
	// here made a four-file library report "Scanned 3 files".
	total := int64(len(found))

	onDisk := make(map[domain.FileKey]struct{}, len(found))
	for _, f := range found {
		onDisk[f.Key()] = struct{}{}
	}

	// Everything the index holds as present but the walk did not see is gone.
	var gone []int64
	for key, e := range existing {
		if _, still := onDisk[key]; still || e.Missing {
			continue
		}
		if _, kept := ax.preserved[key]; kept {
			continue
		}
		if underUnreachable(e.SubPath) {
			continue
		}
		gone = append(gone, e.FileID)
	}

	// The same implementation ReconcileChanges uses for watcher change sets.
	result, err = s.apply(ctx, lib, groups, nil, existing, gone, total, progress, result)
	if err != nil {
		return result, err
	}
	if s.Archives != nil {
		if err := s.saveArchives(ctx, lib, archivesOn, archiveRows, candidates, ax); err != nil {
			return result, err
		}
	}
	// A34: only a scan that passed every guard and finished stores its stats.
	if s.LinkHealth != nil {
		s.LinkHealth.Set(lib.ID, wr.stats)
	}
	return result, nil
}

// knownDirSet returns every directory that is an ancestor of a known file.
func knownDirSet(existing map[domain.FileKey]postgres.ExistingFile) func(string) bool {
	dirs := make(map[string]struct{})
	for _, e := range existing {
		p := e.SubPath
		for {
			i := strings.LastIndexByte(p, '/')
			if i < 0 {
				break
			}
			p = p[:i]
			if _, ok := dirs[p]; ok {
				break
			}
			dirs[p] = struct{}{}
		}
	}
	return func(logical string) bool { _, ok := dirs[logical]; return ok }
}

// underPrefix reports whether sub lies inside any of the directory prefixes.
func underPrefix(sub string, prefixes []string) bool {
	for _, p := range prefixes {
		if sub == p || strings.HasPrefix(sub, p+"/") {
			return true
		}
	}
	return false
}

// reconcileGroup handles one book's worth of files.
func (s *Scanner) reconcileGroup(
	ctx context.Context,
	lib *domain.Library,
	g Group,
	existing map[domain.FileKey]postgres.ExistingFile,
	result *Result,
	restore *[]int64,
	reappeared *[]int64,
	updated *[]int64,
) error {
	// Does any file in this group already belong to a book? If so this is not
	// a new book, and the group's other files attach to it.
	var bookID int64
	var restored bool
	for _, f := range g.Files {
		if e, ok := existing[f.Key()]; ok {
			bookID = e.BookID
			if e.Deleted {
				// The file came back. Restore the book with its history rather
				// than creating a duplicate.
				*restore = append(*restore, e.BookID)
				restored = true
			}
			break
		}
	}

	if bookID != 0 {
		attached := false
		refreshed := false
		primary := PrimaryFile(g.Files, lib.FormatPriority)
		for _, f := range g.Files {
			if e, known := existing[f.Key()]; known {
				if e.Missing {
					*reappeared = append(*reappeared, e.FileID)
				}
				// Unchanged files are skipped entirely: no extract, no probe.
				// An archive entry is unchanged when (size, CRC32) match; its
				// mtime is ignored (A14).
				if f.Entry != "" {
					if e.Size == f.Size && e.FileHash == f.Hash {
						continue
					}
				} else if e.Size == f.Size && e.ModUnix == f.ModUnix {
					continue
				}
				diff, err := s.refreshChanged(ctx, lib, g, f, primary, e)
				if err != nil {
					return err
				}
				refreshed = refreshed || diff
				continue
			}
			nf := toNewFile(f)
			nf.DRMProtected = s.probeDRM(ctx, f)
			if err := s.Books.AttachFile(ctx, bookID, nf); err != nil {
				return err
			}
			result.FilesAttached++
			attached = true
		}
		// A restored book is announced as an add once restored; others as an
		// update, emitted once per book by apply. The files are committed.
		if (attached || refreshed) && !restored {
			*updated = append(*updated, bookID)
		}
		return nil
	}

	metadata, authors, categories, primaryDRM := s.extract(ctx, lib, g)
	primary := PrimaryFile(g.Files, lib.FormatPriority)

	files := make([]postgres.NewFile, 0, len(g.Files))
	for _, f := range g.Files {
		nf := toNewFile(f)
		if f.Key() == primary.Key() {
			nf.DRMProtected = primaryDRM
		} else {
			nf.DRMProtected = s.probeDRM(ctx, f)
		}
		files = append(files, nf)
	}

	bookID, err := s.Books.InsertBook(ctx, postgres.NewBook{
		LibraryID:  lib.ID,
		Metadata:   metadata,
		Authors:    authors,
		Categories: categories,
		Files:      files,
	})
	if err != nil {
		return err
	}
	result.BooksCreated++

	// A cover is enrichment, not identity: a book whose cover cannot be read
	// is still a book. Failing the group here would drop it from the library
	// entirely over a malformed thumbnail.
	if s.storeCover(ctx, lib, g, bookID) {
		result.CoversStored++
	}
	// Announced after the cover is stored so the book resource already carries
	// its coverUpdatedAt; no separate cover event is needed for a new book.
	if s.Events != nil {
		s.Events.BooksAdded(ctx, lib.ID, bookID)
	}
	return nil
}

// refreshChanged re-reads one known file whose size or mtime differs from its
// row. The primary file refreshes metadata, DRM and cover; any other file
// refreshes its DRM flag only. The file's stats are stored last, so a database
// error leaves the old stats and the file is retried on the next scan, while
// an extraction failure still advances them (no retry until it changes
// again). It reports whether anything a client can see actually changed.
func (s *Scanner) refreshChanged(
	ctx context.Context,
	lib *domain.Library,
	g Group,
	f FoundFile,
	primary FoundFile,
	e postgres.ExistingFile,
) (bool, error) {
	changed := false
	drm := e.DRMProtected

	if f.Key() == primary.Key() {
		meta, authors, cats, pdrm, outcome := s.extractStrict(ctx, f)
		switch outcome {
		case extractOK:
			drm = pdrm
			md, err := s.Books.RefreshBookMetadata(ctx, e.BookID, meta, authors, cats)
			if err != nil {
				return false, err
			}
			changed = changed || md
			cc, err := s.refreshCover(ctx, e.BookID, f)
			if err != nil {
				return false, err
			}
			changed = changed || cc
		case extractNothing:
			// A14: nothing extractable. Old metadata and cover stay; the DRM
			// value of the empty result is stored.
			drm = pdrm
		case extractFailed:
			// A18: old metadata, cover and DRM flag stay.
		}
	} else {
		drm = s.probeDRM(ctx, f)
	}

	drmChanged, err := s.Books.RefreshFile(ctx, e.FileID, f.Size, time.Unix(f.ModUnix, 0).UTC(), drm, f.Hash)
	if err != nil {
		return false, err
	}
	return changed || drmChanged, nil
}

// refreshCover re-extracts the primary file's cover and stores it only when
// the re-extract rule allows (the cover is not locked and its provenance is
// not PROVIDER or MANUAL; a GENERATED placeholder is replaced, A27) and its
// hash differs from the stored one. No extracted cover keeps the old one. A
// protected cover is never written to the cover store, so the image on disk
// stays the one the database describes.
func (s *Scanner) refreshCover(ctx context.Context, bookID int64, f FoundFile) (bool, error) {
	if s.Covers == nil {
		return false, nil
	}
	img, ok, err := s.safeCover(ctx, f)
	if !ok || err != nil || len(img.Data) == 0 {
		return false, nil
	}
	return s.Books.RefreshCover(ctx, bookID, func() (postgres.CoverImage, bool) {
		info, err := s.Covers.Put(bookID, img.Data)
		if err != nil {
			slog.WarnContext(ctx, "storing cover failed", "bookId", bookID, "error", err)
			return postgres.CoverImage{}, false
		}
		return postgres.CoverImage{Hash: info.Hash, Width: info.Width, Height: info.Height}, true
	})
}

// storeCover extracts and stores the group's cover, reporting whether one was
// written.
func (s *Scanner) storeCover(ctx context.Context, lib *domain.Library, g Group, bookID int64) bool {
	if s.Covers == nil {
		return false
	}

	primary := PrimaryFile(g.Files, lib.FormatPriority)

	img, ok, err := s.safeCover(ctx, primary)
	if !ok || err != nil || len(img.Data) == 0 {
		return false
	}

	info, err := s.Covers.Put(bookID, img.Data)
	if err != nil {
		slog.WarnContext(ctx, "storing cover failed", "bookId", bookID, "error", err)
		return false
	}
	if err := s.Books.UpsertCover(ctx, bookID, info.Hash, info.Width, info.Height); err != nil {
		slog.WarnContext(ctx, "recording cover failed", "bookId", bookID, "error", err)
		return false
	}
	return true
}

// extractOutcome says how a strict extraction ended.
type extractOutcome int

const (
	// extractOK: the extractor returned metadata.
	extractOK extractOutcome = iota
	// extractNothing: no extractor, or ErrNoMetadata (nothing embedded).
	extractNothing
	// extractFailed: a genuine failure (parse error, panic, timeout, size cap).
	extractFailed
)

// extractStrict reads embedded metadata from one file with no filename
// fallback. Failures are logged by the guarded path. DRM is that of the
// result (false for nothing/failed).
func (s *Scanner) extractStrict(ctx context.Context, f FoundFile) (domain.BookMetadata, []string, []string, bool, extractOutcome) {
	var meta domain.BookMetadata
	extracted, ok, err := s.safeExtract(ctx, f)
	if !ok {
		return meta, nil, nil, false, extractNothing
	}
	if err != nil {
		if errors.Is(err, format.ErrNoMetadata) {
			return meta, nil, nil, false, extractNothing
		}
		return meta, nil, nil, false, extractFailed
	}

	meta.Title = extracted.Title
	if meta.Title == "" {
		meta.Title = TitleFromFileName(f.FileName)
	}
	meta.Subtitle = nilIfEmpty(extracted.Subtitle)
	meta.Description = nilIfEmpty(extracted.Description)
	meta.Publisher = nilIfEmpty(extracted.Publisher)
	meta.SeriesName = nilIfEmpty(extracted.SeriesName)
	meta.SeriesNumber = extracted.SeriesNumber
	meta.ISBN10 = nilIfEmpty(extracted.ISBN10)
	meta.ISBN13 = nilIfEmpty(extracted.ISBN13)
	meta.PageCount = extracted.PageCount
	meta.Language = nilIfEmpty(extracted.Language)
	meta.PublishedDate = extracted.PublishedAt
	return meta, extracted.Authors, extracted.Categories, extracted.DRMProtected, extractOK
}

// extract reads embedded metadata from the group's primary file, falling back
// to the filename. It never fails: an extractor error, panic, timeout or an
// over-cap file is logged (WARN) and the filename-derived title is used. The
// last result reports whether the primary file is DRM-protected.
func (s *Scanner) extract(ctx context.Context, lib *domain.Library, g Group) (domain.BookMetadata, []string, []string, bool) {
	primary := PrimaryFile(g.Files, lib.FormatPriority)

	meta, authors, cats, drm, outcome := s.extractStrict(ctx, primary)
	if outcome != extractOK {
		return domain.BookMetadata{Title: TitleFromFileName(primary.FileName)}, nil, nil, false
	}
	return meta, authors, cats, drm
}

// removeVanished flags the given files missing and hides the books left with
// no present file.
func (s *Scanner) removeVanished(
	ctx context.Context,
	libraryID int64,
	goneFileIDs []int64,
	result *Result,
) error {
	if len(goneFileIDs) == 0 {
		return nil
	}

	if err := s.Books.MarkFilesMissing(ctx, goneFileIDs); err != nil {
		return err
	}
	result.FilesRemoved = int64(len(goneFileIDs))

	// A book is hidden only once every one of its files is gone. A book that
	// lost its PDF but kept its EPUB stays visible.
	orphaned, err := s.Books.BooksWithoutFiles(ctx, libraryID)
	if err != nil {
		return err
	}

	n, promotions, err := s.Books.SoftDeleteBooks(ctx, orphaned)
	if err != nil {
		return err
	}
	result.BooksRemoved = n
	if n > 0 && s.Events != nil {
		s.Events.BooksRemoved(ctx, libraryID, orphaned...)
	}
	s.announcePromotions(ctx, libraryID, promotions)
	return nil
}

// announcePromotions runs after the soft delete committed: each keeper handover
// is audited with the system actor, the promoted book is announced as book-add
// (it reappears in lists) and the library-health frame is refreshed. All of it
// is best-effort; the promotion itself already happened in the store.
func (s *Scanner) announcePromotions(ctx context.Context, libraryID int64, promotions []postgres.Promotion) {
	if len(promotions) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	promoted := make([]int64, 0, len(promotions))
	for _, p := range promotions {
		promoted = append(promoted, p.NewKeeper)
		if s.Audit == nil {
			continue
		}
		_, err := s.Audit.Append(ctx, audit.Entry{
			Action:  audit.ActionBookDuplicateKeeperChange,
			Actor:   "system",
			Details: audit.KeeperLostDetails(p.OldKeeper, p.NewKeeper, p.Repointed),
		})
		if err != nil {
			slog.WarnContext(ctx, "audit keeper promotion failed", "old_keeper", p.OldKeeper, "new_keeper", p.NewKeeper, "error", err)
		}
	}
	if s.Events != nil {
		s.Events.BooksAdded(ctx, libraryID, promoted...)
	}
	if s.Health != nil {
		s.Health.LibraryHealthChanged(ctx, libraryID)
	}
}

func uniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

// probeDRM reports whether a single file is DRM-protected. It is used for
// files that are not the group's primary (which is extracted anyway) and for
// files attached to an existing book. Failures count as "no DRM detected".
func (s *Scanner) probeDRM(ctx context.Context, f FoundFile) bool {
	m, ok, err := s.safeExtract(ctx, f)
	return ok && err == nil && m.DRMProtected
}

// toNewFile maps a found file to its row. DRMProtected is set by the caller,
// because it is only known after extraction.
func toNewFile(f FoundFile) postgres.NewFile {
	nf := postgres.NewFile{
		SubPath:    f.SubPath,
		FileName:   f.FileName,
		FileType:   f.FileType,
		SizeBytes:  f.Size,
		ModifiedAt: time.Unix(f.ModUnix, 0).UTC(),
		FileHash:   f.Hash,
	}
	if f.Entry != "" {
		entry := f.Entry
		nf.ArchiveEntry = &entry
	}
	return nf
}

func allowedSet(types []domain.FileType) map[domain.FileType]bool {
	m := make(map[domain.FileType]bool, len(types))
	for _, t := range types {
		m[t] = true
	}
	return m
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// countNonArchiveRows counts the index rows that a scan with archives off
// still expects to find on disk: loose files other than .zip paths. Entry
// rows and loose comic-zip rows (a CBX row at a .zip path) are excluded
// because Walk no longer yields them when scanArchives is off.
func countNonArchiveRows(existing map[domain.FileKey]postgres.ExistingFile) int {
	n := 0
	for key := range existing {
		if key.Entry != "" || strings.EqualFold(path.Ext(key.SubPath), ".zip") {
			continue
		}
		n++
	}
	return n
}
