package handler

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/dedup"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/duplicates"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// duplicatesDefaultSize is the list's default page size (FR-032).
const duplicatesDefaultSize = 25

// DuplicateStore is the storage the duplicate-review handler reads.
// *postgres.BookStore satisfies it.
type DuplicateStore interface {
	duplicates.Source
	DuplicateExtras(ctx context.Context, ids []int64) (map[int64]postgres.DuplicateExtra, error)
	Hide(ctx context.Context, libraryID int64, groups []postgres.HideGroup, actor postgres.Actor) (postgres.HideResult, error)
	Unhide(ctx context.Context, libraryID int64, ids []int64, actor postgres.Actor) (postgres.UnhideResult, error)
	SetKeeper(ctx context.Context, bookID int64, actor postgres.Actor) (postgres.KeeperResult, error)
	Dismiss(ctx context.Context, libraryID int64, ids []int64, userID int64) (int, error)
	Undismiss(ctx context.Context, libraryID int64, ids []int64) (int, error)
	BookLibraryID(ctx context.Context, bookID int64) (int64, error)
}

// DuplicateBookEvents announces committed visibility changes of books to push
// clients. *push.BookEvents satisfies it.
type DuplicateBookEvents interface {
	BooksAdded(ctx context.Context, libraryID int64, ids ...int64)
	BooksUpdated(ctx context.Context, libraryID int64, ids ...int64)
	BooksRemoved(ctx context.Context, libraryID int64, ids ...int64)
}

// DuplicateHealthEvents refreshes the library-health frame (its duplicates
// block counts hidden books). *push.LibraryHealthEvents satisfies it.
type DuplicateHealthEvents interface {
	LibraryHealthChanged(ctx context.Context, libraryID int64)
}

// Duplicates serves the duplicate-review endpoints of a library.
type Duplicates struct {
	Libraries LibraryRepo
	Store     DuplicateStore
	// Events and Health are optional; nil disables the push frames (FR-037).
	Events DuplicateBookEvents
	Health DuplicateHealthEvents
}

// maxDuplicateIDs bounds every id list of the mutation requests: 500 groups
// (FR-024) and, for the flat lists, 500 books.
const maxDuplicateIDs = 500

// loadManaged resolves the library named by the URL for a duplicate-review
// call: the caller must be an administrator, or hold CAN_MANAGE_LIBRARY and be
// assigned to the library (FR-033). Shared with the mutations. Anything else
// is 403 FORBIDDEN; an unknown library is 404.
func (h *Duplicates) loadManaged(r *http.Request) (*domain.Library, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		return nil, httpx.NewError(httpx.ErrValidationFailed, "Library id must be a number")
	}
	if err := requireManage(middleware.MustUser(r.Context()), id); err != nil {
		return nil, err
	}
	lib, err := h.Libraries.ByID(r.Context(), id)
	if errors.Is(err, postgres.ErrNotFound) {
		return nil, httpx.NewError(httpx.ErrLibraryNotFound, "No such library")
	}
	return lib, err
}

// requireManage enforces FR-033: an administrator, or CAN_MANAGE_LIBRARY plus
// assignment to the library.
func requireManage(user *domain.User, libraryID int64) error {
	if !user.Can(domain.PermManageLibrary) || !user.CanAccessLibrary(libraryID) {
		return httpx.NewError(httpx.ErrForbidden, "Managing duplicates needs library management on this library")
	}
	return nil
}

// List handles GET /api/v1/libraries/{id}/duplicates.
func (h *Duplicates) List(w http.ResponseWriter, r *http.Request) {
	lib, err := h.loadManaged(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	q := r.URL.Query()
	view := duplicates.View(q.Get("view"))
	switch view {
	case "":
		view = duplicates.ViewCandidates
	case duplicates.ViewCandidates, duplicates.ViewHidden, duplicates.ViewDismissed:
	default:
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed,
			"view must be one of candidates, hidden, dismissed"))
		return
	}
	conf := duplicates.ConfidenceFilter(q.Get("confidence"))
	switch conf {
	case "":
		conf = duplicates.ConfidenceAll
	case duplicates.ConfidenceAll, duplicates.ConfidenceHigh, duplicates.ConfidenceLow:
	default:
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed,
			"confidence must be one of all, high, low"))
		return
	}
	req, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	size := int(req.Size)
	if q.Get("size") == "" {
		size = duplicatesDefaultSize
	}
	size = min(size, duplicates.MaxPageSize)

	page, err := duplicates.List(r.Context(), h.Store, lib.ID, view, conf, int(req.Page), size)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var ids []int64
	for i := range page.Items {
		for j := range page.Items[i].Members {
			ids = append(ids, page.Items[i].Members[j].ID)
		}
	}
	extras, err := h.Store.DuplicateExtras(r.Context(), ids)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	items := make([]dto.DuplicateGroup, len(page.Items))
	for i := range page.Items {
		items[i] = duplicateGroupDTO(&page.Items[i], extras)
	}
	httpx.WriteJSON(w, r, http.StatusOK, dto.DuplicatePage{
		Items: items, Page: page.Page, Size: page.Size, Total: page.Total,
	})
}

