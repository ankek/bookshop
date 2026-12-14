package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"path"

	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// entryWant is the (size, CRC32) fingerprint the row recorded for an entry.
func entryWant(file *domain.BookFile) (archive.Want, error) {
	crc, err := parseEntryCRC(file.FileHash)
	if err != nil {
		return archive.Want{}, err
	}
	return archive.Want{Size: file.SizeBytes, CRC: crc}, nil
}

// archiveEntryPresent is the OPDS pre-open probe for an archive entry: the zip
// opens, the entry exists and its (size, CRC) still match the row. Nothing is
// inflated.
func (h *Book) archiveEntryPresent(r *http.Request, file *domain.BookFile) bool {
	if h.Archives == nil || file.ArchiveEntry == nil {
		return false
	}
	want, err := entryWant(file)
	if err != nil {
		return false
	}
	s, err := h.Archives.Stream(r.Context(), file.FileSubPath, *file.ArchiveEntry, want)
	if err != nil {
		return false
	}
	_ = s.Close()
	return true
}

// serveArchiveEntry streams one zip entry (FR-021..FR-026). Any failure to open
// it is a 404 "File is missing from disk": a zip that is gone or unreadable, an
// entry that is gone, or a (size, CRC) that changed (A20).
func (h *Book) serveArchiveEntry(w http.ResponseWriter, r *http.Request, file *domain.BookFile, contentType string, opds bool) {
	missing := func() {
		if opds {
			OPDSNotFound(w, r)
			return
		}
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrFileNotFound, "File is missing from disk"))
	}
	if h.Archives == nil {
		missing()
		return
	}
	want, err := entryWant(file)
	if err != nil {
		missing()
		return
	}
	entry := *file.ArchiveEntry
	s, err := h.Archives.Stream(r.Context(), file.FileSubPath, entry, want)
	if err != nil {
		slog.DebugContext(r.Context(), "archive entry unavailable", "path", file.FileSubPath, "entry", entry, "reason", err.Error())
		missing()
		return
	}
	defer s.Close()

	// Only a deflated stream inflates; a HEAD never reads the body, so it
	// takes no slot either.
	if !s.Stored() && r.Method != http.MethodHead {
		if !tryAcquireInflate() {
			w.Header().Set("Retry-After", "2")
			if opds {
				opdsError(w, http.StatusServiceUnavailable, "Busy, retry shortly")
				return
			}
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrServiceUnavailable,
				"Too many downloads in progress, retry shortly"))
			return
		}
		defer releaseInflate()
	}

	mod := s.ZipModTime()
	name := path.Base(entry)
	w.Header().Set("Content-Disposition", contentDisposition(name))
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", fmt.Sprintf(`"%d-%d-%08x"`, file.ID, mod.UnixNano(), want.CRC))

	http.ServeContent(w, r, name, mod, s)

	// ServeContent discards copy errors; a damaged entry has already ended the
	// body short, so reset the connection rather than let it look complete (R-7).
	if err := s.Err(); err != nil {
		slog.WarnContext(r.Context(), "archive entry stream failed",
			"path", file.FileSubPath, "entry", entry, "reason", err.Error())
		panic(http.ErrAbortHandler)
	}
}
