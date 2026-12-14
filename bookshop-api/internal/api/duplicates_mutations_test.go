package api_test

// T017 (red until T018): the duplicate mutation endpoints (FR-024..FR-027,
// FR-033, FR-034, FR-037..FR-039; SC-002, SC-005): hide, unhide, keeper change,
// dismiss, undismiss. Every top-level test owns exactly one live server: a
// second fixture in one Test* has its River scan job stolen by the first.
// Fixtures are synthetic rows inserted through the store.
//
// Sibling files of the same task: duplicates_push_test.go (frames and the
// socket helper), duplicates_audit_test.go (audit rows, no filesystem write),
// duplicates_perms_test.go (403 matrix and the A22 isolation check).

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

type dupHideGroup struct {
	KeeperID int64   `json:"keeperId"`
	BookIDs  []int64 `json:"bookIds"`
}

// post sends a library-scoped mutation: action is hide, unhide, dismiss or
// undismiss.
func (d *dupSeed) post(action string, body any) *httptest.ResponseRecorder {
	d.t.Helper()
	return d.s.do(http.MethodPost, fmt.Sprintf("/api/v1/libraries/%d/duplicates/%s", d.lib, action), body)
}

// postOK posts and requires 200, returning the decoded body.
func (d *dupSeed) postOK(action string, body any) map[string]any {
	d.t.Helper()
	return d.s.raw(d.s.expect(d.post(action, body), http.StatusOK))
}

func (d *dupSeed) hideReq(groups ...dupHideGroup) map[string]any {
	return map[string]any{"groups": groups}
}

func (d *dupSeed) idsReq(ids ...int64) map[string]any { return map[string]any{"bookIds": ids} }

func keeperPath(id int64) string { return fmt.Sprintf("/api/v1/books/%d/keeper", id) }

// state reads duplicate_of straight from the table (nil = not hidden).
func (d *dupSeed) state(id int64) *int64 {
	d.t.Helper()
	var of *int64
	if err := d.s.pool.QueryRow(context.Background(),
		`SELECT duplicate_of FROM books WHERE id = $1`, id).Scan(&of); err != nil {
		d.t.Fatal(err)
	}
	return of
}

func (d *dupSeed) requireHiddenUnder(keeper int64, copies ...int64) {
	d.t.Helper()
	for _, c := range copies {
		if of := d.state(c); of == nil || *of != keeper {
			d.t.Errorf("book %d duplicate_of = %v, want %d", c, of, keeper)
		}
	}
}

func (d *dupSeed) requireVisible(ids ...int64) {
	d.t.Helper()
	for _, id := range ids {
		if of := d.state(id); of != nil {
			d.t.Errorf("book %d is hidden under %d, want visible", id, *of)
		}
	}
}

