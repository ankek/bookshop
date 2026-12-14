package api_test

// T019: chain 1, OPDS: root, navigation feeds and their counts, the acquisition
// feeds, search, random, and the single-entry routes (cover, thumbnail,
// download) for a hidden copy (FR-021, NFR-001, CHK404, CHK405; Q29: OPDS never
// serves a hidden copy). Feeds are asked through the real router with Basic
// credentials, as an e-reader does.

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	leakFeedBook   = regexp.MustCompile(`urn:bookshop:book:(\d+)`)
	leakBookLink   = regexp.MustCompile(`(/books/|urn:bookshop:book:|/files/)(\d+)`)
	leakNavCount   = regexp.MustCompile(`^(\d+) books?`)
	leakFeedUpdate = regexp.MustCompile(`<updated>([^<]*)</updated>`)
)

func (w *leakWorld) opdsGet(user, path string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.ops.routerReq(http.MethodGet, opdsPath+path, basic(user, w.secrets[user]))
}

// noHiddenText fails when a feed body links, names or mentions anything of a
// book the caller must not see: its id, one of its file ids, or a value only a
// hidden copy has.
func (w *leakWorld) noHiddenText(t *testing.T, what, body string, values bool) {
	t.Helper()
	gone := map[string]bool{}
	for _, id := range w.unreachable() {
		gone[strconv.FormatInt(id, 10)] = true
		rows, err := w.s.pool.Query(t.Context(), `SELECT id FROM book_files WHERE book_id = $1`, id)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var f int64
			if err := rows.Scan(&f); err != nil {
				t.Fatal(err)
			}
			gone["f"+strconv.FormatInt(f, 10)] = true
		}
		rows.Close()
	}
	for _, m := range leakBookLink.FindAllStringSubmatch(body, -1) {
		key := m[2]
		if m[1] == "/files/" {
			key = "f" + m[2]
		}
		if gone[key] {
			t.Errorf("%s leaks %s%s", what, m[1], m[2])
		}
	}
	if values && strings.Contains(strings.ToLower(body), "ghost") {
		t.Errorf("%s mentions a value only a hidden copy has (ghost):\n%s", what, body)
	}
}

// opdsFeed fetches a feed, requires 200 Atom and scans it for hidden values.
func (w *leakWorld) opdsFeed(t *testing.T, user, path string) isoFeed {
	t.Helper()
	rec := w.opdsGet(user, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s GET %s%s = %d %q, want 200", user, opdsPath, path, rec.Code, rec.Body)
	}
	var fd isoFeed
	if err := xml.Unmarshal(rec.Body.Bytes(), &fd); err != nil {
		t.Fatalf("%s GET %s%s is not Atom: %v\n%s", user, opdsPath, path, err, rec.Body)
	}
	fd.raw = rec.Body.String()
	// A search feed echoes the query, so the value check does not apply to it.
	w.noHiddenText(t, user+" GET "+opdsPath+path, fd.raw, !strings.HasPrefix(path, "/search"))
	return fd
}

func (fd isoFeed) bookIDs() []int64 {
	var out []int64
	for _, e := range fd.Entries {
		if m := leakFeedBook.FindStringSubmatch(e.ID); m != nil {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			out = append(out, id)
		}
	}
	return out
}

// navCounts reads "title -> N books" from a navigation feed.
func (fd isoFeed) navCounts() map[string]int {
	out := map[string]int{}
	for _, e := range fd.Entries {
		if m := leakNavCount.FindStringSubmatch(strings.TrimSpace(e.Content)); m != nil {
			out[e.Title], _ = strconv.Atoi(m[1])
		}
	}
	return out
}

// wantBooksFeed asserts the acquisition feed carries exactly the rows.
func (w *leakWorld) wantBooksFeed(t *testing.T, what string, fd isoFeed, rows []*leakRow) {
	t.Helper()
	w.wantIDs(t, what, fd.bookIDs(), rowIDs(rows))
	if len(fd.Entries) != len(rows) {
		t.Errorf("%s has %d entries, want %d", what, len(fd.Entries), len(rows))
	}
}