func duplicateGroupDTO(g *duplicates.Group, extras map[int64]postgres.DuplicateExtra) dto.DuplicateGroup {
	out := dto.DuplicateGroup{
		ID:                g.ID,
		Confidence:        string(g.Confidence),
		SuggestedKeeperID: g.SuggestedKeeperID,
		KeeperID:          g.KeeperID,
		KeeperDeleted:     g.KeeperDeleted,
		Members:           make([]dto.DuplicateMember, len(g.Members)),
		HiddenCount:       g.HiddenCount,
	}
	for i := range g.Members {
		out.Members[i] = duplicateMemberDTO(&g.Members[i], extras[g.Members[i].ID])
	}
	return out
}

func duplicateMemberDTO(m *dedup.Member, x postgres.DuplicateExtra) dto.DuplicateMember {
	reasons := make([]string, len(m.Reasons))
	for i, r := range m.Reasons {
		reasons[i] = string(r)
	}
	authors := m.Authors
	if authors == nil {
		authors = []string{}
	}
	out := dto.DuplicateMember{
		BookID:          m.ID,
		Title:           m.Title,
		Authors:         authors,
		SeriesNumber:    strPtr(m.SeriesNumber),
		Language:        strPtr(m.Language),
		FileType:        m.FileType,
		SizeBytes:       m.PrimarySize,
		InArchive:       m.InArchive,
		DRM:             m.DRM,
		ISBN13:          strPtr(m.ISBN13),
		Reasons:         reasons,
		DifferentISBN:   m.DifferentISBN,
		Hidden:          m.Hidden,
		ReadStatusCount: x.ReadStatusCount,
	}
	if x.ArchiveSubPath != "" {
		name := path.Base(x.ArchiveSubPath)
		out.ArchiveName = &name
	}
	if x.HasCover {
		u := "/api/v1/media/book/" + strconv.FormatInt(m.ID, 10) + "/cover"
		out.CoverURL = &u
	}
	return out
}

// bookCopiesToDTO maps a keeper's hidden copies. The headline fields describe
// the copy's primary file under the library's format priority; items is never
// nil so an empty list serializes as [].
func bookCopiesToDTO(copies []domain.BookCopy, priority []domain.FileType) []dto.BookCopy {
	out := make([]dto.BookCopy, 0, len(copies))
	for i := range copies {
		b := &copies[i].Book
		full := bookToDTO(b, priority)
		c := dto.BookCopy{
			BookID:  b.ID,
			Title:   b.Metadata.Title,
			Authors: full.Metadata.Authors,
			Files:   full.Files,
		}
		if p := b.PrimaryFile(priority); p != nil {
			c.FileType = string(p.FileType)
			c.SizeBytes = p.SizeBytes
			c.DRM = p.DRMProtected
			if p.ArchiveEntry != nil {
				c.InArchive = true
				name := path.Base(p.FileSubPath)
				c.ArchiveName = &name
			}
		}
		out = append(out, c)
	}
	return out
}

// ---- mutations (FR-024..FR-027, FR-037, FR-038) ----
//
// Database-only: READ_ONLY_STORAGE is deliberately not consulted. Push frames
// and the audit row follow a successful commit and never fail the request.

type hideRequest struct {
	Groups []hideRequestGroup `json:"groups"`
}

type hideRequestGroup struct {
	KeeperID int64   `json:"keeperId"`
	BookIDs  []int64 `json:"bookIds"`
}

type idsRequest struct {
	BookIDs []int64 `json:"bookIds"`
}

