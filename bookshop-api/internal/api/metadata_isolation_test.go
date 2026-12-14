package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// T011 (red): the isolation and permission matrix of the M2 routes (SC-009,
// FR-009, FR-020, FR-028, FR-032, FR-036, NFR-04). It is written before the
// handlers exist: against the T010 skeleton every route answers 501, so the
// tests fail until the story tasks replace the stubs.
//
// Two top-level tests, one live server each (a second fixture in one Go test
// steals the River scan job). Subtests are named by route group so that later
// gates can select them: PUT, Candidates, Cover, Bulk, Refresh, Proposals,
// Providers (e.g. -run 'TestMetadataIsolation/Cover').
//
// Proposals and ledger rows are inserted by SQL; no refresh worker is needed.

const (
	mdLibOne = "Meta Library One"
	mdLibTwo = "Meta Library Two"

	mdUnknownBook     = int64(987654321)
	mdUnknownProposal = int64(987654321)
)

// mdUser is one fixture account; libs index into the fixture's libraries.
type mdUser struct {
	name  string
	perms []domain.Permission
	libs  []int // 1 or 2
}

var mdAllCaps = []domain.Permission{domain.PermEditMetadata, domain.PermBulkEdit, domain.PermBulkMetadataRefresh}

type mdFixture struct {
	admin      *server
	pool       *pgxpool.Pool
	lib1, lib2 int64
	// books[1] are library one's, books[2] library two's.
	books  map[int][]int64
	tokens map[string]string
}

func newMDFixture(t *testing.T, users []mdUser) *mdFixture {
	t.Helper()
	admin := newServer(t).asAdmin()
	f := &mdFixture{admin: admin, pool: admin.pool, books: map[int][]int64{}, tokens: map[string]string{"admin": admin.token}}

	writeEPUBWith(t, admin.root, "m1/alpha.epub", "Meta Alpha", "Ann One")
	writeEPUBWith(t, admin.root, "m1/beta.epub", "Meta Beta", "Ann One")
	writeEPUBWith(t, admin.root, "m2/gamma.epub", "Meta Gamma", "Bob Two")
	writeEPUBWith(t, admin.root, "m2/delta.epub", "Meta Delta", "Bob Two")

	f.lib1 = f.createLibrary(mdLibOne, "m1")
	f.lib2 = f.createLibrary(mdLibTwo, "m2")
	admin.scan(f.lib1)
	admin.scan(f.lib2)

	for lib, titles := range map[int][]string{1: {"Meta Alpha", "Meta Beta"}, 2: {"Meta Gamma", "Meta Delta"}} {
		for _, title := range titles {
			var id int64
			if err := f.pool.QueryRow(context.Background(),
				`SELECT book_id FROM book_metadata WHERE title = $1`, title).Scan(&id); err != nil {
				t.Fatalf("fixture: book %q was not scanned: %v", title, err)
			}
			f.books[lib] = append(f.books[lib], id)
		}
	}

	for _, u := range users {
		perms := map[string]bool{}
		for _, p := range u.perms {
			perms[string(p)] = true
		}
		libIDs := []int64{}
		for _, l := range u.libs {
			libIDs = append(libIDs, map[int]int64{1: f.lib1, 2: f.lib2}[l])
		}
		admin.expect(admin.do(http.MethodPost, "/api/v1/users", map[string]any{
			"username": u.name, "password": u.name + "password", "email": nil,
			"admin": false, "permissions": perms, "libraryIds": libIDs,
		}), http.StatusNoContent)
		c := admin.as(u.name)
		f.tokens[u.name] = c.token
	}
	return f
}

func (f *mdFixture) createLibrary(name, dir string) int64 {
	f.admin.t.Helper()
	rec := f.admin.expect(f.admin.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": name, "paths": []string{dir},
		"organizationMode": "AUTO_DETECT",
		"allowedFormats":   []string{"EPUB"},
		"formatPriority":   []string{"EPUB"},
		"watch":            false, "fileNamingPattern": nil,
	}), http.StatusCreated)
	var lib struct {
		ID int64 `json:"id"`
	}
	f.admin.decode(rec, &lib)
	return lib.ID
}

// client is the named account bound to the subtest's t. The empty name is an
// anonymous client.
func (f *mdFixture) client(t *testing.T, name string) *server {
	t.Helper()
	return &server{t: t, handler: f.admin.handler, root: f.admin.root, pool: f.pool, token: f.tokens[name]}
}

