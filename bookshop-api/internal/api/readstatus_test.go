package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Read-status isolation (US6, A55): UNREAD is the absence of a row; only
// READING and READ are stored, per user. Contract: rest-additions.md.

// rsFixture is a library of three books and two readers who may both see it.
type rsFixture struct {
	admin, alice, bob  *server
	lib                int64
	dune, messiah, neu int64
	pool               *pgxpool.Pool
}

// sqlPool opens a side connection for seeding and asserting row presence. It
// deliberately does not use postgres.TestPool, which truncates the database.
func rsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func rsAddUser(t *testing.T, admin *server, name string, libs []int64) {
	t.Helper()
	admin.expect(admin.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": name, "password": name + "password", "email": nil,
		"admin": false, "permissions": map[string]bool{"CAN_DOWNLOAD": true},
		"libraryIds": libs,
	}), http.StatusNoContent)
}

// as returns a second client over the same application, logged in as user.
func (s *server) as(user string) *server {
	c := &server{t: s.t, handler: s.handler, root: s.root}
	c.login(user, user+"password")
	return c
}

func newRSFixture(t *testing.T) *rsFixture {
	t.Helper()
	admin := newServer(t).asAdmin()
	pool := rsPool(t)

	writeEPUBWith(t, admin.root, "Dune.epub", "Dune", "Frank Herbert")
	writeEPUBWith(t, admin.root, "Messiah.epub", "Dune Messiah", "Frank Herbert")
	writeEPUBWith(t, admin.root, "Neuromancer.epub", "Neuromancer", "William Gibson")
	lib := admin.createLibrary("Fiction")
	admin.scan(lib)

	rsAddUser(t, admin, "alice", []int64{lib})
	rsAddUser(t, admin, "bob", []int64{lib})

	f := &rsFixture{admin: admin, lib: lib, pool: pool}
	ids := map[string]int64{}
	page := admin.raw(admin.expect(admin.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	for _, b := range page["content"].([]any) {
		m := b.(map[string]any)
		ids[m["metadata"].(map[string]any)["title"].(string)] = int64(m["id"].(float64))
	}
	f.dune, f.messiah, f.neu = ids["Dune"], ids["Dune Messiah"], ids["Neuromancer"]
	if f.dune == 0 || f.messiah == 0 || f.neu == 0 {
		t.Fatalf("seeded books not found: %v", ids)
	}
	f.alice, f.bob = admin.as("alice"), admin.as("bob")
	return f
}

func (f *rsFixture) set(c *server, book int64, status string) *httptest.ResponseRecorder {
	return c.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/read-status", book),
		map[string]any{"status": status})
}

func (f *rsFixture) statusOf(c *server, book int64) any {
	rec := c.expect(c.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", book), nil), http.StatusOK)
	return c.raw(rec)["readStatus"]
}

func (f *rsFixture) total(c *server, query string) float64 {
	rec := c.expect(c.do(http.MethodGet, "/api/v1/books?"+query, nil), http.StatusOK)
	return c.raw(rec)["totalElements"].(float64)
}

func (f *rsFixture) rows(t *testing.T, where string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM user_book_status WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *rsFixture) userID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := f.pool.QueryRow(context.Background(),
		"SELECT id FROM users WHERE username = $1", name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReadStatusIsPerUser(t *testing.T) {
	f := newRSFixture(t)

	rec := f.alice.expect(f.set(f.alice, f.dune, "READ"), http.StatusOK)
	body := f.alice.raw(rec)
	if body["status"] != "READ" || body["bookId"] != float64(f.dune) || body["updatedAt"] == nil {
		t.Errorf("setter body = %v, want bookId/status READ/updatedAt", body)
	}

	if got := f.statusOf(f.alice, f.dune); got != "READ" {
		t.Errorf("alice sees readStatus %v, want READ", got)
	}
	if got := f.statusOf(f.bob, f.dune); got != "UNREAD" {
		t.Errorf("bob sees readStatus %v, want UNREAD", got)
	}
	if got := f.statusOf(f.alice, f.neu); got != "UNREAD" {
		t.Errorf("untouched book readStatus = %v, want UNREAD", got)
	}

	if n := f.total(f.alice, "readStatus=READ"); n != 1 {
		t.Errorf("alice readStatus=READ = %v, want 1", n)
	}
	if n := f.total(f.bob, "readStatus=READ"); n != 0 {
		t.Errorf("bob readStatus=READ = %v, want 0", n)
	}
	// The list resource carries the field too.
	page := f.bob.raw(f.bob.expect(f.bob.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	for _, b := range page["content"].([]any) {
		if b.(map[string]any)["readStatus"] != "UNREAD" {
			t.Errorf("bob's list item readStatus = %v, want UNREAD", b.(map[string]any)["readStatus"])
		}
	}
}

func TestReadStatusInUnassignedLibraryIs404(t *testing.T) {
	f := newRSFixture(t)
	rsAddUser(t, f.admin, "outsider", []int64{})
	out := f.admin.as("outsider")

	rec := f.set(out, f.dune, "READ")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body)
	}
	if code := out.raw(rec)["code"]; code != "BOOK_NOT_FOUND" {
		t.Errorf("code = %v, want BOOK_NOT_FOUND", code)
	}
	if n := f.rows(t, "user_id = $1", f.userID(t, "outsider")); n != 0 {
		t.Errorf("%d rows stored for a refused request, want 0", n)
	}
}

func TestReadStatusRejectsInvalidValues(t *testing.T) {
	f := newRSFixture(t)

	for _, bad := range []string{"FINISHED", "read", ""} {
		rec := f.set(f.alice, f.dune, bad)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("status %q = %d, want 400: %s", bad, rec.Code, rec.Body)
			continue
		}
		if code := f.alice.raw(rec)["code"]; code != "VALIDATION_FAILED" {
			t.Errorf("status %q code = %v, want VALIDATION_FAILED", bad, code)
		}
	}
	// A missing body field is equally invalid.
	rec := f.alice.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/read-status", f.dune), map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty body = %d, want 400", rec.Code)
	}
	if n := f.rows(t, "true"); n != 0 {
		t.Errorf("%d rows stored after invalid requests, want 0", n)
	}
}