func validation(msg string) error { return httpx.NewError(httpx.ErrValidationFailed, msg) }

// duplicateErr maps a store error to the API error; conflict is the message of
// a 409 on this endpoint.
func duplicateErr(err error, conflict string) error {
	switch {
	case errors.Is(err, postgres.ErrNotFound):
		return httpx.NewError(httpx.ErrBookNotFound, "No such book in this library")
	case errors.Is(err, postgres.ErrKeeperInvalid):
		return httpx.NewError(httpx.ErrDuplicateKeeperInvalid, "The chosen keeper cannot keep these books")
	case errors.Is(err, postgres.ErrStateConflict):
		return httpx.NewError(httpx.ErrDuplicateStateConflict, conflict)
	}
	return err
}

func duplicateActor(r *http.Request) postgres.Actor {
	u := middleware.MustUser(r.Context())
	return postgres.Actor{UserID: u.ID, Username: u.Username, RemoteAddr: middleware.ClientIP(r)}
}

// decodeIDs reads {bookIds} and requires 1..500 distinct ids; min is the
// smallest accepted count.
func decodeIDs(r *http.Request, min int) ([]int64, error) {
	var req idsRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return nil, err
	}
	if len(req.BookIDs) < min || len(req.BookIDs) > maxDuplicateIDs {
		return nil, validation("bookIds must hold " + strconv.Itoa(min) + " to " +
			strconv.Itoa(maxDuplicateIDs) + " ids")
	}
	seen := make(map[int64]struct{}, len(req.BookIDs))
	for _, id := range req.BookIDs {
		if _, dup := seen[id]; dup {
			return nil, validation("bookIds lists a book twice")
		}
		seen[id] = struct{}{}
	}
	return req.BookIDs, nil
}

// published runs the frames of a committed mutation without the request's
// cancellation: the commit already happened.
func (h *Duplicates) published(r *http.Request, libraryID int64, frames func(ctx context.Context)) {
	ctx := context.WithoutCancel(r.Context())
	if h.Events != nil {
		frames(ctx)
	}
	if h.Health != nil {
		h.Health.LibraryHealthChanged(ctx, libraryID)
	}
}

func nonNil(ids []int64) []int64 {
	if ids == nil {
		return []int64{}
	}
	return ids
}

