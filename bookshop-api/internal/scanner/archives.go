package scanner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path"
	"sort"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ArchiveRepo is the library_archives storage the scanner writes through. It
// is declared here so Scanner.Archives has a type; the archive scan (expandArchives)
// that uses it is below.
type ArchiveRepo interface {
	ArchivesFor(ctx context.Context, libraryID int64) (map[string]domain.Archive, error)
	UpsertArchive(ctx context.Context, a domain.Archive) error
	DeleteArchives(ctx context.Context, libraryID int64, subPaths []string) error
	MoveArchive(ctx context.Context, libraryID int64, oldSubPath, newSubPath string) error
}

// ArchiveCandidate is a .zip found by Walk when the library scans archives.
type ArchiveCandidate struct {
	// SubPath is relative to the content root.
	SubPath string
	Name    string
	Size    int64
	ModUnix int64
}

// archiveExpansion is what expandArchives hands back to Scan.
type archiveExpansion struct {
	// found are the entry FoundFiles of every readable Container zip.
	found []FoundFile
	// preserved are the present keys of unreadable zips: not gone, and
	// counted as found by the zero-file guard (A9).
	preserved map[domain.FileKey]struct{}
	// indexed counts zips read successfully this scan (kind COMIC, CONTAINER
	// or EMPTY): proof the library is reachable even when none of them emits a
	// row, e.g. CBX was just removed from allowedFormats (A2).
	indexed int
	// upserts are the archive rows to write after apply commits.
	upserts []domain.Archive
}

// archivesEnabled reports whether this scan expands zips: the library opted
// in and the scanner is wired for it.
func (s *Scanner) archivesEnabled(lib *domain.Library) bool {
	return lib.ScanArchives && s.Opener != nil && s.Archives != nil
}