func TestReadStatusUnreadDeletesTheRow(t *testing.T) {
	f := newRSFixture(t)
	alice := f.userID(t, "alice")

	f.alice.expect(f.set(f.alice, f.dune, "READING"), http.StatusOK)
	if n := f.rows(t, "user_id = $1 AND book_id = $2 AND status = 'READING'", alice, f.dune); n != 1 {
		t.Fatalf("READING rows = %d, want 1", n)
	}

	rec := f.alice.expect(f.set(f.alice, f.dune, "UNREAD"), http.StatusOK)
	if got := f.alice.raw(rec)["status"]; got != "UNREAD" {
		t.Errorf("setter status = %v, want UNREAD", got)
	}
	if n := f.rows(t, "user_id = $1 AND book_id = $2", alice, f.dune); n != 0 {
		t.Errorf("rows after UNREAD = %d, want 0 (UNREAD is the absence of a row)", n)
	}
	if got := f.statusOf(f.alice, f.dune); got != "UNREAD" {
		t.Errorf("readStatus = %v, want UNREAD", got)
	}

	// Idempotent on a book that never had a row.
	f.alice.expect(f.set(f.alice, f.neu, "UNREAD"), http.StatusOK)
}

func TestReadStatusFilterORsValuesAndANDsOtherFilters(t *testing.T) {
	f := newRSFixture(t)
	f.alice.expect(f.set(f.alice, f.dune, "READING"), http.StatusOK)
	f.alice.expect(f.set(f.alice, f.neu, "READ"), http.StatusOK)

	if n := f.total(f.alice, "readStatus=READING&readStatus=READ"); n != 2 {
		t.Errorf("READING|READ = %v, want 2", n)
	}
	if n := f.total(f.alice, "readStatus=READING"); n != 1 {
		t.Errorf("READING = %v, want 1", n)
	}
	if n := f.total(f.alice, "readStatus=UNREAD"); n != 1 {
		t.Errorf("UNREAD = %v, want 1 (Messiah)", n)
	}
	// ANDed with author: Herbert wrote Dune (READING) and Messiah (UNREAD).
	if n := f.total(f.alice, "readStatus=READING&readStatus=READ&author=Frank+Herbert"); n != 1 {
		t.Errorf("(READING|READ) AND Herbert = %v, want 1", n)
	}
	if n := f.total(f.alice, "readStatus=READING&author=William+Gibson"); n != 0 {
		t.Errorf("READING AND Gibson = %v, want 0", n)
	}
}

func TestReadStatusUnknownParametersAreIgnored(t *testing.T) {
	f := newRSFixture(t)
	f.alice.expect(f.set(f.alice, f.dune, "READ"), http.StatusOK)

	if n := f.total(f.alice, "bogus=1&readStatus=READ"); n != 1 {
		t.Errorf("unknown param changed the result: %v, want 1", n)
	}
	if n := f.total(f.alice, "bogus=1"); n != 3 {
		t.Errorf("unknown param alone: %v, want 3", n)
	}
}

func TestReadStatusRowsCascadeWithUserAndBook(t *testing.T) {
	f := newRSFixture(t)
	ctx := context.Background()
	alice, bob := f.userID(t, "alice"), f.userID(t, "bob")

	f.alice.expect(f.set(f.alice, f.dune, "READ"), http.StatusOK)
	f.alice.expect(f.set(f.alice, f.messiah, "READING"), http.StatusOK)
	f.bob.expect(f.set(f.bob, f.dune, "READ"), http.StatusOK)
	if n := f.rows(t, "true"); n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}

	if _, err := f.pool.Exec(ctx, "DELETE FROM books WHERE id = $1", f.dune); err != nil {
		t.Fatal(err)
	}
	if n := f.rows(t, "book_id = $1", f.dune); n != 0 {
		t.Errorf("rows for the deleted book = %d, want 0", n)
	}
	if n := f.rows(t, "user_id = $1", alice); n != 1 {
		t.Errorf("alice rows after book delete = %d, want 1", n)
	}

	if _, err := f.pool.Exec(ctx, "DELETE FROM users WHERE id = $1", alice); err != nil {
		t.Fatal(err)
	}
	if n := f.rows(t, "user_id = $1", alice); n != 0 {
		t.Errorf("rows for the deleted user = %d, want 0", n)
	}
	_ = bob
}
