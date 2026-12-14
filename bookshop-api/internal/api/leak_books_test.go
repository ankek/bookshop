package api_test

// T019: GET /api/v1/books and everything that is a view of it: the list, search,
// every filter and sort, the reading-status filters, recently added, paging and
// the keeper's own resource (NFR-001, FR-021, FR-039; CHK404, CHK405, CHK411).
//
// There is no REST route for "random", publishers, categories or tags; those
// reach the book list as the publisher sort, the category filter and the
// book's own tags and categories, and OPDS serves "random" (leak_opds_test.go).

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func leakQ(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v
}

type leakCase struct {
	name  string
	q     url.Values
	admin bool // asks about library B, which the manager is not assigned
	pred  func(user string, r *leakRow) bool
}

func (w *leakWorld) listCases() []leakCase {
	author := func(names ...string) func(string, *leakRow) bool {
		return func(_ string, r *leakRow) bool {
			for _, n := range names {
				if hasFold(r.authors, n) {
					return true
				}
			}
			return false
		}
	}
	status := func(want ...string) func(string, *leakRow) bool {
		return func(u string, r *leakRow) bool { return slices.Contains(want, w.statusOf(u, r)) }
	}
	maxScore := func(n int) func(string, *leakRow) bool {
		return func(_ string, r *leakRow) bool { return r.score > 0 && r.score <= n }
	}
	search := func(q string) func(string, *leakRow) bool {
		return func(_ string, r *leakRow) bool { return matchesSearch(r, q) }
	}
	libA, libB := strconv.FormatInt(w.libA, 10), strconv.FormatInt(w.libB, 10)
	return []leakCase{
		{name: "no filter", pred: func(string, *leakRow) bool { return true }},
		{name: "library A", q: leakQ("libraryId", libA), pred: func(_ string, r *leakRow) bool { return r.lib == w.libA }},
		{name: "library B", q: leakQ("libraryId", libB), admin: true, pred: func(_ string, r *leakRow) bool { return r.lib == w.libB }},
		{name: "author shared with a hidden copy", q: leakQ("author", "Leak Author"), pred: author("Leak Author")},
		{name: "author only a hidden copy has", q: leakQ("author", "Ghost Author One"), pred: author("Ghost Author One")},
		{name: "second ghost author", q: leakQ("author", "Ghost Author Two"), pred: author("Ghost Author Two")},
		{name: "author on three books", q: leakQ("author", "Shared Author"), pred: author("Shared Author")},
		{name: "two authors ORed", q: leakQ("author", "Leak Author", "author", "Vee Author"), pred: author("Leak Author", "Vee Author")},
		{name: "series shared with a hidden copy", q: leakQ("series", "Leak Series"),
			pred: func(_ string, r *leakRow) bool { return r.series == "Leak Series" }},
		{name: "series only a hidden copy has", q: leakQ("series", "Ghost Series"),
			pred: func(_ string, r *leakRow) bool { return r.series == "Ghost Series" }},
		{name: "category shared with a hidden copy", q: leakQ("category", "Leak Cat"),
			pred: func(_ string, r *leakRow) bool { return hasFold(r.cats, "Leak Cat") }},
		{name: "category only a hidden copy has", q: leakQ("category", "Ghost Cat"),
			pred: func(_ string, r *leakRow) bool { return hasFold(r.cats, "Ghost Cat") }},
		{name: "language shared with a hidden copy", q: leakQ("language", "en"),
			pred: func(_ string, r *leakRow) bool { return r.language == "en" }},
		{name: "language only a hidden copy has", q: leakQ("language", "gg"),
			pred: func(_ string, r *leakRow) bool { return r.language == "gg" }},
		{name: "format EPUB", q: leakQ("format", "EPUB"), pred: func(_ string, r *leakRow) bool { return hasFormat(r, "EPUB") }},
		{name: "format CBX", q: leakQ("format", "CBX"), pred: func(_ string, r *leakRow) bool { return hasFormat(r, "CBX") }},
		{name: "format PDF only a hidden copy has", q: leakQ("format", "PDF"), pred: func(_ string, r *leakRow) bool { return hasFormat(r, "PDF") }},
		{name: "format FB2 in a zip only a hidden copy has", q: leakQ("format", "FB2"), pred: func(_ string, r *leakRow) bool { return hasFormat(r, "FB2") }},
		{name: "readStatus READING", q: leakQ("readStatus", "READING"), pred: status("READING")},
		{name: "readStatus READ", q: leakQ("readStatus", "READ"), pred: status("READ")},
		{name: "readStatus UNREAD", q: leakQ("readStatus", "UNREAD"), pred: status("UNREAD")},
		{name: "readStatus READING and READ", q: leakQ("readStatus", "READING", "readStatus", "READ"), pred: status("READING", "READ")},
		{name: "matchScoreMax 50", q: leakQ("matchScoreMax", "50"), pred: maxScore(50)},
		{name: "matchScoreMax 20", q: leakQ("matchScoreMax", "20"), pred: maxScore(20)},
		{name: "search a shared title", q: leakQ("search", "Leak Keeper"), pred: search("Leak Keeper")},
		{name: "search a word every title has", q: leakQ("search", "Leak"), pred: search("Leak")},
		{name: "search an author only a hidden copy has", q: leakQ("search", "Ghost"), pred: search("Ghost")},
		{name: "library A and author", q: leakQ("libraryId", libA, "author", "Shared Author"),
			pred: func(_ string, r *leakRow) bool { return r.lib == w.libA && hasFold(r.authors, "Shared Author") }},
		{name: "format PDF and readStatus READING", q: leakQ("format", "PDF", "readStatus", "READING"),
			pred: func(u string, r *leakRow) bool { return hasFormat(r, "PDF") && w.statusOf(u, r) == "READING" }},
	}
}

