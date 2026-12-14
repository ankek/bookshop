package handler

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/middleware"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/opds"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// opdsBookCount is the entry text of a navigation entry: the number of books
// the caller can see, never the unscoped total (FR-013).
func opdsBookCount(n int64) string {
	if n == 1 {
		return "1 book"
	}
	return strconv.FormatInt(n, 10) + " books"
}

// Authors is GET /opds/authors: authors A-Z with the caller's counts.
func (h *OPDS) Authors(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	page := opdsPage(r)

	authors, total, err := h.Catalog.Authors(r.Context(), user, "", postgres.AuthorSortFields["name"],
		opds.PageSize, int32(page*opds.PageSize))
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	entries := make([]opds.Entry, len(authors))
	for i, a := range authors {
		entries[i] = opds.Entry{
			ID:      "urn:bookshop:author:" + strconv.FormatInt(a.ID, 10),
			Title:   a.Name,
			Content: opdsBookCount(a.BookCount),
			Links: []opds.Link{{
				Rel:  "subsection",
				Href: opdsBase + "/authors/" + strconv.FormatInt(a.ID, 10),
				Type: opds.ContentType(opds.Acquisition),
			}},
		}
	}
	h.writeNavigation(w, r, user, "/authors", "urn:bookshop:feed:authors", "Authors", page, int(total), entries)
}

// AuthorBooks is GET /opds/authors/{id}: one author's visible books by
// series, series number and title. An unknown author, and one with no visible
// book, is 404.
func (h *OPDS) AuthorBooks(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		OPDSNotFound(w, r)
		return
	}
	author, err := h.Catalog.AuthorByID(r.Context(), user, id)
	if err != nil {
		h.notFoundOrInternal(w, r, err)
		return
	}
	h.browseBooks(w, r, user, postgres.BookFilter{Authors: []string{author.Name}},
		"/authors/"+strconv.FormatInt(id, 10), "urn:bookshop:feed:authors:"+strconv.FormatInt(id, 10), author.Name)
}

// SeriesList is GET /opds/series: series A-Z with the caller's counts.
func (h *OPDS) SeriesList(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	page := opdsPage(r)

	series, total, err := h.Catalog.SeriesList(r.Context(), user, "", postgres.SeriesSortFields["name"],
		opds.PageSize, int32(page*opds.PageSize))
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	entries := make([]opds.Entry, len(series))
	for i, s := range series {
		entries[i] = opds.Entry{
			ID:      "urn:bookshop:series:" + url.PathEscape(s.Name),
			Title:   s.Name,
			Content: opdsBookCount(s.BookCount),
			Links: []opds.Link{{
				Rel:  "subsection",
				Href: opdsBase + "/series/" + url.PathEscape(s.Name),
				Type: opds.ContentType(opds.Acquisition),
			}},
		}
	}
	h.writeNavigation(w, r, user, "/series", "urn:bookshop:feed:series", "Series", page, int(total), entries)
}

// SeriesBooks is GET /opds/series/{name}: one series' visible books by
// series number and title. The name is path-escaped and decoded exactly as the
// REST route decodes it. A series with no visible book is 404.
func (h *OPDS) SeriesBooks(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	name, err := url.PathUnescape(chi.URLParam(r, "name"))
	if err != nil || strings.TrimSpace(name) == "" {
		OPDSNotFound(w, r)
		return
	}
	series, err := h.Catalog.SeriesByName(r.Context(), user, name)
	if err != nil {
		h.notFoundOrInternal(w, r, err)
		return
	}
	h.browseBooks(w, r, user, postgres.BookFilter{Series: []string{series.Name}},
		"/series/"+url.PathEscape(series.Name), "urn:bookshop:feed:series:"+url.PathEscape(series.Name), series.Name)
}

// notFoundOrInternal maps the store's not-found to 404 and anything else to 500.
func (h *OPDS) notFoundOrInternal(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, postgres.ErrNotFound) {
		OPDSNotFound(w, r)
		return
	}
	opdsInternal(w, r, err)
}

// browseBooks serves one page of the books matching filter, ordered by series,
// series number and title.
func (h *OPDS) browseBooks(w http.ResponseWriter, r *http.Request, user *domain.User, filter postgres.BookFilter, route, id, title string) {
	page := opdsPage(r)
	books, total, err := h.Books.List(r.Context(), user, filter,
		"lower(m.series_name) ASC, m.series_number ASC, lower(m.title) ASC",
		opds.PageSize, int32(page*opds.PageSize))
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	paging := opds.NewPaging(page, int(total))
	self := opdsBase + route
	h.writeBooks(w, r, user, books, opds.Feed{
		ID:     id,
		Title:  title,
		Paging: paging,
		Links:  append(feedLinks(pageHref(self, page), opds.Acquisition, true), paging.Links(self, url.Values{})...),
	})
}

// writeNavigation renders one page of a navigation feed.
func (h *OPDS) writeNavigation(w http.ResponseWriter, r *http.Request, user *domain.User,
	route, id, title string, page, total int, entries []opds.Entry) {
	updated, err := h.Catalog.LatestUpdate(r.Context(), user)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	for i := range entries {
		entries[i].Updated = updated
	}
	paging := opds.NewPaging(page, total)
	self := opdsBase + route
	renderFeed(w, r, opds.Feed{
		ID:      id,
		Title:   title,
		Updated: updated,
		Kind:    opds.Navigation,
		Paging:  paging,
		Links:   append(feedLinks(pageHref(self, page), opds.Navigation, true), paging.Links(self, url.Values{})...),
		Entries: entries,
	})
}
