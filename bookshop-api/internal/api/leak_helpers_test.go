package api_test

// T019 (red until T020 closes every leak it finds): the read-path leak matrix
// for hidden duplicate copies (NFR-001, FR-021, FR-023, FR-036; SC-002;
// checklists/read-path-leak.md CHK404, CHK407, CHK409, CHK410, CHK411, CHK413,
// CHK414). Each test passes when its read path does not leak and fails when it
// does; no assertion is weakened to make it pass.
//
// One world (leakWorld) is shared by the eight top-level tests, one live
// server per test (a second fixture in one Test* has its River scan job
// stolen by the first). The world is synthetic and inserted through the store:
//
//	library A "Dup":        K keeper, V1, V2 visible; C1 (loose PDF) and C2
//	                        (FB2 inside a zip) hidden under K; D1 soft-deleted
//	library B "Leak Other": B1, B2 visible
//
// The hidden copies carry values no visible book has (Ghost authors, series,
// category, tag, language, format PDF and FB2, a reading status, a match
// score, an updated_at in 2099) next to values the keeper shares (the author
// "Leak Author", the series "Leak Series", the language "en"), so a leak shows
// up both as an extra id and as a wrong count. Expectations are computed from
// the in-test model (leakRow), never from the server.
//
// Allowed exceptions that legitimately still show hidden copies are not
// asserted as leaks: the duplicates endpoints, the copies endpoint (T027),
// hiddenCopyCount (A5), health fileCount (FR-036), A16 and A35.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// leakNeverID names no book, author, file or proposal in any world.
const leakNeverID int64 = 987654321

const leakNeverName = "Never Existing Name"

// leakUsers are the callers every path is asked as: an administrator, a
// manager and a reader of library A, and a member of library B only.
var leakUsers = []string{"admin", "mgr", "reader", "other"}

// leakRow is the model of one book: what the server must show for it, and to
// whom.
type leakRow struct {
	name      string
	id        int64
	lib       int64
	title     string
	authors   []string
	series    string
	publisher string
	language  string
	cats      []string
	formats   []string
	status    string // the administrator's reading status; "" = no row
	score     int    // metadata match score; 0 = never enriched
	hidden    bool
	deleted   bool
}

func (r *leakRow) visible() bool { return !r.hidden && !r.deleted }

// leakSeed is one row plus the store-only inputs.
type leakSeed struct {
	row      leakRow
	seriesNo float64
	pages    int32
	tags     []string
	files    []postgres.NewFile
}

type leakWorld struct {
	t          *testing.T
	d          *dupSeed
	s          *server
	ops        *opdsServer
	libA, libB int64
	rows       []*leakRow
	byName     map[string]*leakRow
	users      map[string]int64
	secrets    map[string]string
	libs       map[string][]int64
	clients    map[string]*server
	tokens     map[string]string // cover tokens minted for K, C1, C2 and D1 before they became invisible

	keeperDeleted bool
}

func (w *leakWorld) id(name string) int64 { return w.byName[name].id }

func (w *leakWorld) hiddenRows() []*leakRow {
	var out []*leakRow
	for _, r := range w.rows {
		if r.hidden {
			out = append(out, r)
		}
	}
	return out
}

func (w *leakWorld) hiddenIDs() []int64 {
	var out []int64
	for _, r := range w.hiddenRows() {
		out = append(out, r.id)
	}
	return out
}

// fileOf returns the id of the book's first file.
func (w *leakWorld) fileOf(name string) int64 {
	w.t.Helper()
	var id int64
	if err := w.s.pool.QueryRow(context.Background(),
		`SELECT id FROM book_files WHERE book_id = $1 ORDER BY id LIMIT 1`, w.id(name)).Scan(&id); err != nil {
		w.t.Fatalf("book %s has no file: %v", name, err)
	}
	return id
}