// expandArchives reads each candidate's central directory (scan-and-watch
// contract steps 2-5, Container and Empty kinds): entries become FoundFiles,
// an unreadable zip preserves its known rows and gets an UNREADABLE row.
// Nothing is written here; the caller upserts the rows after apply.
//
// The index is read under guarded() (deadline and recover). A cancelled ctx
// aborts the expansion and is returned, never recorded as an unreadable zip.
func (s *Scanner) expandArchives(
	ctx context.Context,
	lib *domain.Library,
	candidates []ArchiveCandidate,
	archiveRows map[string]domain.Archive,
	existing map[domain.FileKey]postgres.ExistingFile,
) (archiveExpansion, error) {
	out := archiveExpansion{preserved: map[domain.FileKey]struct{}{}}
	sorted := append([]ArchiveCandidate(nil), candidates...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].SubPath < sorted[j].SubPath })

	signature := archive.IndexSignature(lib.AllowedFormats)
	allowed := allowedSet(lib.AllowedFormats)
	zipSubs := make(map[string]struct{}, len(sorted))
	for _, c := range sorted {
		zipSubs[c.SubPath] = struct{}{}
	}
	// Known present keys per zip (a bySub index): the preserved set of an
	// unreadable one and the rows the fast path re-emits.
	known := map[string][]domain.FileKey{}
	// The loose CBX row of a COMIC zip (Entry "", SubPath the zip), kept apart:
	// it is re-emitted and preserved like the entry rows but is not an entry.
	looseKnown := map[string]postgres.ExistingFile{}
	for key, e := range existing {
		if _, isZip := zipSubs[key.SubPath]; !isZip || e.Missing {
			continue
		}
		if key.Entry != "" {
			known[key.SubPath] = append(known[key.SubPath], key)
		} else {
			looseKnown[key.SubPath] = e
		}
	}

	for _, c := range sorted {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		row := domain.Archive{
			LibraryID:      lib.ID,
			SubPath:        c.SubPath,
			SizeBytes:      c.Size,
			ModifiedAt:     time.Unix(c.ModUnix, 0).UTC(),
			IndexSignature: signature,
			LastScannedAt:  time.Now().UTC(),
		}

		// Fast path (FR-012, A29, NFR-008): same size, mtime second and index
		// signature as the stored OK row means nothing can have changed. The
		// known rows are re-emitted, nothing is opened and nothing written.
		// An UNREADABLE row never takes it (A42).
		if prev, ok := archiveRows[c.SubPath]; ok && prev.Status == domain.ArchiveStatusOK &&
			prev.SizeBytes == c.Size && prev.ModifiedAt.Unix() == c.ModUnix &&
			prev.IndexSignature == signature && fastPathHolds(prev, looseKnown, c.SubPath) {
			if prev.Kind == domain.ArchiveKindComic {
				// A COMIC zip is one loose CBX row: re-emit it from existing
				// (zip stat values), no entry rows (A8, A26).
				e := looseKnown[c.SubPath]
				out.found = append(out.found, comicFile(c, e.FileHash))
				continue
			}
			keys := known[c.SubPath]
			sort.Slice(keys, func(i, j int) bool { return keys[i].Entry < keys[j].Entry })
			for _, k := range keys {
				e := existing[k]
				ft, ok := format.TypeForPath(k.Entry)
				if !ok {
					continue
				}
				out.found = append(out.found, FoundFile{
					SubPath: c.SubPath, FileName: path.Base(k.Entry), FileType: ft,
					Size: e.Size, ModUnix: e.ModUnix, Entry: k.Entry, Hash: e.FileHash,
					ArchiveSize: c.Size, ArchiveModUnix: c.ModUnix,
				})
			}
			continue
		}

		ix, err := s.readIndex(ctx, c)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return out, cerr
			}
			code := archiveErrorCode(err)
			slog.WarnContext(ctx, "archive unreadable; keeping its known entries",
				"path", c.SubPath, "code", string(code), "error", err.Error())
			for _, k := range known[c.SubPath] {
				out.preserved[k] = struct{}{}
			}
			if _, ok := looseKnown[c.SubPath]; ok {
				out.preserved[domain.FileKey{SubPath: c.SubPath}] = struct{}{}
			}
			// A28/A42: the last known kind and counts survive.
			row.Kind, row.Status, row.ErrorCode = domain.ArchiveKindContainer, domain.ArchiveStatusUnreadable, &code
			if prev, ok := archiveRows[c.SubPath]; ok {
				row.Kind = prev.Kind
				row.EntryCount, row.SkippedCount, row.EncryptedCount = prev.EntryCount, prev.SkippedCount, prev.EncryptedCount
			}
			out.upserts = append(out.upserts, row)
			continue
		}

		out.indexed++
		row.Status = domain.ArchiveStatusOK
		row.Kind = domain.ArchiveKindContainer // EMPTY is stored as CONTAINER with no entries (A28)
		row.EncryptedCount = ix.Encrypted
		for reason, n := range ix.Skipped {
			row.SkippedCount += n
			slog.WarnContext(ctx, "archive entries skipped",
				"path", c.SubPath, "reason", string(reason), "count", n)
		}

		// Comic emission (FR-010, A11): the second argument is "CBX is allowed
		// in this library". A comic is ONE loose CBX file (the zip itself, zip
		// stat values, empty hash) that the CBX extractor reads; no entry rows.
		// Not allowed, a single image or stray files give EMPTY, stored as
		// CONTAINER with no entries. Any kind change simply stops emitting the
		// other kind's keys, so they fall into gone (A8).
		switch archive.Classify(ix, allowed[domain.FileTypeCBX]) {
		case archive.KindComic:
			row.Kind = domain.ArchiveKindComic
			out.found = append(out.found, comicFile(c, ""))
		case archive.KindContainer:
			emitted := s.entryFiles(c, ix)
			// entry_count is the book entries INDEXED: those the library allows
			// (the index signature covers the allowed set, A2).
			for _, f := range emitted {
				if allowed[f.FileType] {
					row.EntryCount++
				}
			}
			out.found = append(out.found, emitted...)
		}
		out.upserts = append(out.upserts, row)
	}
	return out, nil
}

// fastPathHolds reports whether an unchanged OK row can be re-emitted without
// opening the zip. A COMIC row needs its live loose CBX row to re-emit; without
// it (a renamed zip, a revived library) the zip is reindexed.
func fastPathHolds(prev domain.Archive, looseKnown map[string]postgres.ExistingFile, sub string) bool {
	if prev.Kind != domain.ArchiveKindComic {
		return true
	}
	_, ok := looseKnown[sub]
	return ok
}