func (d *dupSeed) pairCount() int {
	d.t.Helper()
	var n int
	if err := d.s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM book_duplicate_dismissals`).Scan(&n); err != nil {
		d.t.Fatal(err)
	}
	return n
}

// hiddenCopyCount reads the keeper's count from the ordinary book resource.
func (d *dupSeed) hiddenCopyCount(id int64) float64 {
	d.t.Helper()
	b := d.s.raw(d.s.expect(d.s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", id), nil), http.StatusOK))
	n, ok := b["hiddenCopyCount"].(float64)
	if !ok {
		d.t.Fatalf("book %d has no numeric hiddenCopyCount: %v", id, b["hiddenCopyCount"])
	}
	return n
}

func (d *dupSeed) candidateTotal() float64 { return d.list("?view=candidates")["total"].(float64) }

func intIDs(t *testing.T, v any) []int64 {
	t.Helper()
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("want an array of ids, got %T: %v", v, v)
	}
	out := make([]int64, 0, len(raw))
	for _, x := range raw {
		out = append(out, int64(x.(float64)))
	}
	slices.Sort(out)
	return out
}

func sortedIDs(ids ...int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// pair adds two identical books (same title and author set).
func (d *dupSeed) pair(title, author string) (a, b int64) {
	return d.add(dupBook{title: title, authors: dupAuthors(author)}),
		d.add(dupBook{title: title, authors: dupAuthors(author)})
}

// setReadStatus seeds a per-user status row directly (reading status lives on
// the hidden row, FR-039).
func (d *dupSeed) setReadStatus(userID, bookID int64, status string) {
	d.t.Helper()
	d.exec(`INSERT INTO user_book_status (user_id, book_id, status) VALUES ($1, $2, $3)`, userID, bookID, status)
}

// asUser runs f with the server holding name's token, then restores the admin.
func (d *dupSeed) asUser(name string, f func()) {
	d.t.Helper()
	admin := d.s.token
	defer func() { d.s.token = admin }()
	d.s.token = d.s.tokenFor(name)
	f()
}

// TestDuplicatesHideAndPush is the US2 independent test: a hide removes the
// copies from the ordinary list, bumps the keeper's hiddenCopyCount and is
// announced on the push socket as books-remove, book-update and library-health
// (FR-024, FR-037, SC-002). The frame checks live in duplicates_push_test.go;
// this is the REST half plus the socket.
func TestDuplicatesHideAndPush(t *testing.T) {
	d := newDupSeed(t)
	keeper, c1 := d.pair("Push Hide", "Push Author")
	c2 := d.add(dupBook{title: "Push Hide", authors: dupAuthors("Push Author")})
	sock := dialDupSocket(t, d.s)

	res := d.postOK("hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{c1, c2}}))
	requireDupKeys(t, "hide result", res, "hidden", "unchanged", "groups", "hiddenIds")
	if res["hidden"] != float64(2) || res["unchanged"] != float64(0) || res["groups"] != float64(1) ||
		!slices.Equal(intIDs(t, res["hiddenIds"]), sortedIDs(c1, c2)) {
		t.Errorf("hide result = %v, want hidden 2 unchanged 0 groups 1 hiddenIds %v", res, sortedIDs(c1, c2))
	}

	d.requireHiddenUnder(keeper, c1, c2)
	if n := d.hiddenCopyCount(keeper); n != 2 {
		t.Errorf("keeper hiddenCopyCount = %v, want 2", n)
	}
	d.s.expect(d.s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", c1), nil), http.StatusNotFound)

	// FR-037: books-remove carries the hidden ids, the keeper gets a book-update
	// with the new count, and the health frame reports the hidden total.
	rm := sock.await("books-remove", func(p map[string]any) bool {
		return slices.Equal(intIDs(t, p["bookIds"]), sortedIDs(c1, c2))
	})
	if rm["libraryId"] != float64(d.lib) {
		t.Errorf("books-remove libraryId = %v, want %d", rm["libraryId"], d.lib)
	}
	upd := sock.awaitBook("book-update", keeper)
	if upd["hiddenCopyCount"] != float64(2) {
		t.Errorf("book-update keeper hiddenCopyCount = %v, want 2", upd["hiddenCopyCount"])
	}
	hl := sock.await("library-health", func(p map[string]any) bool {
		dup, ok := p["duplicates"].(map[string]any)
		return ok && dup["hiddenBooks"] == float64(2)
	})
	requireDupKeys(t, "library-health duplicates", hl["duplicates"].(map[string]any),
		"candidateGroups", "candidateBooks", "hiddenBooks")

	// Re-hiding under the same keeper is a no-op (FR-024).
	again := d.postOK("hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{c1}}))
	if again["hidden"] != float64(0) || again["unchanged"] != float64(1) {
		t.Errorf("re-hide result = %v, want hidden 0 unchanged 1", again)
	}
}

// TestDuplicatesHideErrors pins the error contract of hide (FR-034, A14, A17,
// A19, A26, A36): 400 VALIDATION_FAILED, 404 BOOK_NOT_FOUND, 409
// DUPLICATE_STATE_CONFLICT, 422 DUPLICATE_KEEPER_INVALID. The 422 and 409
// bodies equal their goldens; nothing is written by a failed request.
func TestDuplicatesHideErrors(t *testing.T) {
	d := newDupSeed(t)
	a, b := d.pair("Err One", "Err Author")
	c, e := d.pair("Err Two", "Other Author")
	gone := d.add(dupBook{title: "Err Gone", authors: dupAuthors("Gone Author")})
	d.exec(`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, gone)
	hiddenK := d.add(dupBook{title: "Err Hidden Keeper", authors: dupAuthors("HK Author")})
	hiddenC := d.add(dupBook{title: "Err Hidden Copy", authors: dupAuthors("HK Author")})
	d.hide(hiddenK, hiddenC)
	foreignLib := d.s.createLibrary("Foreign")
	foreign := d.addIn(foreignLib, dupBook{title: "Err Foreign", authors: dupAuthors("F Author")})
	hidePath := fmt.Sprintf("/api/v1/libraries/%d/duplicates/hide", d.lib)

	requireError := func(name string, rec *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if rec.Code != status {
			t.Errorf("%s: status = %d, want %d: %s", name, rec.Code, status, rec.Body)
			return
		}
		body := d.s.raw(rec)
		if body["code"] != code || body["status"] != float64(status) {
			t.Errorf("%s: error = %v/%v, want %s/%d", name, body["status"], body["code"], code, status)
		}
		requireDupKeys(t, name, body, "status", "code", "message", "path", "timestamp", "details")
	}
	golden := func(name, want string, rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Errorf("%s: status = %d, want %d: %s", name, rec.Code, status, rec.Body)
			return
		}
		requireErrorGolden(t, want, hidePath, rec.Body.Bytes())
	}

	// 400: malformed or over-limit input (A36: VALIDATION_FAILED).
	requireError("empty groups", d.post("hide", d.hideReq()), http.StatusBadRequest, "VALIDATION_FAILED")
	over := make([]dupHideGroup, 501)
	for i := range over {
		over[i] = dupHideGroup{KeeperID: a, BookIDs: []int64{b + int64(i)}}
	}
	requireError("501 groups", d.post("hide", d.hideReq(over...)), http.StatusBadRequest, "VALIDATION_FAILED")
	requireError("group without members", d.post("hide", d.hideReq(dupHideGroup{KeeperID: a})),
		http.StatusBadRequest, "VALIDATION_FAILED")
	requireError("same book twice (A26)", d.post("hide", d.hideReq(
		dupHideGroup{KeeperID: a, BookIDs: []int64{b}}, dupHideGroup{KeeperID: c, BookIDs: []int64{b}})),
		http.StatusBadRequest, "VALIDATION_FAILED")
	requireError("no body", d.post("hide", nil), http.StatusBadRequest, "VALIDATION_FAILED")

	// 404: a missing, deleted or foreign member fails the whole request, even
	// when another group in it is valid (all-or-nothing, NFR-003).
	for name, member := range map[string]int64{"missing": 999_999, "deleted": gone, "foreign": foreign} {
		rec := d.post("hide", d.hideReq(
			dupHideGroup{KeeperID: a, BookIDs: []int64{b}}, dupHideGroup{KeeperID: c, BookIDs: []int64{member}}))
		requireError("member "+name, rec, http.StatusNotFound, "BOOK_NOT_FOUND")
	}

	// 409: hidden under a different keeper (A14).
	requireError("hidden under another keeper", d.post("hide", d.hideReq(dupHideGroup{KeeperID: a, BookIDs: []int64{hiddenC}})),
		http.StatusConflict, "DUPLICATE_STATE_CONFLICT")
	// 409 golden: a keeper change on a book that is not a hidden copy (A17).
	rec := d.s.do(http.MethodPost, keeperPath(e), nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("keeper change on a visible book = %d, want 409: %s", rec.Code, rec.Body)
	} else {
		requireErrorGolden(t, "error-duplicate-state-conflict", keeperPath(e), rec.Body.Bytes())
	}

	// 422 (golden): keeper deleted, hidden, foreign, or among its own copies.
	golden("keeper deleted", "error-duplicate-keeper-invalid",
		d.post("hide", d.hideReq(dupHideGroup{KeeperID: gone, BookIDs: []int64{b}})), http.StatusUnprocessableEntity)
	golden("keeper hidden", "error-duplicate-keeper-invalid",
		d.post("hide", d.hideReq(dupHideGroup{KeeperID: hiddenC, BookIDs: []int64{b}})), http.StatusUnprocessableEntity)
	golden("keeper in another library", "error-duplicate-keeper-invalid",
		d.post("hide", d.hideReq(dupHideGroup{KeeperID: foreign, BookIDs: []int64{b}})), http.StatusUnprocessableEntity)
	golden("keeper among its own copies", "error-duplicate-keeper-invalid",
		d.post("hide", d.hideReq(dupHideGroup{KeeperID: a, BookIDs: []int64{a, b}})), http.StatusUnprocessableEntity)

	// Nothing above wrote anything.
	d.requireVisible(a, b, c, e)
	d.requireHiddenUnder(hiddenK, hiddenC)
	if rows := d.s.auditRows(auditlog.ActionBookDuplicateHide); len(rows) != 0 {
		t.Errorf("failed hides left %d audit rows, want 0", len(rows))
	}
}