// insertProposal seeds one pending proposal by SQL. expired rows carry an
// expires_at in the past.
func (f *mdFixture) insertProposal(t *testing.T, bookID int64, score int, expired bool) int64 {
	t.Helper()
	expires := time.Now().Add(30 * 24 * time.Hour)
	if expired {
		expires = time.Now().Add(-time.Hour)
	}
	var id int64
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO metadata_proposals (book_id, provider, external_id, match_score, fields, expires_at)
		 VALUES ($1, 'openlibrary', $2, $3, $4::jsonb, $5) RETURNING id`,
		bookID, fmt.Sprintf("OL%dM", bookID), score,
		`{"publisher":{"current":null,"proposed":"Seeded House","baseSource":"EMBEDDED","baseHash":"h"}}`,
		expires).Scan(&id); err != nil {
		t.Fatalf("seeding proposal for book %d: %v", bookID, err)
	}
	return id
}

func (f *mdFixture) proposalExists(t *testing.T, id int64) bool {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM metadata_proposals WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// insertRefreshTask seeds a finished refresh task with one ledger row per
// (book, outcome) pair.
func (f *mdFixture) insertTask(t *testing.T, id, typ string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO tasks (id, type, status, finished_at) VALUES ($1, $2, 'COMPLETED', now())`, id, typ); err != nil {
		t.Fatalf("seeding task %s: %v", id, err)
	}
}

func (f *mdFixture) insertLedger(t *testing.T, taskID string, bookID int64, outcome string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO metadata_refresh_items (task_id, book_id, outcome, finished_at) VALUES ($1, $2, $3, now())`,
		taskID, bookID, outcome); err != nil {
		t.Fatalf("seeding ledger row (%s, %d): %v", taskID, bookID, err)
	}
}

// fingerprint is the editable state of the books, for "nothing changed"
// assertions.
func (f *mdFixture) fingerprint(t *testing.T, ids ...int64) string {
	t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT book_id, title, coalesce(publisher,''), tags_locked, field_sources::text
		   FROM book_metadata WHERE book_id = ANY($1) ORDER BY book_id`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		var id int64
		var title, publisher, sources string
		var locked bool
		if err := rows.Scan(&id, &title, &publisher, &locked, &sources); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, "%d|%s|%s|%v|%s\n", id, title, publisher, locked, sources)
	}
	return sb.String()
}

func (f *mdFixture) allBooks() []int64 {
	return append(append([]int64{}, f.books[1]...), f.books[2]...)
}

// ---------------------------------------------------------------------------
// Assertions
// ---------------------------------------------------------------------------

// reached asserts that the request got past the auth chain, the capability
// gate and the visibility check into a real handler: not 401/403/404/501.
func reached(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	// An unknown provider in the candidates override is 404 PROVIDER_NOT_FOUND
	// (contracts/metadata-rest.md) and the summary of an unknown task is 404
	// TASK_NOT_FOUND (contracts/refresh-proposals.md); those are handled
	// responses, any other 404 is not.
	if rec.Code == http.StatusNotFound {
		var e struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &e) == nil && (e.Code == "PROVIDER_NOT_FOUND" || e.Code == "TASK_NOT_FOUND") {
			return
		}
	}
	switch rec.Code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusNotImplemented:
		t.Errorf("%s: status = %d %s, want a handled response (not 401/403/404/501)", what, rec.Code, rec.Body)
	}
}

// sameBody reports the ApiError body without the per-request fields, so an
// unknown id and an invisible one can be compared byte for byte.
func sameBody(t *testing.T, c *server, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, rec.Body)
	}
	delete(m, "timestamp")
	delete(m, "path")
	return m
}

func wantNotFound(t *testing.T, c *server, rec *httptest.ResponseRecorder, code, what string) map[string]any {
	t.Helper()
	wantMetadataError(t, c, rec, http.StatusNotFound, code, what)
	return sameBody(t, c, rec)
}

// mdRoutePath fills a route's concrete path with a real book / proposal id.
func mdRoutePath(rt metadataRoute, bookID, proposalID int64) string {
	p := strings.Replace(rt.path, "/books/7/", fmt.Sprintf("/books/%d/", bookID), 1)
	p = strings.Replace(p, "/proposals/9", fmt.Sprintf("/proposals/%d", proposalID), 1)
	return p
}