// opdsSameAsNever compares a feed path with its twin for an id or name that
// never existed: the same plain-text 404.
func (w *leakWorld) opdsSameAsNever(t *testing.T, user, what string, mk func(subject string) string, subject, never string) {
	t.Helper()
	sameShape(t, user+" GET "+opdsPath+mk(subject), w.opdsGet(user, mk(subject)), w.opdsGet(user, mk(never)),
		http.StatusNotFound, []string{subject}, []string{never})
}

func (w *leakWorld) checkOPDS(t *testing.T) {
	t.Helper()
	libName := map[int64]string{w.libA: "Dup", w.libB: "Leak Other"}

	for _, u := range []string{"admin", "mgr", "other"} {
		all := w.where(u, nil)

		t.Run(u+"/root", func(t *testing.T) {
			fd := w.opdsFeed(t, u, "/")
			if len(fd.Entries) != 8 {
				t.Errorf("%s OPDS root has %d entries, want the 8 navigation entries", u, len(fd.Entries))
			}
			// The catalog's updated stamp comes from visible books only: the hidden
			// copies were given an updated_at in 2099.
			if m := leakFeedUpdate.FindStringSubmatch(fd.raw); m == nil || strings.HasPrefix(m[1], "2099") {
				t.Errorf("%s OPDS root <updated> = %v, want the newest visible book's stamp, not a hidden copy's (2099)", u, m)
			}
		})

		t.Run(u+"/books and recent", func(t *testing.T) {
			for _, p := range []string{"/books", "/recent"} {
				fd := w.opdsFeed(t, u, p)
				w.wantBooksFeed(t, u+" GET "+opdsPath+p, fd, all)
				wantTotal(t, u+" GET "+opdsPath+p, fd, len(all))
			}
			if len(all) > 0 {
				var newest int64
				for _, r := range all {
					newest = max(newest, r.id)
				}
				if ids := w.opdsFeed(t, u, "/recent").bookIDs(); len(ids) == 0 || ids[0] != newest {
					t.Errorf("%s OPDS recent leads with %v, want the newest visible book %s", u, ids, w.name(newest))
				}
			}
		})

		t.Run(u+"/random", func(t *testing.T) {
			for i := range 4 {
				w.wantBooksFeed(t, fmt.Sprintf("%s GET %s/random draw %d", u, opdsPath, i), w.opdsFeed(t, u, "/random"), all)
			}
		})

		t.Run(u+"/authors", func(t *testing.T) {
			wantCounts(t, u+" GET "+opdsPath+"/authors", w.opdsFeed(t, u, "/authors").navCounts(), w.authorCounts(u))
			for _, name := range w.universe(func(r *leakRow) []string { return r.authors }) {
				id := w.authorID(t, name)
				rows := w.where(u, func(r *leakRow) bool { return hasFold(r.authors, name) })
				path := func(s string) string { return "/authors/" + s }
				if len(rows) == 0 {
					w.opdsSameAsNever(t, u, "author", path, strconv.FormatInt(id, 10), strconv.FormatInt(leakNeverID, 10))
					continue
				}
				w.wantBooksFeed(t, u+" GET "+opdsPath+path(strconv.FormatInt(id, 10)),
					w.opdsFeed(t, u, path(strconv.FormatInt(id, 10))), rows)
			}
		})

		t.Run(u+"/series", func(t *testing.T) {
			wantCounts(t, u+" GET "+opdsPath+"/series", w.opdsFeed(t, u, "/series").navCounts(), w.seriesCounts(u))
			for _, name := range w.universe(func(r *leakRow) []string { return []string{r.series} }) {
				rows := w.where(u, func(r *leakRow) bool { return r.series == name })
				path := func(s string) string { return "/series/" + url.PathEscape(s) }
				if len(rows) == 0 {
					w.opdsSameAsNever(t, u, "series", path, name, leakNeverName)
					continue
				}
				w.wantBooksFeed(t, u+" GET "+opdsPath+path(name), w.opdsFeed(t, u, path(name)), rows)
			}
		})

		t.Run(u+"/libraries", func(t *testing.T) {
			got := w.opdsFeed(t, u, "/libraries").navCounts()
			want := map[string]int{}
			for lib, n := range w.libraryCounts(u) {
				want[libName[lib]] = n
			}
			wantCounts(t, u+" GET "+opdsPath+"/libraries", got, want)
			for _, lib := range w.libs[u] {
				path := "/libraries/" + strconv.FormatInt(lib, 10)
				w.wantBooksFeed(t, u+" GET "+opdsPath+path, w.opdsFeed(t, u, path),
					w.where(u, func(r *leakRow) bool { return r.lib == lib }))
			}
		})

		t.Run(u+"/formats", func(t *testing.T) {
			wantCounts(t, u+" GET "+opdsPath+"/formats", w.opdsFeed(t, u, "/formats").navCounts(), w.formatCounts(u))
			for _, f := range []string{"EPUB", "CBX", "PDF", "FB2"} {
				rows := w.where(u, func(r *leakRow) bool { return hasFormat(r, f) })
				path := func(s string) string { return "/formats/" + s }
				if len(rows) == 0 {
					w.opdsSameAsNever(t, u, "format", path, f, "NOPE")
					continue
				}
				w.wantBooksFeed(t, u+" GET "+opdsPath+path(f), w.opdsFeed(t, u, path(f)), rows)
			}
		})

		t.Run(u+"/status", func(t *testing.T) {
			w.opdsFeed(t, u, "/status")
			for _, st := range []string{"reading", "unread", "read"} {
				path := "/status/" + strings.ToUpper(st)
				rows := w.where(u, func(r *leakRow) bool { return w.statusOf(u, r) == strings.ToUpper(st) })
				w.wantBooksFeed(t, u+" GET "+opdsPath+path, w.opdsFeed(t, u, path), rows)
			}
		})

		t.Run(u+"/search", func(t *testing.T) {
			if rec := w.opdsGet(u, "/search.xml"); rec.Code != http.StatusOK {
				t.Errorf("%s GET %s/search.xml = %d, want 200", u, opdsPath, rec.Code)
			}
			for _, q := range []string{"Leak Keeper", "Leak", "Ghost", "Ghost Author One"} {
				path := "/search?q=" + url.QueryEscape(q)
				rows := w.where(u, func(r *leakRow) bool { return matchesSearch(r, q) })
				fd := w.opdsFeed(t, u, path)
				w.wantBooksFeed(t, u+" GET "+opdsPath+path, fd, rows)
				wantTotal(t, u+" GET "+opdsPath+path, fd, len(rows))
			}
		})

		t.Run(u+"/single entry", func(t *testing.T) {
			for _, id := range w.unreachable() {
				file := w.fileOf(w.nameOf(id))
				for _, rt := range []struct {
					name string
					path func(id, file int64) string
				}{
					{"cover", func(id, _ int64) string { return fmt.Sprintf("/books/%d/cover", id) }},
					{"thumbnail", func(id, _ int64) string { return fmt.Sprintf("/books/%d/thumbnail", id) }},
					{"download", func(id, file int64) string { return fmt.Sprintf("/books/%d/files/%d/download", id, file) }},
				} {
					sameShape(t, fmt.Sprintf("%s GET %s%s", u, opdsPath, rt.path(id, file)),
						w.opdsGet(u, rt.path(id, file)), w.opdsGet(u, rt.path(leakNeverID, leakNeverID)),
						http.StatusNotFound, []string{fmt.Sprint(id), fmt.Sprint(file)}, []string{fmt.Sprint(leakNeverID)})
				}
			}
		})
	}
}

// TestLeakOPDS: the OPDS catalog never offers a hidden copy.
func TestLeakOPDS(t *testing.T) {
	w := newLeakWorld(t)
	w.hide()
	w.checkOPDS(t)
}
