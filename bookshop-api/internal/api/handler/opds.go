package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/middleware"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/opds"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	// opdsBase is where chain 1 is mounted. Every link a feed carries is
	// root-relative to it (no PUBLIC_URL, DEC-048).
	opdsBase = "/opds"

	// opdsRandomCount is the size of the random feed.
	opdsRandomCount = 50

	// opdsMaxPage keeps page*PageSize inside the int32 offset the store takes.
	opdsMaxPage = math.MaxInt32/opds.PageSize - 1
)

// OPDSBookRepo is the book storage the feeds read.
type OPDSBookRepo interface {
	List(ctx context.Context, user *domain.User, f postgres.BookFilter, orderBy string, limit, offset int32) ([]*domain.Book, int64, error)
	Random(ctx context.Context, user *domain.User, limit int) ([]domain.Book, error)
}

// OPDSCatalogRepo is the catalog storage the feeds read.
type OPDSCatalogRepo interface {
	LatestUpdate(ctx context.Context, user *domain.User) (time.Time, error)
	Authors(ctx context.Context, user *domain.User, search, orderBy string, limit, offset int32) ([]postgres.Author, int64, error)
	AuthorByID(ctx context.Context, user *domain.User, id int64) (postgres.Author, error)
	SeriesList(ctx context.Context, user *domain.User, search, orderBy string, limit, offset int32) ([]postgres.Series, int64, error)
	SeriesByName(ctx context.Context, user *domain.User, name string) (postgres.Series, error)
	Libraries(ctx context.Context, user *domain.User) ([]postgres.LibraryCount, error)
	Formats(ctx context.Context, user *domain.User) ([]postgres.FormatCount, error)
}

// OPDS serves the chain-1 catalog feeds and media routes.
type OPDS struct {
	Books OPDSBookRepo
	// Libraries resolves the format priority that orders a book's files.
	Libraries LibraryLookup
	Catalog   OPDSCatalogRepo
	// Media serves cover and file bytes; MediaBooks resolves them through the
	// caller's visibility.
	Media      *Book
	MediaBooks OPDSMediaRepo
}

// opdsError writes a plain-text error. Chain 1 never answers in the JSON error
// shape: OPDS readers render a body they cannot parse as a failure.
func opdsError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg + "\n"))
}

// opdsInternal logs err and answers 500 without revealing it.
func opdsInternal(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "opds: request failed", "path", r.URL.Path, "error", err)
	opdsError(w, http.StatusInternalServerError, "Internal Server Error")
}

// OPDSNotFound is chain 1's handler for unmatched paths.
func OPDSNotFound(w http.ResponseWriter, _ *http.Request) {
	opdsError(w, http.StatusNotFound, "Not Found")
}

// OPDSMethodNotAllowed is chain 1's handler for methods other than GET and HEAD.
func OPDSMethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", "GET, HEAD")
	opdsError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
}

// Root is GET /opds: the navigation feed every reader starts from.
func (h *OPDS) Root(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	updated, err := h.Catalog.LatestUpdate(r.Context(), user)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}

	nav := func(slug, title, content string, kind opds.Kind) opds.Entry {
		rel := "subsection"
		if slug == "recent" {
			rel = "http://opds-spec.org/sort/new"
		}
		return opds.Entry{
			ID:      "urn:bookshop:feed:" + slug,
			Title:   title,
			Updated: updated,
			Content: content,
			Links:   []opds.Link{{Rel: rel, Href: opdsBase + "/" + slug, Type: opds.ContentType(kind)}},
		}
	}
	feed := opds.Feed{
		ID:      "urn:bookshop:feed:root",
		Title:   "BookShop",
		Updated: updated,
		Kind:    opds.Navigation,
		Links: append(feedLinks(opdsBase, opds.Navigation, false),
			opds.Link{Rel: "search", Href: opdsBase + "/search.xml", Type: "application/opensearchdescription+xml"},
			opds.Link{Rel: "search", Href: opdsBase + "/search?q={searchTerms}", Type: opds.ContentType(opds.Acquisition)},
		),
		Entries: []opds.Entry{
			nav("recent", "Recent", "Recently added books", opds.Acquisition),
			nav("books", "All books", "Every book, by title", opds.Acquisition),
			nav("authors", "Authors", "Browse by author", opds.Navigation),
			nav("series", "Series", "Browse by series", opds.Navigation),
			nav("libraries", "Libraries", "Browse by library", opds.Navigation),
			nav("formats", "Formats", "Browse by file format", opds.Navigation),
			nav("status", "My reading status", "Reading, unread and read books", opds.Navigation),
			nav("random", "Random", "Fifty books chosen at random", opds.Acquisition),
		},
	}
	renderFeed(w, r, feed)
}