// mdBody is a request body that cannot reach the network or change data
// whenever the route is allowed to run: candidates name an unknown provider
// override, everything else is empty.
func mdBody(rt metadataRoute) any {
	if rt.group == "Candidates" {
		return map[string]any{"providers": []string{"no-such-provider"}}
	}
	return nil
}

func mdGroup(group string) []metadataRoute {
	var out []metadataRoute
	for _, rt := range metadataRoutes {
		if rt.group == group {
			out = append(out, rt)
		}
	}
	return out
}

var mdGroups = []string{"PUT", "Candidates", "Cover", "Bulk", "Refresh", "Proposals", "Providers"}

// ---------------------------------------------------------------------------
// Isolation: 2 users x 2 libraries x every M2 route
// ---------------------------------------------------------------------------

func TestMetadataIsolation(t *testing.T) {
	f := newMDFixture(t, []mdUser{
		{"mdu1", mdAllCaps, []int{1}},
		{"mdu2", mdAllCaps, []int{2}},
	})
	// users: name -> (own library, other library)
	type who struct {
		name       string
		own, other int
	}
	whos := []who{{"mdu1", 1, 2}, {"mdu2", 2, 1}}

	// Every {id} route: the caller's own book is reached, a book of the other
	// library and an unknown id are the same 404 BOOK_NOT_FOUND, with a body
	// that does not tell them apart.
	for _, group := range []string{"PUT", "Candidates", "Cover"} {
		t.Run(group, func(t *testing.T) {
			for _, rt := range mdGroup(group) {
				for _, w := range whos {
					c := f.client(t, w.name)
					own := f.books[w.own][0]
					other := f.books[w.other][0]
					what := w.name + " " + rt.method + " " + rt.path

					switch group {
					case "PUT":
						// The one route with a fully specified success: 200.
						rec := c.do(rt.method, mdRoutePath(rt, own, 0), map[string]any{"publisher": "Own House"})
						if rec.Code != http.StatusOK {
							t.Errorf("%s own book: status = %d %s, want 200", what, rec.Code, rec.Body)
						}
					default:
						reached(t, c.do(rt.method, mdRoutePath(rt, own, 0), mdBody(rt)), what+" own book")
					}

					before := f.fingerprint(t, other)
					inv := wantNotFound(t, c, c.do(rt.method, mdRoutePath(rt, other, 0), mdBody(rt)), "BOOK_NOT_FOUND", what+" invisible book")
					unk := wantNotFound(t, c, c.do(rt.method, mdRoutePath(rt, mdUnknownBook, 0), mdBody(rt)), "BOOK_NOT_FOUND", what+" unknown book")
					if !reflect.DeepEqual(inv, unk) {
						t.Errorf("%s: invisible and unknown book answer differently (existence leak):\n%v\n%v", what, inv, unk)
					}
					if after := f.fingerprint(t, other); after != before {
						t.Errorf("%s changed an invisible book:\n%s\n%s", what, before, after)
					}
					// A valid body must not unlock the book either: the check
					// precedes any body-specific work.
					if group == "PUT" {
						wantNotFound(t, c, c.do(rt.method, mdRoutePath(rt, other, 0), map[string]any{"title": "Hijack", "titleLocked": true}),
							"BOOK_NOT_FOUND", what+" invisible book, valid body")
						if after := f.fingerprint(t, other); after != before {
							t.Errorf("%s with a valid body changed an invisible book", what)
						}
					}
				}
			}
		})
	}

	// Bulk edit: one invisible id fails the whole request and changes
	// nothing (A29); the 404 does not distinguish invisible from unknown.
	t.Run("Bulk", func(t *testing.T) {
		rt := mdGroup("Bulk")[0]
		for _, w := range whos {
			c := f.client(t, w.name)
			own, other := f.books[w.own], f.books[w.other]
			before := f.fingerprint(t, f.allBooks()...)
			mk := func(ids ...int64) map[string]any {
				return map[string]any{"bookIds": ids, "set": map[string]any{"publisher": "Bulk House"}, "locks": map[string]any{"tagsLocked": true}}
			}
			inv := wantNotFound(t, c, c.do(rt.method, rt.path, mk(own[0], own[1], other[0])), "BOOK_NOT_FOUND", w.name+" bulk with one invisible id")
			unk := wantNotFound(t, c, c.do(rt.method, rt.path, mk(own[0], own[1], mdUnknownBook)), "BOOK_NOT_FOUND", w.name+" bulk with one unknown id")
			if !reflect.DeepEqual(inv, unk) {
				t.Errorf("%s: invisible and unknown bulk id answer differently:\n%v\n%v", w.name, inv, unk)
			}
			wantNotFound(t, c, c.do(rt.method, rt.path, mk(other...)), "BOOK_NOT_FOUND", w.name+" bulk with only invisible ids")
			if after := f.fingerprint(t, f.allBooks()...); after != before {
				t.Errorf("%s: a rejected bulk edit changed data (A29):\n%s\n%s", w.name, before, after)
			}

			// The same request over only visible ids applies. The other user's
			// own turn may already have set the publisher on these books, so
			// the check is that this request adds none.
			countOthers := func() (n int) {
				if err := f.pool.QueryRow(context.Background(),
					`SELECT count(*) FROM book_metadata WHERE book_id = ANY($1) AND publisher = 'Bulk House'`, other).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			othersBefore := countOthers()
			rec := c.do(rt.method, rt.path, mk(own...))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s bulk over own books = %d %s, want 200", w.name, rec.Code, rec.Body)
			}
			if got := c.raw(rec)["updated"]; got != float64(len(own)) {
				t.Errorf("%s bulk updated = %v, want %d", w.name, got, len(own))
			}
			if others := countOthers(); others != othersBefore {
				t.Errorf("%s: bulk edit reached %d books of the other library", w.name, others-othersBefore)
			}
		}
	})

	// Refresh: an invisible library is 404, ids of invisible books are
	// dropped from the scope (an empty scope is a validation failure), and the
	// summary of an unknown task, or of a task that is not a refresh, is 404.
	t.Run("Refresh", func(t *testing.T) {
		start, summary := mdGroup("Refresh")[0], mdGroup("Refresh")[1]
		f.insertTask(t, "md-iso-refresh", "METADATA_REFRESH")
		f.insertTask(t, "md-iso-scan", "LIBRARY_SCAN")
		f.insertLedger(t, "md-iso-refresh", f.books[1][0], "APPLIED")
		f.insertLedger(t, "md-iso-refresh", f.books[2][0], "PROPOSED")
		f.insertLedger(t, "md-iso-refresh", f.books[2][1], "PROPOSED")

		for _, w := range whos {
			c := f.client(t, w.name)
			other := f.books[w.other]
			otherLib := map[int]int64{1: f.lib1, 2: f.lib2}[w.other]

			wantNotFound(t, c, c.do(start.method, start.path, map[string]any{"libraryId": otherLib, "mode": "FILL_GAPS"}),
				"LIBRARY_NOT_FOUND", w.name+" refresh of an invisible library")
			wantMetadataError(t, c, c.do(start.method, start.path, map[string]any{"bookIds": other, "mode": "FILL_GAPS"}),
				http.StatusBadRequest, "VALIDATION_FAILED", w.name+" refresh whose scope is only invisible books")

			wantNotFound(t, c, c.do(summary.method, "/api/v1/metadata/refresh/md-no-such-task/summary", nil),
				"TASK_NOT_FOUND", w.name+" summary of an unknown task")
			wantNotFound(t, c, c.do(summary.method, "/api/v1/metadata/refresh/md-iso-scan/summary", nil),
				"TASK_NOT_FOUND", w.name+" summary of a task that is not a refresh")

			// Summary counts cover only visible books.
			rec := c.do(summary.method, "/api/v1/metadata/refresh/md-iso-refresh/summary", nil)
			if rec.Code != http.StatusOK {
				t.Errorf("%s summary = %d %s, want 200", w.name, rec.Code, rec.Body)
				continue
			}
			body := c.raw(rec)
			outcomes, _ := body["outcomes"].(map[string]any)
			wantTotal, wantApplied, wantProposed := float64(1), float64(1), float64(0)
			if w.own == 2 {
				wantTotal, wantApplied, wantProposed = 2, 0, 2
			}
			if body["total"] != wantTotal || outcomes["APPLIED"] != wantApplied || outcomes["PROPOSED"] != wantProposed {
				t.Errorf("%s summary = %v, want total %v APPLIED %v PROPOSED %v (only visible books counted)",
					w.name, body, wantTotal, wantApplied, wantProposed)
			}
		}

		// Mixed scope: the invisible id is dropped, never rejected. One task
		// only: a second active refresh would be 409.
		c := f.client(t, "mdu1")
		rec := c.do(start.method, start.path, map[string]any{
			"bookIds": []int64{f.books[1][0], f.books[2][0], mdUnknownBook}, "mode": "FILL_GAPS",
		})
		if rec.Code != http.StatusAccepted {
			t.Fatalf("mdu1 refresh with a mixed scope = %d %s, want 202", rec.Code, rec.Body)
		}
		taskID, _ := c.raw(rec)["id"].(string)
		rows, err := f.pool.Query(context.Background(),
			`SELECT book_id FROM metadata_refresh_items WHERE task_id = $1 ORDER BY book_id`, taskID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var scoped []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			scoped = append(scoped, id)
		}
		if len(scoped) != 1 || scoped[0] != f.books[1][0] {
			t.Errorf("refresh scope = %v, want only the visible book %d", scoped, f.books[1][0])
		}
	})

	// Proposals: listing shows only visible, unexpired rows; get, apply and
	// reject of an invisible, unknown or expired proposal are the same 404.
	t.Run("Proposals", func(t *testing.T) {
		p1 := f.insertProposal(t, f.books[1][0], 90, false)
		p2 := f.insertProposal(t, f.books[2][0], 80, false)
		p1Expired := f.insertProposal(t, f.books[1][1], 70, true)
		own := map[string]int64{"mdu1": p1, "mdu2": p2}
		foreign := map[string]int64{"mdu1": p2, "mdu2": p1}
		get, apply, reject := mdGroup("Proposals")[1], mdGroup("Proposals")[2], mdGroup("Proposals")[3]
		list := mdGroup("Proposals")[0]

		for _, w := range whos {
			c := f.client(t, w.name)
			what := w.name

			rec := c.do(list.method, list.path, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s list proposals = %d %s, want 200", what, rec.Code, rec.Body)
			}
			var page struct {
				Content []struct {
					ID     int64 `json:"id"`
					BookID int64 `json:"bookId"`
				} `json:"content"`
			}
			c.decode(rec, &page)
			if len(page.Content) != 1 || page.Content[0].ID != own[w.name] {
				t.Errorf("%s lists %+v, want only proposal %d (invisible and expired rows excluded)", what, page.Content, own[w.name])
			}

			if rec := c.do(get.method, fmt.Sprintf("/api/v1/metadata/proposals/%d", own[w.name]), nil); rec.Code != http.StatusOK {
				t.Errorf("%s get own proposal = %d %s, want 200", what, rec.Code, rec.Body)
			}
			inv := wantNotFound(t, c, c.do(get.method, fmt.Sprintf("/api/v1/metadata/proposals/%d", foreign[w.name]), nil), "PROPOSAL_NOT_FOUND", what+" get invisible proposal")
			unk := wantNotFound(t, c, c.do(get.method, fmt.Sprintf("/api/v1/metadata/proposals/%d", mdUnknownProposal), nil), "PROPOSAL_NOT_FOUND", what+" get unknown proposal")
			if !reflect.DeepEqual(inv, unk) {
				t.Errorf("%s: invisible and unknown proposal answer differently:\n%v\n%v", what, inv, unk)
			}
			if w.name == "mdu1" {
				wantNotFound(t, c, c.do(get.method, fmt.Sprintf("/api/v1/metadata/proposals/%d", p1Expired), nil), "PROPOSAL_NOT_FOUND", what+" get expired proposal")
				wantNotFound(t, c, c.do(apply.method, apply.path, map[string]any{"items": []map[string]any{{"id": p1Expired}}}), "PROPOSAL_NOT_FOUND", what+" apply expired proposal")
			}

			// Apply and reject fail as a whole and leave every row in place.
			wantNotFound(t, c, c.do(apply.method, apply.path, map[string]any{"items": []map[string]any{{"id": foreign[w.name]}}}), "PROPOSAL_NOT_FOUND", what+" apply invisible proposal")
			wantNotFound(t, c, c.do(apply.method, apply.path, map[string]any{"items": []map[string]any{{"id": own[w.name]}, {"id": foreign[w.name]}}}), "PROPOSAL_NOT_FOUND", what+" apply own + invisible proposal")
			wantNotFound(t, c, c.do(reject.method, reject.path, map[string]any{"ids": []int64{own[w.name], foreign[w.name]}}), "PROPOSAL_NOT_FOUND", what+" reject own + invisible proposal")
			wantNotFound(t, c, c.do(reject.method, reject.path, map[string]any{"ids": []int64{mdUnknownProposal}}), "PROPOSAL_NOT_FOUND", what+" reject unknown proposal")
			for _, id := range []int64{p1, p2} {
				if !f.proposalExists(t, id) {
					t.Errorf("%s: a refused apply/reject deleted proposal %d", what, id)
				}
			}
		}

		// "Reject all" is scoped to the caller's own libraries.
		c := f.client(t, "mdu1")
		rec := c.do(reject.method, reject.path, map[string]any{"all": true})
		if rec.Code != http.StatusOK || c.raw(rec)["rejected"] != float64(1) {
			t.Errorf("mdu1 reject all = %d %s, want 200 rejected 1", rec.Code, rec.Body)
		}
		if !f.proposalExists(t, p2) {
			t.Error("mdu1 reject all deleted a proposal of the other library")
		}
	})

	// Provider status is administrators only, whatever libraries or
	// capabilities a user holds.
	t.Run("Providers", func(t *testing.T) {
		rt := mdGroup("Providers")[0]
		for _, w := range whos {
			c := f.client(t, w.name)
			wantMetadataError(t, c, c.do(rt.method, rt.path, nil), http.StatusForbidden, "FORBIDDEN", w.name+" provider status")
		}
		c := f.client(t, "admin")
		if rec := c.do(rt.method, rt.path, nil); rec.Code != http.StatusOK {
			t.Errorf("admin provider status = %d %s, want 200", rec.Code, rec.Body)
		}
	})
}

