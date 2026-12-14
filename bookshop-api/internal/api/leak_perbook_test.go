package api_test

// T019: every per-book route answers a hidden copy exactly like a book that
// never existed: 404 BOOK_NOT_FOUND, the same body, for every caller, and the
// request has no effect (FR-023, CHK404, CHK407, CHK408, CHK410, CHK411).
//
// The copies endpoint and the download through the keeper (FR-030, FR-031) are
// the allowed way to a hidden copy and are not built yet (T027); POST
// /books/{id}/keeper is a duplicates endpoint (A17). Neither is asserted here.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type leakRoute struct {
	name   string
	method string
	path   func(id, file int64) string
	body   any
}

func leakBookRoutes() []leakRoute {
	book := func(suffix string) func(id, file int64) string {
		return func(id, _ int64) string { return fmt.Sprintf("/api/v1/books/%d%s", id, suffix) }
	}
	return []leakRoute{
		{name: "get", method: http.MethodGet, path: book("")},
		{name: "cover-token", method: http.MethodGet, path: book("/cover-token")},
		{name: "download", method: http.MethodGet, path: book("/download")},
		{name: "file download", method: http.MethodGet, path: func(id, file int64) string {
			return fmt.Sprintf("/api/v1/books/%d/files/%d/download", id, file)
		}},
		{name: "read-status", method: http.MethodPut, path: book("/read-status"), body: map[string]any{"status": "READ"}},
		{name: "delete", method: http.MethodDelete, path: book("")},
		{name: "metadata edit", method: http.MethodPut, path: book("/metadata"), body: map[string]any{"publisher": "Leak Edit"}},
		{name: "metadata candidates", method: http.MethodPost, path: book("/metadata/candidates"), body: map[string]any{}},
		{name: "cover upload", method: http.MethodPost, path: book("/cover")},
		{name: "cover fetch", method: http.MethodPost, path: book("/cover/fetch"),
			body: map[string]any{"url": "http://127.0.0.1:1/cover.png"}},
		{name: "cover generate", method: http.MethodPost, path: book("/cover/generate")},
	}
}

func (w *leakWorld) checkPerBook(t *testing.T) {
	t.Helper()
	ids := w.unreachable()
	files := map[int64]int64{}
	for _, id := range ids {
		files[id] = w.fileOf(w.nameOf(id))
	}
	for _, u := range leakUsers {
		for _, rt := range leakBookRoutes() {
			t.Run(u+"/"+rt.name, func(t *testing.T) {
				never := w.do(u, rt.method, rt.path(leakNeverID, leakNeverID), rt.body)
				// The callers with the permission and the library are told 404;
				// the others whatever a never-existing id gets (403 or 404).
				want := 0
				if u == "admin" || u == "mgr" {
					want = http.StatusNotFound
				}
				for _, id := range ids {
					got := w.do(u, rt.method, rt.path(id, files[id]), rt.body)
					sameShape(t, fmt.Sprintf("%s %s %s of %s", u, rt.method, rt.path(id, files[id]), w.name(id)),
						got, never, want, []string{fmt.Sprint(id), fmt.Sprint(files[id])},
						[]string{fmt.Sprint(leakNeverID)})
					if rt.name == "get" && want == http.StatusNotFound && !strings.Contains(got.Body.String(), "BOOK_NOT_FOUND") {
						t.Errorf("%s GET /books/%s = %s, want code BOOK_NOT_FOUND (FR-023)", u, w.name(id), got.Body)
					}
				}
			})
		}
	}

	t.Run("cover by token", func(t *testing.T) {
		// A cover token minted while the book was still visible: the route must
		// answer the hidden copy like a soft-deleted book.
		anon := &server{t: w.t, handler: w.s.handler, root: w.s.root}
		get := func(name string) *httptest.ResponseRecorder {
			return anon.do(http.MethodGet, fmt.Sprintf("/api/v1/media/book/%d/cover?token=%s", w.id(name), w.tokens[name]), nil)
		}
		ref := get("D1")
		if ref.Code != http.StatusNotFound {
			t.Fatalf("cover of a soft-deleted book = %d %s, want 404 (the reference answer is wrong)", ref.Code, ref.Body)
		}
		for _, id := range ids {
			name := w.nameOf(id)
			sameShape(t, "GET /media/book/"+name+"/cover", get(name), ref, http.StatusNotFound,
				[]string{fmt.Sprint(id)}, []string{fmt.Sprint(w.id("D1"))})
		}
	})

	t.Run("no effect", func(t *testing.T) {
		ctx := context.Background()
		for _, id := range ids {
			name := w.nameOf(id)
			if w.byName[name].hidden {
				if n := w.queryInt(`SELECT count(*) FROM books WHERE id = $1 AND NOT deleted AND duplicate_of = $2`,
					id, w.id("K")); n != 1 {
					t.Errorf("%s is no longer a live hidden copy of K after the per-book routes ran", w.name(id))
				}
			}
			if n := w.queryInt(`SELECT count(*) FROM book_metadata WHERE book_id = $1 AND publisher = 'Leak Edit'`, id); n != 0 {
				t.Errorf("PUT /books/%s/metadata edited a book that is not visible", w.name(id))
			}
		}
		// The administrator's READING status of C1 must survive PUT read-status
		// READ, and no other user gained a row for a hidden copy.
		if c1 := w.byName["C1"]; c1.hidden {
			var status string
			if err := w.s.pool.QueryRow(ctx, `SELECT status FROM user_book_status WHERE user_id = $1 AND book_id = $2`,
				w.users["admin"], c1.id).Scan(&status); err != nil || status != "READING" {
				t.Errorf("admin status of C1 = %q (%v), want READING untouched", status, err)
			}
		}
		for _, id := range ids {
			if n := w.queryInt(`SELECT count(*) FROM user_book_status WHERE book_id = $1 AND user_id <> $2`,
				id, w.users["admin"]); n != 0 {
				t.Errorf("PUT read-status wrote %d status rows for %s", n, w.name(id))
			}
		}
	})
}

// TestLeakPerBookRoutes: GET/PUT/DELETE/POST on a hidden copy's id, for every
// role: 404 identical to a never-existing id.
func TestLeakPerBookRoutes(t *testing.T) {
	w := newLeakWorld(t)
	w.hide()
	w.checkPerBook(t)
}