// Recent is GET /opds/recent: newest additions first.
func (h *OPDS) Recent(w http.ResponseWriter, r *http.Request) {
	h.bookPage(w, r, "/recent", "urn:bookshop:feed:recent", "Recent", "b.added_at DESC")
}

// All is GET /opds/books: every visible book by title.
func (h *OPDS) All(w http.ResponseWriter, r *http.Request) {
	h.bookPage(w, r, "/books", "urn:bookshop:feed:books", "All books", "lower(m.title) ASC")
}

// Random is GET /opds/random: a fresh draw of visible books each time.
func (h *OPDS) Random(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	drawn, err := h.Books.Random(r.Context(), user, opdsRandomCount)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	books := make([]*domain.Book, len(drawn))
	for i := range drawn {
		books[i] = &drawn[i]
	}
	h.writeBooks(w, r, user, books, opds.Feed{
		ID:    "urn:bookshop:feed:random",
		Title: "Random",
		Links: feedLinks(opdsBase+"/random", opds.Acquisition, true),
	})
}

// bookPage serves one page of the visible books in the given order.
func (h *OPDS) bookPage(w http.ResponseWriter, r *http.Request, route, id, title, orderBy string) {
	user := middleware.MustUser(r.Context())
	page := opdsPage(r)

	books, total, err := h.Books.List(r.Context(), user, postgres.BookFilter{}, orderBy,
		opds.PageSize, int32(page*opds.PageSize))
	if err != nil {
		opdsInternal(w, r, err)
		return
	}

	paging := opds.NewPaging(page, int(total))
	self := opdsBase + route
	feed := opds.Feed{
		ID:     id,
		Title:  title,
		Paging: paging,
		Links:  append(feedLinks(pageHref(self, page), opds.Acquisition, true), paging.Links(self, url.Values{})...),
	}
	h.writeBooks(w, r, user, books, feed)
}

// writeBooks completes an acquisition feed with its entries and the
// deterministic updated stamp, then renders it.
func (h *OPDS) writeBooks(w http.ResponseWriter, r *http.Request, user *domain.User, books []*domain.Book, feed opds.Feed) {
	entries, err := newEntryMapper(h.Libraries, user).entries(r.Context(), books)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	updated, err := h.Catalog.LatestUpdate(r.Context(), user)
	if err != nil {
		opdsInternal(w, r, err)
		return
	}
	feed.Kind = opds.Acquisition
	feed.Updated = updated
	feed.Entries = entries
	renderFeed(w, r, feed)
}

// feedLinks are the links every feed carries: self, start and, below the
// root, up.
func feedLinks(self string, kind opds.Kind, up bool) []opds.Link {
	links := []opds.Link{
		{Rel: "self", Href: self, Type: opds.ContentType(kind)},
		{Rel: "start", Href: opdsBase, Type: opds.ContentType(opds.Navigation)},
	}
	if up {
		links = append(links, opds.Link{Rel: "up", Href: opdsBase, Type: opds.ContentType(opds.Navigation)})
	}
	return links
}

// pageHref is the self link of a page: the bare path for the first page.
func pageHref(path string, page int) string {
	if page == 0 {
		return path
	}
	return path + "?page=" + strconv.Itoa(page)
}

// opdsPage reads the 0-based page parameter. A missing, malformed or negative
// value is page 0 (A9); one too large for the store's offset is clamped, which
// still yields an empty feed with the right totals.
func opdsPage(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("page"))
	switch {
	case err != nil || n < 0:
		return 0
	case n > opdsMaxPage:
		return opdsMaxPage
	}
	return n
}

// renderFeed writes a feed with its content type and a weak ETag over the
// rendered body. The body holds only what the caller may see, so the tag is
// per user by construction (FR-026). A matching If-None-Match gets 304.
func renderFeed(w http.ResponseWriter, r *http.Request, feed opds.Feed) {
	body, err := opds.RenderAtom(feed)
	if err != nil {
		opdsInternal(w, r, fmt.Errorf("render feed: %w", err))
		return
	}
	sum := sha256.Sum256(body)
	etag := `W/"` + hex.EncodeToString(sum[:])[:32] + `"`

	h := w.Header()
	h.Set("Content-Type", opds.ContentType(feed.Kind)+"; charset=utf-8")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", etag)
	h.Set("X-Content-Type-Options", "nosniff")

	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// etagMatches is the weak comparison of RFC 9110 against an If-None-Match
// list: "*" matches anything, and the W/ prefix is ignored on both sides.
func etagMatches(header, etag string) bool {
	want := strings.TrimPrefix(etag, "W/")
	for candidate := range strings.SplitSeq(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == want {
			return true
		}
	}
	return false
}
