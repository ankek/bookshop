package handler

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/middleware"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// opdsCoverCache lets a reader keep a cover for a day; the cover-hash ETag
// still permits revalidation after that.
const opdsCoverCache = "private, max-age=86400"

// OPDSMediaRepo is the book storage the media routes read. Both lookups go
// through the caller's library visibility, so an unassigned library's books
// and files are indistinguishable from absent ones.
type OPDSMediaRepo interface {
	ByID(ctx context.Context, user *domain.User, id int64) (*domain.Book, error)
	FileByID(ctx context.Context, user *domain.User, bookID, fileID int64) (*domain.BookFile, error)
}

// idParam parses a numeric URL parameter. ok is false for anything that
// cannot name a row, which the media routes answer as 404.
func idParam(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, name), 10, 64)
	return id, err == nil
}

// visibleBook resolves the {id} book through the caller's visibility. On any
// failure it has already written the plain-text answer.
func (h *OPDS) visibleBook(w http.ResponseWriter, r *http.Request) (*domain.Book, bool) {
	id, ok := idParam(r, "id")
	if !ok {
		OPDSNotFound(w, r)
		return nil, false
	}
	book, err := h.MediaBooks.ByID(r.Context(), middleware.MustUser(r.Context()), id)
	if err != nil {
		h.notFoundOrInternal(w, r, err)
		return nil, false
	}
	return book, true
}

// Cover is GET /opds/books/{id}/cover.
func (h *OPDS) Cover(w http.ResponseWriter, r *http.Request) {
	book, ok := h.visibleBook(w, r)
	if !ok {
		return
	}
	// The shared serving code answers a missing cover in the REST error
	// shape; chain 1 answers in plain text, so absence is settled here.
	f, _, err := h.Media.Covers.Open(book.ID)
	if err != nil {
		OPDSNotFound(w, r)
		return
	}
	_ = f.Close()
	h.Media.serveCover(w, r, book, opdsCoverCache)
}

// Download is GET /opds/books/{id}/files/{fileId}/download.
//
// Eligibility is opdsDownloadable's, the function the feed mapper offers
// links from, so a link in a feed always resolves here and a file the feed
// withholds (an ambiguous multi-part audiobook) is a 404 here (R-10).
func (h *OPDS) Download(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	book, ok := h.visibleBook(w, r)
	if !ok {
		return
	}
	// Visibility first: a book the caller cannot see is a 404 whatever their
	// permissions, so the 403 never confirms a book exists.
	if !user.Can(domain.PermDownload) {
		opdsError(w, http.StatusForbidden, "Forbidden")
		return
	}
	fileID, ok := idParam(r, "fileId")
	if !ok {
		OPDSNotFound(w, r)
		return
	}
	var offered *domain.BookFile
	for _, f := range opdsDownloadable(user, book) {
		if f.ID == fileID {
			offered = f
			break
		}
	}
	if offered == nil {
		OPDSNotFound(w, r)
		return
	}
	// The listing may carry a file the scanner has marked missing; the
	// single-file read excludes it.
	file, err := h.MediaBooks.FileByID(r.Context(), user, book.ID, fileID)
	if err != nil {
		h.notFoundOrInternal(w, r, err)
		return
	}
	if file.ArchiveEntry != nil {
		if !h.Media.archiveEntryPresent(r, file) {
			OPDSNotFound(w, r)
			return
		}
	} else {
		disk, err := h.Media.Paths.Open(pathx.RootLibrary, file.FileSubPath)
		if err != nil {
			OPDSNotFound(w, r)
			return
		}
		_ = disk.Close()
	}
	h.Media.serveFileAs(w, r, file, opdsMIME(file), true)
}
