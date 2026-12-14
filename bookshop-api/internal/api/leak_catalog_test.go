package api_test

// T019: the catalog browse routes: authors (list, one, its books), series
// (list, one, its books) and the typeahead search, with their counts
// (NFR-001, FR-021, FR-039; CHK404, CHK405, CHK410).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

// catalogCounts decodes a page of {name, bookCount} items.
func (w *leakWorld) catalogCounts(t *testing.T, user, path string) (map[string]int, int64) {
	t.Helper()
	var body struct {
		Content []struct {
			Name      string `json:"name"`
			BookCount int    `json:"bookCount"`
		} `json:"content"`
		Total int64 `json:"totalElements"`
	}
	w.decodeBody(t, w.expectOK(t, user, path), &body)
	counts := map[string]int{}
	for _, c := range body.Content {
		counts[c.Name] = c.BookCount
	}
	return counts, body.Total
}

func (w *leakWorld) authorID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := w.s.pool.QueryRow(context.Background(), `SELECT id FROM authors WHERE name = $1`, name).Scan(&id); err != nil {
		t.Fatalf("author %q is not in the database: %v", name, err)
	}
	return id
}

func (w *leakWorld) checkCatalog(t *testing.T) {
	t.Helper()

	t.Run("authors list and counts", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr", "other"} {
			want := w.authorCounts(u)
			for _, sort := range []string{"name,asc", "bookCount,desc", "bookCount,asc"} {
				path := "/api/v1/authors?size=100&sort=" + url.QueryEscape(sort)
				got, total := w.catalogCounts(t, u, path)
				wantCounts(t, u+" GET "+path, got, want)
				if total != int64(len(want)) {
					t.Errorf("%s GET %s total = %d, want %d authors", u, path, total, len(want))
				}
			}
			got, total := w.catalogCounts(t, u, "/api/v1/authors?size=100&search=ghost")
			if len(got) != 0 || total != 0 {
				t.Errorf("%s GET /authors?search=ghost = %v total %d, want none (only hidden copies have a Ghost author)", u, got, total)
			}
		}
	})

	t.Run("one author and its books", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr"} {
			for _, name := range w.universe(func(r *leakRow) []string { return r.authors }) {
				id := w.authorID(t, name)
				rows := w.where(u, func(r *leakRow) bool { return hasFold(r.authors, name) })
				one := func(x int64) string { return "/api/v1/authors/" + strconv.FormatInt(x, 10) }
				books := func(x int64) string { return one(x) + "/books?size=100" }
				if len(rows) == 0 {
					// No visible book: the author reads as absent, exactly like an unknown id.
					for _, p := range []func(int64) string{one, books} {
						w.sameAsNever(t, u+" GET "+p(id), []int64{id}, http.StatusNotFound, func(x int64) *httptest.ResponseRecorder {
							return w.do(u, http.MethodGet, p(x), nil)
						})
					}
					continue
				}
				var a struct {
					BookCount int `json:"bookCount"`
				}
				w.decodeBody(t, w.expectOK(t, u, one(id)), &a)
				if a.BookCount != len(rows) {
					t.Errorf("%s GET %s bookCount = %d, want %d (author %q)", u, one(id), a.BookCount, len(rows), name)
				}
				pg := w.pageOf(t, w.do(u, http.MethodGet, books(id), nil), u+" GET "+books(id))
				w.wantPage(t, u+" GET "+books(id), pg, rowIDs(rows))
			}
		}
	})

	t.Run("series list and counts", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr", "other"} {
			want := w.seriesCounts(u)
			for _, sort := range []string{"name,asc", "bookCount,desc"} {
				path := "/api/v1/series?size=100&sort=" + url.QueryEscape(sort)
				got, total := w.catalogCounts(t, u, path)
				wantCounts(t, u+" GET "+path, got, want)
				if total != int64(len(want)) {
					t.Errorf("%s GET %s total = %d, want %d series", u, path, total, len(want))
				}
			}
		}
	})

	t.Run("one series and its books", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr"} {
			for _, name := range w.universe(func(r *leakRow) []string { return []string{r.series} }) {
				rows := w.where(u, func(r *leakRow) bool { return r.series == name })
				one := "/api/v1/series/" + url.PathEscape(name)
				neverOne := "/api/v1/series/" + url.PathEscape(leakNeverName)
				if len(rows) == 0 {
					// The series resource is 404; its book list is an empty page, as it is for a
					// series that never existed.
					sameShape(t, u+" GET "+one, w.do(u, http.MethodGet, one, nil),
						w.do(u, http.MethodGet, neverOne, nil), http.StatusNotFound,
						[]string{name}, []string{leakNeverName})
					books := one + "/books?size=100"
					sameShape(t, u+" GET "+books, w.do(u, http.MethodGet, books, nil),
						w.do(u, http.MethodGet, neverOne+"/books?size=100", nil), http.StatusOK,
						[]string{name}, []string{leakNeverName})
					w.wantPage(t, u+" GET "+books, w.pageOf(t, w.do(u, http.MethodGet, books, nil), books), nil)
					continue
				}
				var s struct {
					BookCount int `json:"bookCount"`
				}
				w.decodeBody(t, w.expectOK(t, u, one), &s)
				if s.BookCount != len(rows) {
					t.Errorf("%s GET %s bookCount = %d, want %d", u, one, s.BookCount, len(rows))
				}
				books := one + "/books?size=100"
				w.wantPage(t, u+" GET "+books, w.pageOf(t, w.do(u, http.MethodGet, books, nil), books), rowIDs(rows))
			}
		}
	})

	t.Run("typeahead search", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr", "other"} {
			for _, q := range []string{"Leak Keeper", "Leak", "Ghost", "Ghost Author One"} {
				path := "/api/v1/search?q=" + url.QueryEscape(q)
				var books []struct {
					ID int64 `json:"id"`
				}
				w.decodeBody(t, w.expectOK(t, u, path), &books)
				var got []int64
				for _, b := range books {
					got = append(got, b.ID)
				}
				w.wantIDs(t, u+" GET "+path, got, w.idsWhere(u, func(r *leakRow) bool { return matchesSearch(r, q) }))
			}
		}
	})
}

// TestLeakCatalog: authors, series and search with their counts.
func TestLeakCatalog(t *testing.T) {
	w := newLeakWorld(t)
	w.hide()
	w.checkCatalog(t)
}