func (w *leakWorld) hiddenFileIDs() []int64 {
	w.t.Helper()
	rows, err := w.s.pool.Query(context.Background(),
		`SELECT id FROM book_files WHERE book_id = ANY($1) ORDER BY id`, w.hiddenIDs())
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func (w *leakWorld) seed(name string, lib int64, s leakSeed) {
	t := w.t
	t.Helper()
	md := domain.BookMetadata{Title: s.row.title}
	if s.row.series != "" {
		n := s.seriesNo
		md.SeriesName, md.SeriesNumber = new(s.row.series), &n
	}
	if s.row.publisher != "" {
		md.Publisher = new(s.row.publisher)
	}
	if s.row.language != "" {
		md.Language = new(s.row.language)
	}
	if s.pages > 0 {
		p := s.pages
		md.PageCount = &p
	}
	ctx := context.Background()
	store := postgres.NewBookStore(w.s.pool)
	id, err := store.InsertBook(ctx, postgres.NewBook{
		LibraryID: lib, Metadata: md, Authors: s.row.authors, Categories: s.row.cats, Files: s.files,
	})
	if err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
	if len(s.tags) > 0 {
		tx, err := w.s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetBookTags(ctx, tx, id, s.tags); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if s.row.score > 0 {
		w.d.exec(`UPDATE book_metadata SET match_score = $2 WHERE book_id = $1`, id, s.row.score)
	}
	r := s.row
	r.name, r.id, r.lib = name, id, lib
	w.rows = append(w.rows, &r)
	w.byName[name] = &r
}

func (w *leakWorld) addUser(name string, perms ...string) {
	t := w.t
	t.Helper()
	pm := map[string]bool{}
	for _, p := range perms {
		pm[p] = true
	}
	libs := []int64{w.libA}
	if name == "other" {
		libs = []int64{w.libB}
	}
	w.s.expect(w.s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": name, "password": passwordOf(name), "email": nil,
		"admin": false, "permissions": pm, "libraryIds": libs,
	}), http.StatusNoContent)
	w.users[name], w.libs[name] = w.ops.userID(name), libs
	w.credential(name)
}

// credential records the user's OPDS Basic password: the account password
// (spec 007), available to every account.
func (w *leakWorld) credential(name string) {
	w.t.Helper()
	w.secrets[name] = passwordOf(name)
}

