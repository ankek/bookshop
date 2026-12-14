package handler

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// CatalogRepo is the author and series storage the handler reads.
type CatalogRepo interface {
	Authors(ctx context.Context, user *domain.User, search, orderBy string, limit, offset int32) ([]postgres.Author, int64, error)
	AuthorByID(ctx context.Context, user *domain.User, id int64) (postgres.Author, error)
	SeriesList(ctx context.Context, user *domain.User, search, orderBy string, limit, offset int32) ([]postgres.Series, int64, error)
	SeriesByName(ctx context.Context, user *domain.User, name string) (postgres.Series, error)
}

// Catalog serves the author, series, and search views.
//
// Authors and series are first-class browse surfaces (input.md §2B), not just
// filter values. A series has no id of its own — it is derived from book
// metadata — so its resource is addressed by name.
type Catalog struct {
	Catalog CatalogRepo
	Books   *Book
}

// Authors is GET /api/v1/authors.
func (h *Catalog) Authors(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orderBy, err := page.OrderBy(postgres.AuthorSortFields, "lower(a.name)")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	authors, total, err := h.Catalog.Authors(r.Context(), user,
		strings.TrimSpace(r.URL.Query().Get("search")), orderBy, page.Limit(), page.Offset())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out := make([]dto.Author, 0, len(authors))
	for _, a := range authors {
		out = append(out, dto.Author{ID: a.ID, Name: a.Name, BookCount: a.BookCount})
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// Author is GET /api/v1/authors/{id}.
func (h *Catalog) Author(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	id, err := int64Param(r, "id", httpx.ErrAuthorNotFound)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	a, err := h.Catalog.AuthorByID(r.Context(), user, id)
	if err != nil {
		httpx.WriteError(w, r, catalogError(err, httpx.ErrAuthorNotFound, "No such author"))
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, dto.Author{ID: a.ID, Name: a.Name, BookCount: a.BookCount})
}

// AuthorBooks is GET /api/v1/authors/{id}/books.
func (h *Catalog) AuthorBooks(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	id, err := int64Param(r, "id", httpx.ErrAuthorNotFound)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	a, err := h.Catalog.AuthorByID(r.Context(), user, id)
	if err != nil {
		httpx.WriteError(w, r, catalogError(err, httpx.ErrAuthorNotFound, "No such author"))
		return
	}

	h.Books.listFiltered(w, r, postgres.BookFilter{Authors: []string{a.Name}}, "lower(m.title)")
}

// Series is GET /api/v1/series.
func (h *Catalog) Series(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orderBy, err := page.OrderBy(postgres.SeriesSortFields, postgres.SeriesSortFields["name"])
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	list, total, err := h.Catalog.SeriesList(r.Context(), user,
		strings.TrimSpace(r.URL.Query().Get("search")), orderBy, page.Limit(), page.Offset())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out := make([]dto.Series, 0, len(list))
	for _, s := range list {
		out = append(out, dto.Series{Name: s.Name, BookCount: s.BookCount, Total: s.Total})
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// SeriesByName is GET /api/v1/series/{id}, where the id is the series name.
func (h *Catalog) SeriesByName(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	name, err := seriesNameParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	s, err := h.Catalog.SeriesByName(r.Context(), user, name)
	if err != nil {
		httpx.WriteError(w, r, catalogError(err, httpx.ErrSeriesNotFound, "No such series"))
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK,
		dto.Series{Name: s.Name, BookCount: s.BookCount, Total: s.Total})
}

// SeriesBooks is GET /api/v1/series/{id}/books.
//
// Ordered by series number rather than title: a series read in alphabetical
// order is a series read wrong. Books with no number sort last by title.
func (h *Catalog) SeriesBooks(w http.ResponseWriter, r *http.Request) {
	name, err := seriesNameParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.Books.listFiltered(w, r,
		postgres.BookFilter{Series: []string{name}},
		"m.series_number ASC NULLS LAST, lower(m.title)")
}

// Search is GET /api/v1/search?q=&limit=.
//
// A typeahead surface: it returns books directly rather than a page envelope,
// bounded by limit, because the client renders it as a dropdown and never
// paginates it.
func (h *Catalog) Search(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		httpx.WriteJSON(w, r, http.StatusOK, []dto.Book{})
		return
	}

	limit := int32(20)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := httpx.ParseLimit(raw)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		limit = n
	}

	books, _, err := h.Books.Books.List(r.Context(), user,
		postgres.BookFilter{Search: q}, "lower(m.title)", limit, 0)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out, err := h.Books.toDTOs(r.Context(), user, books)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
}

// listFiltered renders a page of books under a fixed filter, sharing the book
// list's pagination, mapping, and library scoping.
func (h *Book) listFiltered(w http.ResponseWriter, r *http.Request, filter postgres.BookFilter, defaultOrder string) {
	user := middleware.MustUser(r.Context())

	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orderBy, err := page.OrderBy(postgres.BookSortFields, defaultOrder)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	books, total, err := h.Books.List(r.Context(), user, filter, orderBy, page.Limit(), page.Offset())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out, err := h.toDTOs(r.Context(), user, books)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// seriesNameParam reads the URL-encoded series name.
func seriesNameParam(r *http.Request) (string, error) {
	raw := chi.URLParam(r, "id")
	name, err := url.PathUnescape(raw)
	if err != nil {
		return "", httpx.NewError(httpx.ErrValidationFailed, "Malformed series name")
	}
	if strings.TrimSpace(name) == "" {
		return "", httpx.NewError(httpx.ErrValidationFailed, "Series name must not be empty")
	}
	return name, nil
}

func catalogError(err error, code httpx.Code, message string) error {
	if errors.Is(err, postgres.ErrNotFound) {
		return httpx.NewError(code, message)
	}
	return err
}