// comicFile is the one loose CBX FoundFile of a COMIC zip: archive_entry NULL,
// the zip's own path, size and mtime, no entry hash.
func comicFile(c ArchiveCandidate, hash string) FoundFile {
	return FoundFile{
		SubPath: c.SubPath, FileName: c.Name, FileType: domain.FileTypeCBX,
		Size: c.Size, ModUnix: c.ModUnix, Hash: hash,
	}
}

// IndexReads reports how many central-directory reads the scanner has
// attempted, i.e. zip opens for indexing. It exists for the NFR-008 assertion
// that an unchanged-zip rescan opens 0 archives, which Opener.Opened() alone
// cannot show because it only counts the extraction path.
func (s *Scanner) IndexReads() int64 { return s.indexReads.Load() }

// readIndex opens one zip and reads its central directory under guarded().
func (s *Scanner) readIndex(ctx context.Context, c ArchiveCandidate) (archive.Index, error) {
	s.indexReads.Add(1)
	return guarded(ctx, s.extractTimeout(), func(cctx context.Context) (archive.Index, error) {
		f, err := s.Paths.Open(pathx.RootLibrary, c.SubPath)
		if err != nil {
			return archive.Index{}, fmt.Errorf("open %s: %w", c.SubPath, err)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return archive.Index{}, fmt.Errorf("stat %s: %w", c.SubPath, err)
		}
		return archive.ReadIndex(cctx, f, st.Size(), s.Opener.Limits)
	})
}

var entryEpoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// entryFiles maps the book entries of an index to FoundFiles: uncompressed
// size, crc32 hash, entry mtime when plausible else the zip's.
func (s *Scanner) entryFiles(c ArchiveCandidate, ix archive.Index) []FoundFile {
	var files []FoundFile
	for _, e := range ix.Entries {
		ft, ok := format.TypeForPath(e.Name)
		if !ok || e.UncompressedSize > math.MaxInt64 {
			continue // images and ComicInfo.xml are Comic material (T030)
		}
		mod := c.ModUnix
		if !e.Modified.IsZero() && e.Modified.After(entryEpoch) {
			mod = e.Modified.Unix()
		}
		files = append(files, FoundFile{
			SubPath:        c.SubPath,
			FileName:       path.Base(e.Name),
			FileType:       ft,
			Size:           int64(e.UncompressedSize),
			ModUnix:        mod,
			Entry:          e.Name,
			Hash:           fmt.Sprintf("crc32:%08x", e.CRC32),
			ArchiveSize:    c.Size,
			ArchiveModUnix: c.ModUnix,
		})
	}
	return files
}

// archiveErrorCode maps a failed index read to the stored error code.
func archiveErrorCode(err error) domain.ArchiveErrorCode {
	var ue *archive.UnreadableError
	switch {
	case errors.As(err, &ue):
		switch ue.Code {
		case archive.CodeCorrupt:
			return domain.ArchiveErrCorrupt
		case archive.CodeTooManyEntries:
			return domain.ArchiveErrTooManyEntries
		case archive.CodeTimeout:
			return domain.ArchiveErrTimeout
		}
		return domain.ArchiveErrIO
	case errors.Is(err, ErrExtractTimeout):
		return domain.ArchiveErrTimeout
	case errors.Is(err, ErrExtractPanic):
		return domain.ArchiveErrCorrupt
	}
	return domain.ArchiveErrIO
}

// saveArchives writes the archive rows once apply has committed: upserts,
// then deletes for zips that vanished (or every row when the flag is off,
// FR-040).
func (s *Scanner) saveArchives(
	ctx context.Context,
	lib *domain.Library,
	on bool,
	rows map[string]domain.Archive,
	candidates []ArchiveCandidate,
	ax archiveExpansion,
) error {
	for _, a := range ax.upserts {
		if err := s.Archives.UpsertArchive(ctx, a); err != nil {
			return err
		}
	}
	present := make(map[string]struct{}, len(candidates))
	if on {
		for _, c := range candidates {
			present[c.SubPath] = struct{}{}
		}
	}
	var stale []string
	for sub := range rows {
		if _, ok := present[sub]; !ok {
			stale = append(stale, sub)
		}
	}
	sort.Strings(stale)
	return s.Archives.DeleteArchives(ctx, lib.ID, stale)
}