// checkBooksList is the whole GET /books surface.
func (w *leakWorld) checkBooksList(t *testing.T) {
	t.Helper()
	const path = "/api/v1/books"

	t.Run("list per caller", func(t *testing.T) {
		for _, u := range leakUsers {
			w.wantPage(t, u+" GET /books", w.listBooks(t, u, path, nil), w.idsWhere(u, nil))
		}
	})

	for _, u := range []string{"admin", "mgr"} {
		for _, c := range w.listCases() {
			if c.admin && u != "admin" {
				continue
			}
			t.Run("filter/"+u+"/"+c.name, func(t *testing.T) {
				want := w.idsWhere(u, func(r *leakRow) bool { return c.pred(u, r) })
				w.wantPage(t, u+" GET /books?"+c.q.Encode(), w.listBooks(t, u, path, c.q), want)
			})
		}
	}

	// Every sort key, both directions: the same set, the same total.
	keys := make([]string, 0, len(postgres.BookSortFields))
	for k := range postgres.BookSortFields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		for _, dir := range []string{"asc", "desc"} {
			t.Run("sort/"+k+"/"+dir, func(t *testing.T) {
				q := leakQ("sort", k+","+dir)
				w.wantPage(t, "admin GET /books?"+q.Encode(), w.listBooks(t, "admin", path, q), w.idsWhere("admin", nil))
			})
		}
	}

	// Recently added: the newest visible row leads; a hidden copy is newer than
	// every visible book and has the newest updated_at as well.
	t.Run("recently added", func(t *testing.T) {
		var newest int64
		for _, r := range w.seen("admin") {
			newest = max(newest, r.id)
		}
		for _, k := range []string{"addedAt", "updatedAt"} {
			q := leakQ("sort", k+",desc", "size", "1")
			pg := w.listBooks(t, "admin", path, q)
			w.noHiddenIDs(t, "admin GET /books?"+q.Encode(), pg.ids)
			if k == "addedAt" && (len(pg.ids) != 1 || pg.ids[0] != newest) {
				t.Errorf("recently added leads with %v, want the newest visible book %s", pg.ids, w.name(newest))
			}
			if pg.total != int64(len(w.seen("admin"))) {
				t.Errorf("%s total = %d, want %d", q.Encode(), pg.total, len(w.seen("admin")))
			}
		}
	})

	// Walking the pages visits every visible book once and nothing else.
	t.Run("paging", func(t *testing.T) {
		var got []int64
		for page := range 10 {
			q := leakQ("size", "2", "page", strconv.Itoa(page), "sort", "title,asc")
			pg := w.listBooks(t, "admin", path, q)
			if pg.total != int64(len(w.seen("admin"))) {
				t.Errorf("page %d total = %d, want %d", page, pg.total, len(w.seen("admin")))
			}
			if len(pg.ids) == 0 {
				break
			}
			got = append(got, pg.ids...)
		}
		w.wantIDs(t, "admin paged GET /books", got, w.idsWhere("admin", nil))
		if len(slices.Compact(sortedIDs(got...))) != len(got) {
			t.Errorf("paged GET /books repeats a book: %v", got)
		}
	})

	t.Run("keeper resource", w.checkKeeperResource)
}

