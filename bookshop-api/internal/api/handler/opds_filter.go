package handler

import (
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

const (
	// opdsMaxQueryRunes caps a search query (A25).
	opdsMaxQueryRunes = 200

	opdsSearchDescriptionType = "application/opensearchdescription+xml"
)

// opdsStatuses are the three reading statuses, in the order the feed lists
// them. The values are the REST API's.
var opdsStatuses = []struct {
	value, title, content string
}{
	{string(postgres.ReadStatusReading), "Reading", "Books I am reading"},
	{string(postgres.ReadStatusUnread), "Unread", "Books I have not started"},
	{string(postgres.ReadStatusRead), "Read", "Books I have finished"},
}

// LibraryList is GET /opds/libraries: the libraries assigned to the
// caller (every library for an administrator) with the caller's counts.
func (h *OPDS) LibraryList(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	libraries, err := h.Catalog.Libraries(r.Context(), user)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	entries := make([]opds.Entry, len(libraries))
	for i, l := range libraries {
		id := strconv.FormatInt(l.ID, 10)
		entries[i] = opds.Entry{
			ID:      "urn:bookshop:library:" + id,
			Title:   l.Name,
			Content: opdsBookCount(l.BookCount),
			Links: []opds.Link{{
				Rel:  "subsection",
				Href: opdsBase + "/libraries/" + id,
				Type: opds.ContentType(opds.Acquisition),
			}},
		}
	}
	h.writeNavigation(w, r, user, "/libraries", "urn:bookshop:feed:libraries", "Libraries", 0, len(entries), entries)
}

// LibraryBooks is GET /opds/libraries/{id}: one library's visible
// books. A library the caller is not assigned to is indistinguishable from one
// that does not exist: 404.
func (h *OPDS) LibraryBooks(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		OPDSNotFound(w, r)
		return
	}
	libraries, err := h.Catalog.Libraries(r.Context(), user)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	for _, l := range libraries {
		if l.ID != id {
			continue
		}
		sid := strconv.FormatInt(id, 10)
		h.browseBooks(w, r, user, postgres.BookFilter{LibraryIDs: []int64{id}},
			"/libraries/"+sid, "urn:bookshop:feed:libraries:"+sid, l.Name)
		return
	}
	OPDSNotFound(w, r)
}

// Formats is GET /opds/formats: the file formats present in the
// caller's visible books, with the caller's counts.
func (h *OPDS) Formats(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	formats, err := h.Catalog.Formats(r.Context(), user)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	entries := make([]opds.Entry, len(formats))
	for i, f := range formats {
		entries[i] = opds.Entry{
			ID:      "urn:bookshop:format:" + string(f.Format),
			Title:   string(f.Format),
			Content: opdsBookCount(f.BookCount),
			Links: []opds.Link{{
				Rel:  "subsection",
				Href: opdsBase + "/formats/" + url.PathEscape(string(f.Format)),
				Type: opds.ContentType(opds.Acquisition),
			}},
		}
	}
	h.writeNavigation(w, r, user, "/formats", "urn:bookshop:feed:formats", "Formats", 0, len(entries), entries)
}

// FormatBooks is GET /opds/formats/{type}: the visible books with a
// present file of that format. The type is matched case-insensitively; one the
// caller has no book in, and an unknown one, is 404 (A20).
func (h *OPDS) FormatBooks(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	want, err := url.PathUnescape(chi.URLParam(r, "type"))
	if err != nil {
		OPDSNotFound(w, r)
		return
	}
	formats, err := h.Catalog.Formats(r.Context(), user)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	for _, f := range formats {
		if !strings.EqualFold(string(f.Format), strings.TrimSpace(want)) {
			continue
		}
		name := string(f.Format)
		h.browseBooks(w, r, user, postgres.BookFilter{Formats: []domain.FileType{f.Format}},
			"/formats/"+url.PathEscape(name), "urn:bookshop:feed:formats:"+name, name)
		return
	}
	OPDSNotFound(w, r)
}

// Statuses is GET /opds/status: the three reading statuses.
func (h *OPDS) Statuses(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	entries := make([]opds.Entry, len(opdsStatuses))
	for i, s := range opdsStatuses {
		entries[i] = opds.Entry{
			ID:      "urn:bookshop:status:" + s.value,
			Title:   s.title,
			Content: s.content,
			Links: []opds.Link{{
				Rel:  "subsection",
				Href: opdsBase + "/status/" + s.value,
				Type: opds.ContentType(opds.Acquisition),
			}},
		}
	}
	h.writeNavigation(w, r, user, "/status", "urn:bookshop:feed:status", "My reading status", 0, len(entries), entries)
}

// StatusBooks is GET /opds/status/{status}: the caller's own books in
// that reading status, by title. Any other value is 404.
func (h *OPDS) StatusBooks(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	value := chi.URLParam(r, "status")
	for _, s := range opdsStatuses {
		if s.value != value {
			continue
		}
		page := opdsPage(r)
		books, total, err := h.Books.List(r.Context(), user, postgres.BookFilter{ReadStatus: []string{value}},
			"lower(m.title) ASC", opds.PageSize, int32(page*opds.PageSize))
		if err != nil {
			opdsInternal(w, r, err)
			return
		}
		paging := opds.NewPaging(page, int(total))
		self := opdsBase + "/status/" + value
		h.writeBooks(w, r, user, books, opds.Feed{
			ID:     "urn:bookshop:feed:status:" + value,
			Title:  s.title,
			Paging: paging,
			Links:  append(feedLinks(pageHref(self, page), opds.Acquisition, true), paging.Links(self, url.Values{})...),
		})
		return
	}
	OPDSNotFound(w, r)
}

// SearchDescription is GET /opds/search.xml: the OpenSearch document.
func (h *OPDS) SearchDescription(w http.ResponseWriter, r *http.Request) {
	body, err := opds.RenderOpenSearch(opdsBase)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", opdsSearchDescriptionType+"; charset=utf-8")
	hd.Set("Cache-Control", "private, no-cache")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// Search is GET /opds/search?q=&page=: the REST search over the
// caller's visible books, by title. The query is trimmed and capped; an empty
// one is an empty feed, not an error (A25).
func (h *OPDS) Search(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	page := opdsPage(r)
	q := opdsQuery(r.URL.Query().Get("q"))

	var (
		books []*domain.Book
		total int64
	)
	if q != "" {
		var err error
		books, total, err = h.Books.List(r.Context(), user, postgres.BookFilter{Search: q},
			"lower(m.title) ASC", opds.PageSize, int32(page*opds.PageSize))
		if err != nil {
			opdsInternal(w, r, err)
			return
		}
	}

	paging := opds.NewPaging(page, int(total))
	self := opdsBase + "/search"
	query := url.Values{"q": {q}}
	selfLink := self
	if q != "" {
		selfLink = self + "?" + query.Encode()
		if page > 0 {
			selfLink += "&page=" + strconv.Itoa(page)
		}
	}
	h.writeBooks(w, r, user, books, opds.Feed{
		ID:     "urn:bookshop:feed:search",
		Title:  "Search",
		Paging: paging,
		Links:  append(feedLinks(selfLink, opds.Acquisition, true), paging.Links(self, query)...),
	})
}

// opdsQuery trims a search query and cuts it to opdsMaxQueryRunes runes.
func opdsQuery(q string) string {
	q = strings.TrimSpace(q)
	if r := []rune(q); len(r) > opdsMaxQueryRunes {
		q = strings.TrimSpace(string(r[:opdsMaxQueryRunes]))
	}
	return q
}