// TestDuplicatesUnhideRestoresStatus (FR-025, FR-039, FR-037): unhide clears
// the hidden state and the book is a normal visible book again with its
// reading status intact; a book that is not hidden is reported under
// unchanged (A18); the push socket gets book-add for the book and a
// book-update for the keeper.
func TestDuplicatesUnhideRestoresStatus(t *testing.T) {
	d := newDupSeed(t)
	keeper, copy1 := d.pair("Unhide Me", "Unhide Author")
	plain := d.add(dupBook{title: "Not Hidden", authors: dupAuthors("Plain Author")})
	d.hide(keeper, copy1)
	reader := d.s.addMember("status-reader", map[string]bool{"CAN_DOWNLOAD": true}, d.lib)
	d.setReadStatus(reader, copy1, "READING")
	sock := dialDupSocket(t, d.s)

	res := d.postOK("unhide", d.idsReq(copy1, plain))
	requireDupKeys(t, "unhide result", res, "hidden", "unchanged", "groups", "hiddenIds")
	if res["hidden"] != float64(1) || res["unchanged"] != float64(1) {
		t.Errorf("unhide result = %v, want hidden 1 (number unhidden) unchanged 1 (A18)", res)
	}
	d.requireVisible(copy1, keeper)

	d.asUser("status-reader", func() {
		b := d.s.raw(d.s.expect(d.s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", copy1), nil), http.StatusOK))
		if b["readStatus"] != "READING" {
			t.Errorf("unhidden book readStatus = %v, want READING (kept on the row, FR-039)", b["readStatus"])
		}
	})
	if n := d.hiddenCopyCount(keeper); n != 0 {
		t.Errorf("keeper hiddenCopyCount after unhide = %v, want 0", n)
	}

	sock.awaitBook("book-add", copy1)
	if upd := sock.awaitBook("book-update", keeper); upd["hiddenCopyCount"] != float64(0) {
		t.Errorf("keeper book-update hiddenCopyCount = %v, want 0", upd["hiddenCopyCount"])
	}
	sock.await("library-health", func(p map[string]any) bool {
		dup, ok := p["duplicates"].(map[string]any)
		return ok && dup["hiddenBooks"] == float64(0)
	})
}

// TestDuplicatesKeeperChange (FR-026, FR-037, FR-038): making a hidden copy the
// keeper re-points the old keeper and the siblings in one transaction; push
// sends books-remove for the old keeper, book-add and book-update for the new
// one; exactly one BOOK_DUPLICATE_KEEPER_CHANGE row is written.
func TestDuplicatesKeeperChange(t *testing.T) {
	d := newDupSeed(t)
	oldKeeper, c1 := d.pair("Swap Keeper", "Swap Author")
	c2 := d.add(dupBook{title: "Swap Keeper", authors: dupAuthors("Swap Author")})
	d.hide(oldKeeper, c1, c2)
	sock := dialDupSocket(t, d.s)

	res := d.s.raw(d.s.expect(d.s.do(http.MethodPost, keeperPath(c1), nil), http.StatusOK))
	requireDupKeys(t, "keeper result", res, "hidden", "unchanged", "groups", "hiddenIds")
	if got := intIDs(t, res["hiddenIds"]); !slices.Contains(got, oldKeeper) {
		t.Errorf("keeper result hiddenIds = %v, want it to include the old keeper %d", got, oldKeeper)
	}

	d.requireVisible(c1)
	d.requireHiddenUnder(c1, oldKeeper, c2)
	if n := d.hiddenCopyCount(c1); n != 2 {
		t.Errorf("new keeper hiddenCopyCount = %v, want 2", n)
	}

	sock.await("books-remove", func(p map[string]any) bool { return slices.Contains(intIDs(t, p["bookIds"]), oldKeeper) })
	sock.awaitBook("book-add", c1)
	if upd := sock.awaitBook("book-update", c1); upd["hiddenCopyCount"] != float64(2) {
		t.Errorf("new keeper book-update hiddenCopyCount = %v, want 2", upd["hiddenCopyCount"])
	}
	sock.await("library-health", func(map[string]any) bool { return true })

	row := d.s.onlyAuditRow(auditlog.ActionBookDuplicateKeeperChange)
	if row.Details["bookId"] != float64(c1) || row.Details["oldKeeperId"] != float64(oldKeeper) {
		t.Errorf("keeper-change details = %v, want bookId %d oldKeeperId %d", row.Details, c1, oldKeeper)
	}
	if got := intIDs(t, row.Details["repointed"]); !slices.Contains(got, c2) {
		t.Errorf("keeper-change repointed = %v, want it to include sibling %d", got, c2)
	}
}

// TestDuplicatesDismissSurvivesMetadataEdit (FR-027, FR-003, FR-010): two books
// are dismissed as "not a duplicate"; a later metadata edit makes their titles
// match, and they still do not form a group.
func TestDuplicatesDismissSurvivesMetadataEdit(t *testing.T) {
	d := newDupSeed(t)
	x := d.add(dupBook{title: "Edit Target", authors: dupAuthors("Edit Author")})
	y := d.add(dupBook{title: "Edit Origin", authors: dupAuthors("Edit Author")})
	if n := d.candidateTotal(); n != 0 {
		t.Fatalf("different titles formed %v groups before the dismissal, want 0", n)
	}

	if res := d.postOK("dismiss", d.idsReq(x, y)); res["pairs"] != float64(1) {
		t.Errorf("dismiss result = %v, want pairs 1", res)
	}
	d.s.expect(d.s.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/metadata", y),
		map[string]any{"title": "Edit Target"}), http.StatusOK)

	if n := d.candidateTotal(); n != 0 {
		t.Errorf("dismissed pair with matching titles lists %v candidate groups, want 0", n)
	}
	if n := d.list("?view=dismissed")["total"]; n != float64(1) {
		t.Errorf("dismissed view total = %v, want 1", n)
	}
}

// TestDuplicatesUndismiss (FR-027, FR-038, A8): undismiss removes the pairs
// among the ids, the group is suggested again, and the audit row is
// BOOK_DUPLICATE_DISMISS with undo: true (the dismissal itself has no undo).
func TestDuplicatesUndismiss(t *testing.T) {
	d := newDupSeed(t)
	x, y := d.pair("Undismiss", "Undo Author")
	z := d.add(dupBook{title: "Undismiss", authors: dupAuthors("Undo Author")})

	if res := d.postOK("dismiss", d.idsReq(x, y, z)); res["pairs"] != float64(3) {
		t.Errorf("dismiss result = %v, want pairs 3 (every pair among three ids)", res)
	}
	if n := d.candidateTotal(); n != 0 {
		t.Fatalf("fully dismissed trio lists %v candidate groups, want 0", n)
	}
	if res := d.postOK("undismiss", d.idsReq(x, y, z)); res["pairs"] != float64(3) {
		t.Errorf("undismiss result = %v, want pairs 3", res)
	}
	if n := d.pairCount(); n != 0 {
		t.Errorf("%d dismissal rows left after undismiss, want 0", n)
	}
	if n := d.candidateTotal(); n != 1 {
		t.Errorf("after undismiss candidates total = %v, want 1 (suggested again)", n)
	}

	rows := d.s.auditRows(auditlog.ActionBookDuplicateDismiss)
	if len(rows) != 2 {
		t.Fatalf("BOOK_DUPLICATE_DISMISS rows = %d, want 2 (dismiss, then undismiss): %+v", len(rows), rows)
	}
	if rows[0].Details["undo"] == true {
		t.Errorf("dismiss row has undo: true: %v", rows[0].Details)
	}
	if rows[1].Details["undo"] != true {
		t.Errorf("undismiss row details = %v, want undo: true", rows[1].Details)
	}
	if got := intIDs(t, rows[1].Details["bookIds"]); !slices.Equal(got, sortedIDs(x, y, z)) {
		t.Errorf("undismiss row bookIds = %v, want %v", got, sortedIDs(x, y, z))
	}
}