// newLeakWorld builds the world and leaves every hidden copy still visible:
// the caller seeds anything else it needs before w.hide().
func newLeakWorld(t *testing.T) *leakWorld {
	t.Helper()
	d := newDupSeed(t)
	w := &leakWorld{
		t: t, d: d, s: d.s, libA: d.lib,
		byName: map[string]*leakRow{}, users: map[string]int64{}, secrets: map[string]string{},
		libs: map[string][]int64{}, clients: map[string]*server{}, tokens: map[string]string{},
	}
	w.ops = &opdsServer{server: d.s, gate: d.s.opdsGate()}
	w.libB = d.s.createLibrary("Leak Other")

	w.users["admin"], w.libs["admin"] = w.ops.userID("admin"), []int64{w.libA, w.libB}
	w.credential("admin")
	w.addUser("mgr", "CAN_MANAGE_LIBRARY", "CAN_DOWNLOAD", "CAN_EDIT_METADATA", "CAN_DELETE_BOOK",
		"CAN_BULK_EDIT", "CAN_BULK_METADATA_REFRESH")
	w.addUser("reader")
	w.addUser("other", "CAN_MANAGE_LIBRARY", "CAN_DOWNLOAD", "CAN_EDIT_METADATA", "CAN_DELETE_BOOK",
		"CAN_BULK_EDIT", "CAN_BULK_METADATA_REFRESH")

	epub := func() []postgres.NewFile { return []postgres.NewFile{d.loose(domain.FileTypeEPUB, 100)} }
	cbx := func() []postgres.NewFile { return []postgres.NewFile{d.loose(domain.FileTypeCBX, 100)} }

	// Visible books first; the keeper and the copies last so the copies are the
	// newest rows (recently added, sort by id).
	w.seed("V1", w.libA, leakSeed{
		row: leakRow{title: "Leak Visible One", authors: []string{"Shared Author"}, series: "Leak Series",
			publisher: "Leak Press", language: "en", cats: []string{"Leak Cat"}, formats: []string{"EPUB"}, status: "READING"},
		seriesNo: 2, pages: 200, files: epub()})
	w.seed("V2", w.libA, leakSeed{
		row: leakRow{title: "Leak Visible Two", authors: []string{"Vee Author"}, publisher: "Other Press",
			language: "fr", formats: []string{"CBX"}},
		pages: 300, files: cbx()})
	w.seed("B1", w.libB, leakSeed{
		row: leakRow{title: "Leak Beta One", authors: []string{"Beta Author", "Shared Author"}, publisher: "Beta Press",
			language: "en", formats: []string{"EPUB"}},
		pages: 150, files: epub()})
	w.seed("B2", w.libB, leakSeed{
		row:   leakRow{title: "Leak Beta Two", authors: []string{"Beta Author"}, language: "de", formats: []string{"CBX"}},
		pages: 160, files: cbx()})
	w.seed("K", w.libA, leakSeed{
		row: leakRow{title: "Leak Keeper", authors: []string{"Leak Author", "Shared Author"}, series: "Leak Series",
			publisher: "Leak Press", language: "en", cats: []string{"Leak Cat"}, formats: []string{"EPUB"}, score: 40},
		seriesNo: 1, pages: 100, tags: []string{"leak-tag"}, files: epub()})
	w.seed("D1", w.libA, leakSeed{
		row:   leakRow{title: "Leak Deleted", authors: []string{"Deleted Author"}, language: "en"},
		files: []postgres.NewFile{}})
	w.seed("C1", w.libA, leakSeed{
		row: leakRow{title: "Leak Keeper", authors: []string{"Leak Author", "Ghost Author One"}, series: "Leak Series",
			publisher: "Leak Press", language: "en", cats: []string{"Leak Cat", "Ghost Cat"}, formats: []string{"PDF"},
			status: "READING", score: 10},
		seriesNo: 1, pages: 999, tags: []string{"leak-tag", "ghost-tag"},
		files: []postgres.NewFile{d.loose(domain.FileTypePDF, 150)}})
	w.seed("C2", w.libA, leakSeed{
		row: leakRow{title: "Leak Keeper", authors: []string{"Ghost Author Two"}, series: "Ghost Series",
			publisher: "Ghost Press", language: "gg", cats: []string{"Ghost Cat"}, formats: []string{"FB2"},
			status: "READ", score: 5},
		seriesNo: 1, pages: 998, tags: []string{"ghost-tag"},
		files: []postgres.NewFile{d.entry("leak-pack.zip", domain.FileTypeFB2, 200)}})

	// The administrator's reading statuses (the hidden rows carry some, FR-039).
	for _, r := range w.rows {
		if r.status != "" {
			d.setReadStatus(w.users["admin"], r.id, r.status)
		}
	}

	// Cover tokens are minted while K, C1, C2 and D1 can still be seen; a token
	// is bound to one book, so it is the only way to ask the cover route about
	// them afterwards.
	for _, n := range []string{"K", "C1", "C2", "D1"} {
		minted := w.s.raw(w.s.expect(w.s.do(http.MethodGet,
			fmt.Sprintf("/api/v1/books/%d/cover-token", w.id(n)), nil), http.StatusOK))
		tok, _ := minted["token"].(string)
		if tok == "" {
			t.Fatalf("no cover token for %s: %v", n, minted)
		}
		w.tokens[n] = tok
	}
	w.d.exec(`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, w.id("D1"))
	w.byName["D1"].deleted = true
	return w
}

// hide hides C1 and C2 under K through the real API, after a positive control
// that the world is discoverable before the hide.
func (w *leakWorld) hide() {
	t := w.t
	t.Helper()
	pre := w.listBooks(t, "admin", "/api/v1/books", nil)
	want := []int64{w.id("V1"), w.id("V2"), w.id("B1"), w.id("B2"), w.id("K"), w.id("C1"), w.id("C2")}
	if !slices.Equal(sortedIDs(pre.ids...), sortedIDs(want...)) || pre.total != 7 {
		t.Fatalf("control before the hide: GET /books = %v total %d, want the 7 live books %v", pre.ids, pre.total, want)
	}
	res := w.d.postOK("hide", w.d.hideReq(dupHideGroup{
		KeeperID: w.id("K"), BookIDs: []int64{w.id("C1"), w.id("C2")}}))
	if res["hidden"] != float64(2) {
		t.Fatalf("hide result = %v, want hidden 2", res)
	}
	w.byName["C1"].hidden, w.byName["C2"].hidden = true, true
	// A hidden copy that is the newest row must not move the catalog's
	// updated stamp or the updatedAt sort either.
	w.d.exec(`UPDATE books SET updated_at = '2099-01-01T00:00:00Z' WHERE id = ANY($1)`, w.hiddenIDs())
}

// softDeleteKeeper is the CHK414 variant: K is soft-deleted, its copies stay
// hidden. Plain SQL, not the scanner path, so a later promotion (T023) cannot
// change the scenario.
func (w *leakWorld) softDeleteKeeper() {
	w.t.Helper()
	w.d.exec(`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, w.id("K"))
	w.byName["K"].deleted = true
	w.keeperDeleted = true
}