func anyIDs(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// Hide handles POST /api/v1/libraries/{id}/duplicates/hide.
func (h *Duplicates) Hide(w http.ResponseWriter, r *http.Request) {
	lib, err := h.loadManaged(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req hideRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(req.Groups) < 1 || len(req.Groups) > maxDuplicateIDs {
		httpx.WriteError(w, r, validation("groups must hold 1 to 500 entries"))
		return
	}
	groups := make([]postgres.HideGroup, len(req.Groups))
	listed := make(map[int64]struct{})
	keepers := make([]int64, 0, len(req.Groups))
	details := make([]any, 0, len(req.Groups))
	for i, g := range req.Groups {
		if len(g.BookIDs) == 0 {
			httpx.WriteError(w, r, validation("every group needs at least one bookId"))
			return
		}
		for _, id := range g.BookIDs {
			if _, dup := listed[id]; dup {
				httpx.WriteError(w, r, validation("a book may be listed only once per request"))
				return
			}
			listed[id] = struct{}{}
		}
		groups[i] = postgres.HideGroup{KeeperID: g.KeeperID, BookIDs: g.BookIDs}
		keepers = append(keepers, g.KeeperID)
		details = append(details, map[string]any{"keeperId": g.KeeperID, "bookIds": anyIDs(g.BookIDs)})
	}
	slices.Sort(keepers)
	keepers = slices.Compact(keepers)

	res, err := h.Store.Hide(r.Context(), lib.ID, groups, duplicateActor(r))
	if err != nil {
		httpx.WriteError(w, r, duplicateErr(err, "A book is already hidden under another keeper"))
		return
	}
	audit(r, auditlog.ActionBookDuplicateHide, "groups", details)
	h.published(r, lib.ID, func(ctx context.Context) {
		h.Events.BooksRemoved(ctx, lib.ID, res.HiddenIDs...)
		if res.Hidden > 0 {
			h.Events.BooksUpdated(ctx, lib.ID, keepers...)
		}
	})
	httpx.WriteJSON(w, r, http.StatusOK, dto.DuplicateHideResult{
		Hidden: res.Hidden, Unchanged: res.Unchanged, Groups: res.Groups, HiddenIDs: nonNil(res.HiddenIDs),
	})
}

// Unhide handles POST /api/v1/libraries/{id}/duplicates/unhide.
func (h *Duplicates) Unhide(w http.ResponseWriter, r *http.Request) {
	lib, err := h.loadManaged(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ids, err := decodeIDs(r, 1)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Store.Unhide(r.Context(), lib.ID, ids, duplicateActor(r))
	if err != nil {
		httpx.WriteError(w, r, duplicateErr(err, "The book state changed"))
		return
	}
	audit(r, auditlog.ActionBookDuplicateUnhide, "bookIds", anyIDs(ids))
	h.published(r, lib.ID, func(ctx context.Context) {
		h.Events.BooksAdded(ctx, lib.ID, res.UnhiddenIDs...)
		h.Events.BooksUpdated(ctx, lib.ID, res.KeeperIDs...)
	})
	httpx.WriteJSON(w, r, http.StatusOK, dto.DuplicateHideResult{
		Hidden: res.Unhidden, Unchanged: res.Unchanged, Groups: len(res.KeeperIDs),
		HiddenIDs: nonNil(res.UnhiddenIDs),
	})
}

// SetKeeper handles POST /api/v1/books/{id}/keeper. Permission follows the
// library of the hidden copy, so a manager of another library gets 403, not 404.
func (h *Duplicates) SetKeeper(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	id, err := int64Param(r, "id", httpx.ErrBookNotFound)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !user.Can(domain.PermManageLibrary) {
		httpx.WriteError(w, r, requireManage(user, 0))
		return
	}
	libID, err := h.Store.BookLibraryID(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, duplicateErr(err, ""))
		return
	}
	if err := requireManage(user, libID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Store.SetKeeper(r.Context(), id, duplicateActor(r))
	if err != nil {
		httpx.WriteError(w, r, duplicateErr(err, "The book is not a hidden copy"))
		return
	}
	audit(r, auditlog.ActionBookDuplicateKeeperChange,
		"bookId", id, "oldKeeperId", res.OldKeeperID, "repointed", anyIDs(res.HiddenIDs))
	h.published(r, libID, func(ctx context.Context) {
		h.Events.BooksRemoved(ctx, libID, res.OldKeeperID)
		h.Events.BooksAdded(ctx, libID, id)
		h.Events.BooksUpdated(ctx, libID, id)
	})
	httpx.WriteJSON(w, r, http.StatusOK, dto.DuplicateHideResult{
		Hidden: len(res.HiddenIDs), Groups: 1, HiddenIDs: nonNil(res.HiddenIDs),
	})
}

// Dismiss handles POST /api/v1/libraries/{id}/duplicates/dismiss.
func (h *Duplicates) Dismiss(w http.ResponseWriter, r *http.Request) { h.dismissal(w, r, false) }

// Undismiss handles POST /api/v1/libraries/{id}/duplicates/undismiss.
func (h *Duplicates) Undismiss(w http.ResponseWriter, r *http.Request) { h.dismissal(w, r, true) }

func (h *Duplicates) dismissal(w http.ResponseWriter, r *http.Request, undo bool) {
	lib, err := h.loadManaged(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	minIDs := 2
	if undo {
		minIDs = 1
	}
	ids, err := decodeIDs(r, minIDs)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var pairs int
	if undo {
		pairs, err = h.Store.Undismiss(r.Context(), lib.ID, ids)
	} else {
		pairs, err = h.Store.Dismiss(r.Context(), lib.ID, ids, middleware.MustUser(r.Context()).ID)
	}
	if err != nil {
		httpx.WriteError(w, r, duplicateErr(err, "The book state changed"))
		return
	}
	attrs := []any{"bookIds", anyIDs(ids), "pairs", pairs}
	if undo {
		attrs = append(attrs, "undo", true)
	}
	audit(r, auditlog.ActionBookDuplicateDismiss, attrs...)
	// A dismissal moves groups between the Candidates and Dismissed views, so
	// the health counts change; no book is added, updated or removed.
	if h.Health != nil {
		h.Health.LibraryHealthChanged(context.WithoutCancel(r.Context()), lib.ID)
	}
	httpx.WriteJSON(w, r, http.StatusOK, map[string]int{"pairs": pairs})
}