// checkKeeperResource: the keeper's own book resource carries nothing of its
// hidden copies but their number (A5, FR-039).
func (w *leakWorld) checkKeeperResource(t *testing.T) {
	k := w.byName["K"]
	if k.deleted {
		return
	}
	book := w.s.raw(w.s.expect(w.s.do(http.MethodGet, "/api/v1/books/"+strconv.FormatInt(k.id, 10), nil), http.StatusOK))
	if book["hiddenCopyCount"] != float64(len(w.hiddenRows())) {
		t.Errorf("keeper hiddenCopyCount = %v, want %d", book["hiddenCopyCount"], len(w.hiddenRows()))
	}
	md, _ := book["metadata"].(map[string]any)
	strs := func(v any) []string {
		var out []string
		for _, x := range v.([]any) {
			out = append(out, x.(string))
		}
		slices.Sort(out)
		return out
	}
	if got := strs(md["tags"]); !slices.Equal(got, []string{"leak-tag"}) {
		t.Errorf("keeper tags = %v, want [leak-tag] (a hidden copy's tags must not reach it)", got)
	}
	if got := strs(md["categories"]); !slices.Equal(got, []string{"Leak Cat"}) {
		t.Errorf("keeper categories = %v, want [Leak Cat]", got)
	}
	if got := strs(md["authors"]); !slices.Equal(got, []string{"Leak Author", "Shared Author"}) {
		t.Errorf("keeper authors = %v, want its own two", got)
	}
	// FR-039: the hidden copies were READING and READ; the keeper has no
	// status of its own and must read like any book without one.
	v2 := w.s.raw(w.s.expect(w.s.do(http.MethodGet, "/api/v1/books/"+strconv.FormatInt(w.id("V2"), 10), nil), http.StatusOK))
	if book["readStatus"] != v2["readStatus"] {
		t.Errorf("keeper readStatus = %v, want %v like a book without a status (a hidden copy's status leaked)",
			book["readStatus"], v2["readStatus"])
	}
}

// TestLeakBooksList: GET /books, search, every filter and sort, the
// reading-status filters, recently added and paging, for every role.
func TestLeakBooksList(t *testing.T) {
	w := newLeakWorld(t)
	w.hide()
	w.checkBooksList(t)
}

// TestLeakKeeperSoftDeleted is the CHK414 variant: the keeper is soft-deleted
// and its copies stay hidden, so none of the three books is visible through
// any path. It runs the list, catalog, per-book, OPDS and count groups against
// that state.
func TestLeakKeeperSoftDeleted(t *testing.T) {
	w := newLeakWorld(t)
	w.hide()
	w.softDeleteKeeper()
	t.Run("books list", w.checkBooksList)
	t.Run("catalog", w.checkCatalog)
	t.Run("per-book routes", w.checkPerBook)
	t.Run("opds", w.checkOPDS)
	t.Run("counts and health", w.checkCounts)
}