// client is a REST client signed in as the user.
func (w *leakWorld) client(user string) *server {
	if user == "admin" {
		return w.s
	}
	c := w.clients[user]
	if c == nil {
		c = &server{t: w.t, handler: w.s.handler, root: w.s.root}
		c.login(user, passwordOf(user))
		w.clients[user] = c
	}
	return c
}

func (w *leakWorld) do(user, method, path string, body any) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.client(user).do(method, path, body)
}

// ---------------------------------------------------------------------------
// Expectations from the model
// ---------------------------------------------------------------------------

func (w *leakWorld) inScope(user string, r *leakRow) bool {
	return slices.Contains(w.libs[user], r.lib)
}

// seen is the rows the user may see right now.
func (w *leakWorld) seen(user string) []*leakRow {
	var out []*leakRow
	for _, r := range w.rows {
		if r.visible() && w.inScope(user, r) {
			out = append(out, r)
		}
	}
	return out
}

// where is the rows the user may see that satisfy pred (nil: all).
func (w *leakWorld) where(user string, pred func(*leakRow) bool) []*leakRow {
	var out []*leakRow
	for _, r := range w.seen(user) {
		if pred == nil || pred(r) {
			out = append(out, r)
		}
	}
	return out
}

func rowIDs(rows []*leakRow) []int64 {
	out := make([]int64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.id)
	}
	return out
}

func (w *leakWorld) idsWhere(user string, pred func(*leakRow) bool) []int64 {
	return rowIDs(w.where(user, pred))
}

// statusOf is the user's own reading status of the row (only the
// administrator was given any); no row reads as UNREAD.
func (w *leakWorld) statusOf(user string, r *leakRow) string {
	if user == "admin" && r.status != "" {
		return r.status
	}
	return "UNREAD"
}

func hasFormat(r *leakRow, f string) bool { return slices.Contains(r.formats, f) }

func hasFold(list []string, v string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, v) })
}

// matchesSearch models the list search: every word is a word of the title, or
// the query is a substring of an author name.
func matchesSearch(r *leakRow, q string) bool {
	words := strings.Fields(strings.ToLower(q))
	titleWords := strings.Fields(strings.ToLower(r.title))
	all := len(words) > 0
	for _, w := range words {
		if !slices.Contains(titleWords, w) {
			all = false
		}
	}
	if all {
		return true
	}
	for _, a := range r.authors {
		if strings.Contains(strings.ToLower(a), strings.ToLower(q)) {
			return true
		}
	}
	return false
}

// authorCounts is the author -> visible book count map the user must get.
func (w *leakWorld) authorCounts(user string) map[string]int {
	out := map[string]int{}
	for _, r := range w.seen(user) {
		for _, a := range r.authors {
			out[a]++
		}
	}
	return out
}