// ---------------------------------------------------------------------------
// Permissions: capability x route
// ---------------------------------------------------------------------------

func TestMetadataPermissions(t *testing.T) {
	users := []mdUser{
		{"mdnone", nil, []int{1}},
		{"mdeditor", []domain.Permission{domain.PermEditMetadata}, []int{1}},
		{"mdbulk", []domain.Permission{domain.PermBulkEdit}, []int{1}},
		{"mdrefresh", []domain.Permission{domain.PermBulkMetadataRefresh}, []int{1}},
		{"mdlib2all", mdAllCaps, []int{2}},
	}
	f := newMDFixture(t, users)
	proposal := f.insertProposal(t, f.books[1][0], 88, false)
	book := f.books[1][0]

	caps := map[string]domain.Permission{
		"mdnone":    "",
		"mdeditor":  domain.PermEditMetadata,
		"mdbulk":    domain.PermBulkEdit,
		"mdrefresh": domain.PermBulkMetadataRefresh,
	}
	names := []string{"admin", "mdnone", "mdeditor", "mdbulk", "mdrefresh"}

	for _, group := range mdGroups {
		t.Run(group, func(t *testing.T) {
			for _, rt := range mdGroup(group) {
				path := mdRoutePath(rt, book, proposal)
				what := rt.method + " " + path

				// No token, a forged token: 401, never the gate or the stub.
				anon := f.client(t, "")
				wantMetadataError(t, anon, anon.do(rt.method, path, mdBody(rt)), http.StatusUnauthorized, "UNAUTHORIZED", "no token "+what)
				forged := f.client(t, "")
				forged.token = "not.a.jwt"
				wantMetadataError(t, forged, forged.do(rt.method, path, mdBody(rt)), http.StatusUnauthorized, "UNAUTHORIZED", "forged token "+what)

				for _, name := range names {
					c := f.client(t, name)
					allowed := name == "admin" || (rt.perm != adminOnly && caps[name] == rt.perm)
					rec := c.do(rt.method, path, mdBody(rt))
					if allowed {
						reached(t, rec, name+" "+what)
						continue
					}
					body := wantMetadataError(t, c, rec, http.StatusForbidden, "FORBIDDEN", name+" "+what)
					want := string(rt.perm)
					if want == "" {
						continue // administrators only: no capability to name
					}
					if msg, _ := body["message"].(string); !strings.Contains(msg, want) {
						t.Errorf("%s %s: message %q does not name %s", name, what, msg, want)
					}
				}

				// A user with every capability but no access to the book's
				// library is refused as an unknown book, not as forbidden.
				if strings.Contains(rt.path, "/books/7/") {
					c := f.client(t, "mdlib2all")
					wantNotFound(t, c, c.do(rt.method, path, mdBody(rt)), "BOOK_NOT_FOUND", "other-library user "+what)
				}
			}
		})
	}
}
