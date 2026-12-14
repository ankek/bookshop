package handler

import (
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/safehttp"
)

// coverBodyLimit is the multipart body cap: the image limit plus 64 KB of
// framing (contracts/covers.md).
const coverBodyLimit = cover.MaxBytes + 64<<10

// MetadataCover serves the single-book cover actions (contracts/covers.md).
// CAN_EDIT_METADATA, chain 8. Every route resolves the book through the
// caller's visibility first, so an invisible or unknown book is 404 before the
// body is read. Service and Books must be wired.
type MetadataCover struct {
	Service *enrich.Service
	Books   *Book
}

// Upload is POST /api/v1/books/{id}/cover (multipart, field "file").
//
// The body is streamed with MultipartReader under MaxBytesReader: no temp
// file is created, the client's filename and content type are ignored, and the
// image type comes from the bytes.
func (h *MetadataCover) Upload(w http.ResponseWriter, r *http.Request) {
	book, err := h.Books.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, coverBodyLimit)
	mr, err := r.MultipartReader()
	if err != nil {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Expected multipart/form-data with a file field"))
		return
	}
	part, err := filePart(mr)
	if err != nil {
		httpx.WriteError(w, r, uploadError(err))
		return
	}
	res, err := h.Service.UploadCover(r.Context(), coverTarget(book), part)
	if err != nil {
		httpx.WriteError(w, r, uploadError(err))
		return
	}
	h.done(w, r, book, res, "upload", "")
}

// filePart advances mr to the part named "file". Other parts are skipped
// unread.
func filePart(mr *multipart.Reader) (*multipart.Part, error) {
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, errNoFilePart
		}
		if err != nil {
			return nil, err
		}
		if p.FormName() == "file" {
			return p, nil
		}
		_ = p.Close()
	}
}

var errNoFilePart = errors.New("no file part")

// uploadError maps an upload failure: a missing part or broken multipart
// framing is a validation error, an oversize body an invalid image.
func uploadError(err error) error {
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return httpx.NewError(httpx.ErrCoverInvalidImage, "Cover image is too large")
	case errors.Is(err, errNoFilePart):
		return httpx.NewError(httpx.ErrValidationFailed, "Missing multipart field \"file\"")
	}
	if isMultipartError(err) {
		return httpx.NewError(httpx.ErrValidationFailed, "Malformed multipart body")
	}
	return coverError(err)
}

func isMultipartError(err error) bool {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return true
	}
	return strings.HasPrefix(err.Error(), "multipart:")
}

// Fetch is POST /api/v1/books/{id}/cover/fetch ({url} or {provider, externalId}).
func (h *MetadataCover) Fetch(w http.ResponseWriter, r *http.Request) {
	book, err := h.Books.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req dto.CoverFetchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Malformed request body"))
		return
	}

	hasURL := req.URL != nil
	hasProv := req.Provider != nil || req.ExternalID != nil
	switch {
	case hasURL == hasProv:
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Invalid cover request").
			WithDetails([]string{"exactly one of url or {provider, externalId} is required"}))
		return
	case hasURL:
		raw := strings.TrimSpace(*req.URL)
		if raw == "" || len(raw) > enrich.MaxCoverURLLen {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Invalid cover request").
				WithDetails([]string{"url: must be 1 to 2048 characters"}))
			return
		}
		res, err := h.Service.FetchCoverURL(r.Context(), coverTarget(book), raw)
		if err != nil {
			httpx.WriteError(w, r, coverError(err))
			return
		}
		h.done(w, r, book, res, "url", safehttp.HostForLog(raw))
	default:
		if req.Provider == nil || req.ExternalID == nil ||
			strings.TrimSpace(*req.Provider) == "" || strings.TrimSpace(*req.ExternalID) == "" {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Invalid cover request").
				WithDetails([]string{"provider and externalId are both required"}))
			return
		}
		id := strings.TrimSpace(*req.Provider)
		res, err := h.Service.FetchProviderCover(r.Context(), coverTarget(book), id, strings.TrimSpace(*req.ExternalID))
		if err != nil {
			httpx.WriteError(w, r, coverError(err))
			return
		}
		h.done(w, r, book, res, "provider:"+id, "")
	}
}

// Generate is POST /api/v1/books/{id}/cover/generate. The body, if any, is
// ignored.
func (h *MetadataCover) Generate(w http.ResponseWriter, r *http.Request) {
	book, err := h.Books.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.GenerateCover(r.Context(), coverTarget(book))
	if err != nil {
		httpx.WriteError(w, r, coverError(err))
		return
	}
	h.done(w, r, book, res, "generate", "")
}

func coverTarget(b *domain.Book) enrich.CoverTarget {
	return enrich.CoverTarget{BookID: b.ID, LibraryID: b.LibraryID}
}

// done audits the change (one COVER_UPDATE row: the source and, for a URL
// fetch, its host only; never a path or query) and writes the response.
func (h *MetadataCover) done(w http.ResponseWriter, r *http.Request, book *domain.Book, res enrich.CoverResult, source, host string) {
	attrs := []any{"bookId", book.ID, "coverSource", source, "source", res.Source.String(), "locked", res.Locked}
	if host != "" {
		attrs = append(attrs, "host", host)
	}
	audit(r, auditlog.ActionCoverUpdate, attrs...)
	httpx.WriteJSON(w, r, http.StatusOK, dto.CoverUpdated{BookID: book.ID, CoverUpdatedAt: dto.NewTime(res.CoverUpdatedAt)})
}

// coverError maps a cover service error to its API error. Messages are fixed
// text: nothing from the upstream URL or the provider reaches the response.
func coverError(err error) error {
	switch {
	case errors.Is(err, cover.ErrInvalidImage):
		return httpx.NewError(httpx.ErrCoverInvalidImage, "Not a valid JPEG, PNG or WebP image within the size limits")
	case errors.Is(err, safehttp.ErrForbidden):
		return httpx.NewError(httpx.ErrCoverURLForbidden, "That URL is not allowed")
	case errors.Is(err, safehttp.ErrFetchFailed), errors.Is(err, enrich.ErrCoverFetchFailed):
		return httpx.NewError(httpx.ErrCoverFetchFailed, "The cover could not be fetched")
	case errors.Is(err, enrich.ErrProviderNotFound):
		return httpx.NewError(httpx.ErrProviderNotFound, "No such provider")
	case errors.Is(err, enrich.ErrBookNotFound):
		return httpx.NewError(httpx.ErrBookNotFound, "No such book")
	}
	return err
}
