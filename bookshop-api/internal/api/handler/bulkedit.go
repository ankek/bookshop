package handler

import (
	"errors"
	"net/http"
	"slices"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
)

// BulkEdit serves multi-book metadata edits (contracts/metadata-rest.md).
// CAN_BULK_EDIT, chain 8.
//
// A BulkEdit needs its Service wired.
type BulkEdit struct {
	Service *enrich.Service
}

// Edit is POST /api/v1/books/metadata/bulk-edit. Validation and the
// visibility check both precede any write; the service applies all or nothing.
// One audit row carries the id count, field names and lock changes, never
// values.
func (h *BulkEdit) Edit(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	var req dto.BulkEditRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in, err := bulkEditInput(&req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in.User = user

	res, err := h.Service.BulkEdit(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, bulkEditError(err))
		return
	}

	fields := groupNames(res.Fields)
	locks := make([]string, 0, len(in.Locks))
	for _, g := range metadata.Groups() {
		if want, ok := in.Locks[g]; ok {
			state := "unlocked"
			if want {
				state = "locked"
			}
			locks = append(locks, string(g)+":"+state)
		}
	}
	audit(r, auditlog.ActionMetadataBulkEdit, "books", res.Requested, "updated", res.Updated,
		"fields", fields, "locks", locks, "source", metadata.Manual.String())
	httpx.WriteJSON(w, r, http.StatusOK, dto.BulkEditResponse{Updated: res.Updated})
}

func groupNames(gs []metadata.Group) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		out = append(out, string(g))
	}
	return out
}

func bulkEditInput(req *dto.BulkEditRequest) (enrich.BulkEditInput, error) {
	in := enrich.BulkEditInput{
		BookIDs: slices.Clone(req.BookIDs),
		Add:     map[metadata.Group][]string{},
		Remove:  map[metadata.Group][]string{},
		Locks:   map[metadata.Group]bool{},
	}
	if s := req.Set; s != nil {
		in.Set.Title = opt(s.Title)
		in.Set.Subtitle = opt(s.Subtitle)
		in.Set.Authors = opt(s.Authors)
		in.Set.Description = opt(s.Description)
		in.Set.Publisher = opt(s.Publisher)
		in.Set.PublishedDate = opt(s.PublishedDate)
		in.Set.SeriesName = opt(s.SeriesName)
		in.Set.SeriesNumber = opt(s.SeriesNumber)
		in.Set.SeriesTotal = opt(s.SeriesTotal)
		in.Set.ISBN10 = opt(s.ISBN10)
		in.Set.ISBN13 = opt(s.ISBN13)
		in.Set.PageCount = opt(s.PageCount)
		in.Set.Language = opt(s.Language)
		in.Set.Categories = opt(s.Categories)
		in.Set.Tags = opt(s.Tags)
	}
	lists := func(dst map[metadata.Group][]string, l *dto.BulkEditLists) {
		if l == nil {
			return
		}
		dst[metadata.GroupAuthors] = l.Authors
		dst[metadata.GroupCategories] = l.Categories
		dst[metadata.GroupTags] = l.Tags
	}
	lists(in.Add, req.Add)
	lists(in.Remove, req.Remove)

	if l := req.Locks; l != nil {
		for _, e := range []struct {
			group metadata.Group
			val   *bool
		}{
			{metadata.GroupTitle, l.TitleLocked}, {metadata.GroupSubtitle, l.SubtitleLocked},
			{metadata.GroupAuthors, l.AuthorsLocked}, {metadata.GroupDescription, l.DescriptionLocked},
			{metadata.GroupPublisher, l.PublisherLocked}, {metadata.GroupPublishedDate, l.PublishedDateLocked},
			{metadata.GroupSeries, l.SeriesLocked}, {metadata.GroupISBN, l.ISBNLocked},
			{metadata.GroupPageCount, l.PageCountLocked}, {metadata.GroupLanguage, l.LanguageLocked},
			{metadata.GroupCategories, l.CategoriesLocked}, {metadata.GroupTags, l.TagsLocked},
			{metadata.GroupCover, l.CoverLocked},
		} {
			if e.val != nil {
				in.Locks[e.group] = *e.val
			}
		}
	}
	return in, nil
}

// bulkEditError maps a service error to its API error.
func bulkEditError(err error) error {
	if errors.Is(err, enrich.ErrBulkLimitExceeded) {
		return httpx.NewError(httpx.ErrBulkLimitExceeded, "At most 500 books can be edited per request")
	}
	return editError(err)
}