func (w *leakWorld) seriesCounts(user string) map[string]int {
	out := map[string]int{}
	for _, r := range w.seen(user) {
		if r.series != "" {
			out[r.series]++
		}
	}
	return out
}

func (w *leakWorld) formatCounts(user string) map[string]int {
	out := map[string]int{}
	for _, r := range w.seen(user) {
		for _, f := range r.formats {
			out[f]++
		}
	}
	return out
}

func (w *leakWorld) libraryCounts(user string) map[int64]int {
	out := map[int64]int{}
	for _, lib := range w.libs[user] {
		out[lib] = 0
	}
	for _, r := range w.seen(user) {
		out[r.lib]++
	}
	return out
}

// universe lists every author, series name or format of every row, hidden or
// not, so a path can be asked about values only a hidden copy has.
func (w *leakWorld) universe(pick func(*leakRow) []string) []string {
	var out []string
	for _, r := range w.rows {
		for _, v := range pick(r) {
			if v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	slices.Sort(out)
	return out
}

// ---------------------------------------------------------------------------
// Assertions
// ---------------------------------------------------------------------------

// leakPage is one decoded page of books.
type leakPage struct {
	ids   []int64
	total int64
}

func (w *leakWorld) pageOf(t *testing.T, rec *httptest.ResponseRecorder, what string) leakPage {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", what, rec.Code, rec.Body)
	}
	var body struct {
		Content []struct {
			ID int64 `json:"id"`
		} `json:"content"`
		Total int64 `json:"totalElements"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v: %s", what, err, rec.Body)
	}
	p := leakPage{total: body.Total}
	for _, c := range body.Content {
		p.ids = append(p.ids, c.ID)
	}
	return p
}

// listBooks is GET path?query as user, one page of up to 100 books.
func (w *leakWorld) listBooks(t *testing.T, user, path string, q url.Values) leakPage {
	t.Helper()
	if q == nil {
		q = url.Values{}
	}
	if q.Get("size") == "" {
		q.Set("size", "100")
	}
	full := path + "?" + q.Encode()
	return w.pageOf(t, w.do(user, http.MethodGet, full, nil), user+" GET "+full)
}

// name labels a book id for messages.
func (w *leakWorld) name(id int64) string {
	for _, r := range w.rows {
		if r.id == id {
			return fmt.Sprintf("%s(%d)", r.name, id)
		}
	}
	return strconv.FormatInt(id, 10)
}

// noHiddenIDs fails for every hidden copy (and, in the soft-deleted variant,
// the keeper) found among ids.
func (w *leakWorld) noHiddenIDs(t *testing.T, what string, ids []int64) {
	t.Helper()
	for _, id := range ids {
		for _, r := range w.rows {
			if r.id == id && !r.visible() {
				t.Errorf("%s leaks %s book %s", what, map[bool]string{true: "hidden", false: "deleted"}[r.hidden], w.name(id))
			}
		}
	}
}

// wantIDs asserts the exact set of ids, reporting hidden ids as leaks.
func (w *leakWorld) wantIDs(t *testing.T, what string, got, want []int64) {
	t.Helper()
	w.noHiddenIDs(t, what, got)
	g, e := sortedIDs(got...), sortedIDs(want...)
	if !slices.Equal(g, e) {
		t.Errorf("%s ids = %v, want %v", what, g, e)
	}
}

func (w *leakWorld) wantPage(t *testing.T, what string, got leakPage, want []int64) {
	t.Helper()
	w.wantIDs(t, what, got.ids, want)
	if got.total != int64(len(want)) {
		t.Errorf("%s total = %d, want %d (the count must drop by exactly the hidden number)", what, got.total, len(want))
	}
}

// wantCounts compares two name -> count maps and names every difference.
func wantCounts[K comparable](t *testing.T, what string, got, want map[K]int) {
	t.Helper()
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s count of %v = %d, want %d", what, k, got[k], n)
		}
	}
	for k, n := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s lists %v (count %d), which has no visible book", what, k, n)
		}
	}
}

// errShapeOf reduces an error response to what must not depend on whether the
// thing exists: status and body, minus the timestamp, with the requested
// subjects (ids or names, also in their escaped forms) replaced. A plain-text
// body (OPDS) is compared as written.
func errShapeOf(rec *httptest.ResponseRecorder, subjects ...string) string {
	body := rec.Body.String()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err == nil {
		delete(m, "timestamp")
		b, _ := json.Marshal(m)
		body = string(b)
	}
	for _, sub := range subjects {
		if _, err := strconv.ParseInt(sub, 10, 64); err == nil {
			re := regexp.MustCompile(`(^|[^0-9])` + sub + `([^0-9]|$)`)
			for re.MatchString(body) {
				body = re.ReplaceAllString(body, "${1}{x}${2}")
			}
			continue
		}
		for _, form := range []string{url.PathEscape(sub), url.QueryEscape(sub), sub} {
			body = strings.ReplaceAll(body, form, "{x}")
		}
	}
	return fmt.Sprintf("%d %s", rec.Code, body)
}

func errShape(rec *httptest.ResponseRecorder, ids ...int64) string {
	subs := make([]string, len(ids))
	for i, id := range ids {
		subs[i] = strconv.FormatInt(id, 10)
	}
	return errShapeOf(rec, subs...)
}

// sameShape asserts got answers like ref (the same thing, never existing) and,
// with wantStatus != 0, with that status.
func sameShape(t *testing.T, what string, got, ref *httptest.ResponseRecorder, wantStatus int, subjects, refSubjects []string) {
	t.Helper()
	if wantStatus != 0 && got.Code != wantStatus {
		t.Errorf("%s = %d %s, want %d", what, got.Code, got.Body, wantStatus)
	}
	if wantStatus != 0 && ref.Code != wantStatus {
		t.Errorf("%s: the reference answer for a never-existing subject = %d %s, want %d", what, ref.Code, ref.Body, wantStatus)
	}
	if g, n := errShapeOf(got, subjects...), errShapeOf(ref, refSubjects...); g != n {
		t.Errorf("%s differs from the answer for a never-existing subject:\n  got:   %s\n  never: %s", what, g, n)
	}
}

// decodeBody decodes JSON or fails the test.
func (w *leakWorld) decodeBody(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("decoding %s: %v", b, err)
	}
}

// expectOK is GET path as user, requiring 200, returning the body.
func (w *leakWorld) expectOK(t *testing.T, user, path string) []byte {
	t.Helper()
	rec := w.do(user, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s GET %s = %d %s, want 200", user, path, rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

// sameAsNever asks mk about every id that must not be reachable and about an
// id that never existed; the two answers must be byte-identical bar the id, so
// the response is no existence oracle (CHK407). With wantStatus != 0 the
// answer must also carry that status.
func (w *leakWorld) sameAsNever(t *testing.T, what string, ids []int64, wantStatus int, mk func(id int64) *httptest.ResponseRecorder) {
	t.Helper()
	never := mk(leakNeverID)
	for _, id := range ids {
		sameShape(t, what+" of "+w.name(id), mk(id), never, wantStatus,
			[]string{strconv.FormatInt(id, 10)}, []string{strconv.FormatInt(leakNeverID, 10)})
	}
}

// unreachable are the ids per-book routes must answer 404 for: every hidden
// copy, and the keeper while it is soft-deleted.
func (w *leakWorld) unreachable() []int64 {
	var out []int64
	for _, r := range w.rows {
		if !r.visible() && r.name != "D1" {
			out = append(out, r.id)
		}
	}
	return out
}

// ownerRow reads one column of a book straight from the table.
func (w *leakWorld) queryInt(sql string, args ...any) int64 {
	w.t.Helper()
	var n int64
	if err := w.s.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// nameOf is the model name of a book id ("" when it is not in the world).
func (w *leakWorld) nameOf(id int64) string {
	for _, r := range w.rows {
		if r.id == id {
			return r.name
		}
	}
	return ""
}
