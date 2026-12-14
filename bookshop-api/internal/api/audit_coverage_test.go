package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// memAudit is an in-memory audit.Store: it records appended rows.
type memAudit struct {
	auditlog.Store
	mu      sync.Mutex
	entries []auditlog.Entry
}

func (m *memAudit) Append(_ context.Context, e auditlog.Entry) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, e)
	return int64(len(m.entries)), nil
}

// of returns the rows with the given action.
func (m *memAudit) of(action string) []auditlog.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []auditlog.Entry
	for _, e := range m.entries {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func (m *memAudit) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

type fakeSessions struct {
	mu      sync.Mutex
	revoked []string
	err     error
}

func (f *fakeSessions) Revoke(userID int64, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, fmt.Sprintf("%d:%s", userID, reason))
	return f.err
}
func (f *fakeSessions) Invalidate(int64) {}

func newAuditServer(t *testing.T) (*server, *memAudit, *fakeSessions) {
	t.Helper()
	store := &memAudit{}
	sess := &fakeSessions{}
	s := newServerFull(t, nil, nil, []func(*handler.User){func(u *handler.User) { u.Sessions = sess }}, store).asAdmin()
	return s, store, sess
}

func libPath(id int64) string { return fmt.Sprintf("/api/v1/libraries/%d", id) }

func TestAuditLibraryCreateUpdateDelete(t *testing.T) {
	s, store, _ := newAuditServer(t)
	base := store.count() // setup/login rows

	// Invalid create appends nothing.
	s.expect(s.do(http.MethodPost, "/api/v1/libraries", map[string]any{"name": "", "paths": []string{}}), http.StatusBadRequest)
	if store.count() != base {
		t.Fatalf("invalid create appended rows: %+v", store.entries)
	}

	id := s.createLibrary("Fiction")
	rows := store.of(auditlog.ActionLibraryCreate)
	if len(rows) != 1 {
		t.Fatalf("LIBRARY_CREATE rows = %d", len(rows))
	}
	if e := rows[0]; e.Actor != "admin" || e.ActorID == nil || e.Details["libraryId"] != id || e.Details["name"] != "Fiction" || e.Details["watch"] != false {
		t.Errorf("create entry = %+v", e)
	}

	// Duplicate name conflict appends nothing more.
	s.expect(s.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": "Fiction", "paths": []string{"."}, "organizationMode": "AUTO_DETECT",
	}), http.StatusConflict)
	if n := len(store.of(auditlog.ActionLibraryCreate)); n != 1 {
		t.Errorf("conflicting create appended: %d rows", n)
	}

	// Watch toggle on, with mode and interval.
	s.expect(s.do(http.MethodPut, libPath(id), map[string]any{
		"watch": true, "watchMode": "POLL", "pollIntervalSeconds": 120,
	}), http.StatusOK)
	rows = store.of(auditlog.ActionLibraryUpdate)
	if len(rows) != 1 {
		t.Fatalf("LIBRARY_UPDATE rows = %d", len(rows))
	}
	d := rows[0].Details
	if d["libraryId"] != id || d["watch"] != "false->true" || d["watchMode"] != "AUTO->POLL" || d["pollIntervalSeconds"] == nil {
		t.Errorf("update details = %+v", d)
	}
	if rows[0].Actor != "admin" {
		t.Errorf("actor = %q", rows[0].Actor)
	}

	// Rename only: no watch keys.
	s.expect(s.do(http.MethodPut, libPath(id), map[string]any{"name": "Novels"}), http.StatusOK)
	rows = store.of(auditlog.ActionLibraryUpdate)
	if len(rows) != 2 || rows[1].Details["changed"] != "name" {
		t.Fatalf("rename rows = %+v", rows)
	}
	if _, ok := rows[1].Details["watch"]; ok {
		t.Errorf("rename carries watch detail: %+v", rows[1].Details)
	}

	// Invalid and unknown updates append nothing.
	s.expect(s.do(http.MethodPut, libPath(id), map[string]any{"watchMode": "BOGUS"}), http.StatusBadRequest)
	s.expect(s.do(http.MethodPut, libPath(987654), map[string]any{"name": "x"}), http.StatusNotFound)
	if n := len(store.of(auditlog.ActionLibraryUpdate)); n != 2 {
		t.Errorf("failed updates appended: %d rows", n)
	}

	// Unknown delete appends nothing; a real one appends once.
	s.expect(s.do(http.MethodDelete, libPath(987654), nil), http.StatusNotFound)
	if n := len(store.of(auditlog.ActionLibraryDelete)); n != 0 {
		t.Fatalf("failed delete appended: %d", n)
	}
	s.expect(s.do(http.MethodDelete, libPath(id), nil), http.StatusNoContent)
	rows = store.of(auditlog.ActionLibraryDelete)
	if len(rows) != 1 || rows[0].Details["libraryId"] != id || rows[0].Details["name"] != "Novels" || rows[0].Actor != "admin" {
		t.Errorf("delete rows = %+v", rows)
	}
}

func TestAuditSessionRevoke(t *testing.T) {
	s, store, sess := newAuditServer(t)

	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "bob", "password": "bobspassword", "admin": false,
	}), http.StatusNoContent)
	var bob struct {
		ID int64
	}
	var list struct {
		Content []struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
		} `json:"content"`
	}
	s.decode(s.expect(s.do(http.MethodGet, "/api/v1/users", nil), http.StatusOK), &list)
	for _, u := range list.Content {
		if u.Username == "bob" {
			bob.ID = u.ID
		}
	}
	if bob.ID == 0 {
		t.Fatalf("bob not listed: %+v", list)
	}
	path := fmt.Sprintf("/api/v1/users/%d", bob.ID)

	// Rejected reset (short password) revokes and audits nothing.
	s.expect(s.do(http.MethodPut, path+"/password", map[string]any{"newPassword": "x"}), http.StatusBadRequest)
	if n := len(store.of(auditlog.ActionSessionRevoke)); n != 0 {
		t.Fatalf("rejected reset appended %d SESSION_REVOKE", n)
	}

	// Admin reset revokes bob's sessions.
	s.expect(s.do(http.MethodPut, path+"/password", map[string]any{"newPassword": "newpassword1"}), http.StatusNoContent)
	rows := store.of(auditlog.ActionSessionRevoke)
	if len(rows) != 1 {
		t.Fatalf("SESSION_REVOKE rows after reset = %d", len(rows))
	}
	if e := rows[0]; e.Actor != "admin" || e.Details["userId"] != bob.ID || e.Details["reason"] != "PASSWORD_RESET" || e.Details["delivered"] != true {
		t.Errorf("reset entry = %+v", e)
	}

	// Delete revokes again with USER_DELETED.
	s.expect(s.do(http.MethodDelete, path, nil), http.StatusNoContent)
	rows = store.of(auditlog.ActionSessionRevoke)
	if len(rows) != 2 || rows[1].Details["reason"] != "USER_DELETED" || rows[1].Details["userId"] != bob.ID {
		t.Errorf("delete rows = %+v", rows)
	}
	if len(sess.revoked) != 2 {
		t.Errorf("hub revokes = %v", sess.revoked)
	}

	// Deleting an unknown user changes nothing.
	s.expect(s.do(http.MethodDelete, "/api/v1/users/987654", nil), http.StatusNotFound)
	if n := len(store.of(auditlog.ActionSessionRevoke)); n != 2 {
		t.Errorf("failed delete appended: %d", n)
	}
}

func TestAuditTaskCancel(t *testing.T) {
	s, store, _ := newAuditServer(t)

	// Unknown task: nothing appended.
	s.expect(s.do(http.MethodDelete, "/api/v1/tasks/does-not-exist", nil), http.StatusNotFound)
	if n := len(store.of(auditlog.ActionTaskCancel)); n != 0 {
		t.Fatalf("unknown cancel appended %d", n)
	}

	for i := range 400 {
		writeEPUB(t, s.root, fmt.Sprintf("fiction/Book%03d.epub", i), fmt.Sprintf("Book %d", i))
	}
	lib := s.createLibrary("Fiction")
	started := s.expect(s.do(http.MethodPost, fmt.Sprintf("/api/v1/libraries/%d/scan", lib), nil), http.StatusAccepted)
	id := s.raw(started)["id"].(string)

	s.expect(s.do(http.MethodDelete, "/api/v1/tasks/"+id, nil), http.StatusNoContent)
	rows := store.of(auditlog.ActionTaskCancel)
	if len(rows) != 1 {
		t.Fatalf("TASK_CANCEL rows = %d", len(rows))
	}
	if e := rows[0]; e.Actor != "admin" || e.Details["taskId"] != id || e.Details["libraryId"] != lib {
		t.Errorf("cancel entry = %+v", e)
	}
	waitForTask(t, s, id)

	// Cancelling a finished task is refused and appends nothing.
	s.expect(s.do(http.MethodDelete, "/api/v1/tasks/"+id, nil), http.StatusBadRequest)
	if n := len(store.of(auditlog.ActionTaskCancel)); n != 1 {
		t.Errorf("finished cancel appended: %d", n)
	}
}

// ---- TestAuditCoverage (AC-W4-2) ----

const coverageWrongPassword = "wrong-pw-coverage-4417"

// auditIDs is the set of row ids stored for an action.
func (s *server) auditIDs(action string) map[int64]bool {
	s.t.Helper()
	ids := map[int64]bool{}
	for _, e := range s.auditRows(action) {
		ids[e.ID] = true
	}
	return ids
}

// anonymous is the same router without a bearer token.
func (s *server) anonymous() *server {
	return &server{t: s.t, handler: s.handler, root: s.root, audit: s.audit}
}

// createUserID creates a non-admin account and returns its id.
func (s *server) createUserID(username string) int64 {
	s.t.Helper()
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": username, "password": "userpassword1", "admin": false,
	}), http.StatusNoContent)
	var list struct {
		Content []struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
		} `json:"content"`
	}
	s.decode(s.expect(s.do(http.MethodGet, "/api/v1/users", nil), http.StatusOK), &list)
	for _, u := range list.Content {
		if u.Username == username {
			return u.ID
		}
	}
	s.t.Fatalf("user %s not listed", username)
	return 0
}

// firstBookID scans one EPUB and returns the id of the book it produced.
func (s *server) firstBookID() int64 {
	s.t.Helper()
	writeEPUB(s.t, s.root, "fiction/Dune.epub", "Dune")
	lib := s.createLibrary("Fiction")
	if body := s.scan(lib); body["status"] != "COMPLETED" {
		s.t.Fatalf("scan = %v", body)
	}
	var page struct {
		Content []struct {
			ID int64 `json:"id"`
		} `json:"content"`
	}
	s.decode(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK), &page)
	if len(page.Content) != 1 {
		s.t.Fatalf("books = %+v, want 1", page.Content)
	}
	return page.Content[0].ID
}

// TestAuditCoverage checks AC-W4-2: every audit action (the original seven
// plus the architecture 6.3 additions) yields exactly one row, with an actor,
// a remote address (HTTP-originated actions) and a UTC time, read back from
// the real audit store. Rows are counted as a delta around the step under
// test, so the setup that precedes it cannot be mistaken for it.
func TestAuditCoverage(t *testing.T) {
	type state struct {
		s          *server
		userID     int64
		bookID     int64
		taskID     string
		lib        int64
		refresh    string
		proposalID int64
		dup        *dupSeed // duplicate-review fixture
		ids        []int64  // its books: keeper first
	}
	// dupPrepare seeds a library with a keeper and two identical copies; hidden
	// copies are hidden through the store-level helper (not audited).
	dupPrepare := func(hidden bool) func(*testing.T, *state) {
		return func(t *testing.T, st *state) {
			st.dup = &dupSeed{t: t, s: st.s, lib: st.s.createLibrary("Dup")}
			k, c1 := st.dup.pair("Coverage Dup", "Coverage Author")
			c2 := st.dup.add(dupBook{title: "Coverage Dup", authors: dupAuthors("Coverage Author")})
			st.ids = []int64{k, c1, c2}
			if hidden {
				st.dup.hide(k, c1, c2)
			}
		}
	}

	cases := []struct {
		action string
		// system marks rows written by a background worker: no request, so no
		// remote address is expected.
		system  bool
		actor   string // expected actor snapshot
		skip    string
		prepare func(t *testing.T, st *state)
		act     func(t *testing.T, st *state)
		check   func(t *testing.T, e auditlog.Entry)
	}{
		{
			action: auditlog.ActionLibraryScanStart, actor: "admin",
			prepare: func(t *testing.T, st *state) {
				writeEPUB(t, st.s.root, "fiction/Dune.epub", "Dune")
				st.lib = st.s.createLibrary("Fiction")
			},
			act: func(t *testing.T, st *state) { st.s.scan(st.lib) },
		},
		{
			action: auditlog.ActionUserCreate, actor: "admin",
			act: func(t *testing.T, st *state) { st.s.createUserID("bob") },
		},
		{
			action: auditlog.ActionUserPermissionsChange, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.userID = st.s.createUserID("bob") },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPut, fmt.Sprintf("/api/v1/users/%d", st.userID),
					map[string]any{"permissions": map[string]bool{"CAN_DOWNLOAD": true}}), http.StatusOK)
			},
		},
		{
			action: auditlog.ActionUserDelete, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.userID = st.s.createUserID("bob") },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", st.userID), nil), http.StatusNoContent)
			},
		},
		{
			action: auditlog.ActionUserPasswordChange, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.userID = st.s.createUserID("bob") },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPut, fmt.Sprintf("/api/v1/users/%d/password", st.userID),
					map[string]any{"newPassword": "newpassword1"}), http.StatusNoContent)
			},
		},
		{
			action: auditlog.ActionBookDelete, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.bookID = st.s.firstBookID() },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d", st.bookID), nil), http.StatusNoContent)
			},
		},
		{
			action: auditlog.ActionBookFileDelete, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.bookID = st.s.firstBookID() },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", st.bookID), nil), http.StatusNoContent)
			},
		},
		{
			action: auditlog.ActionLoginSuccess, actor: "admin",
			act: func(t *testing.T, st *state) {
				st.s.anonymous().expect(st.s.anonymous().do(http.MethodPost, "/api/v1/auth/login",
					map[string]any{"username": "admin", "password": "adminpassword"}), http.StatusOK)
			},
		},
		{
			action: auditlog.ActionLoginFailure, actor: "anonymous",
			act: func(t *testing.T, st *state) {
				a := st.s.anonymous()
				a.expect(a.do(http.MethodPost, "/api/v1/auth/login",
					map[string]any{"username": "admin", "password": coverageWrongPassword}), http.StatusUnauthorized)
			},
			check: func(t *testing.T, e auditlog.Entry) {
				// The whole details object, not a chosen key: the attempted
				// password must not appear anywhere in it.
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(blob), coverageWrongPassword) {
					t.Errorf("LOGIN_FAILURE details contain the attempted password: %s", blob)
				}
				if strings.Contains(strings.ToLower(string(blob)), "password") {
					t.Errorf("LOGIN_FAILURE details mention a password field: %s", blob)
				}
			},
		},
		{
			action: auditlog.ActionLogout, actor: "admin",
			prepare: func(t *testing.T, st *state) {
				a := st.s.anonymous()
				var tokens struct {
					RefreshToken string `json:"refreshToken"`
				}
				a.decode(a.expect(a.do(http.MethodPost, "/api/v1/auth/login",
					map[string]any{"username": "admin", "password": "adminpassword"}), http.StatusOK), &tokens)
				st.refresh = tokens.RefreshToken
			},
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPost, "/api/v1/auth/logout",
					map[string]any{"refreshToken": st.refresh}), http.StatusNoContent)
			},
		},
		{
			// asAdmin's own login already spent 1 of the 10 tokens for this
			// RemoteAddr, so 9 more attempts pass (401) and the 10th is the
			// 11th login overall: refused with exactly one row.
			action: auditlog.ActionLoginRateLimited, actor: "anonymous",
			act: func(t *testing.T, st *state) {
				a := st.s.anonymous()
				for i := 1; i <= 9; i++ {
					a.expect(a.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
						"username": fmt.Sprintf("ghost%d", i), "password": coverageWrongPassword,
					}), http.StatusUnauthorized)
				}
				a.expect(a.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
					"username": "ghost10", "password": coverageWrongPassword,
				}), http.StatusTooManyRequests)
			},
		},
		{
			// The refresh bucket is independent of login: 10 pass (401, bogus
			// token), the 11th is refused.
			action: auditlog.ActionRefreshRateLimited, actor: "anonymous",
			act: func(t *testing.T, st *state) {
				a := st.s.anonymous()
				for i := 1; i <= 10; i++ {
					a.expect(a.do(http.MethodPost, "/api/v1/auth/refresh",
						map[string]any{"refreshToken": "bogus"}), http.StatusUnauthorized)
				}
				a.expect(a.do(http.MethodPost, "/api/v1/auth/refresh",
					map[string]any{"refreshToken": "bogus"}), http.StatusTooManyRequests)
			},
		},
		{
			// Setup runs on a fresh install, so this case has no admin.
			action: auditlog.ActionSetupCompleted, actor: "admin",
			act: func(t *testing.T, st *state) { st.s.asAdmin() },
		},
		{
			action: auditlog.ActionLibraryCreate, actor: "admin",
			act: func(t *testing.T, st *state) { st.s.createLibrary("Fiction") },
		},
		{
			action: auditlog.ActionLibraryUpdate, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.lib = st.s.createLibrary("Fiction") },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPut, libPath(st.lib), map[string]any{"name": "Novels"}), http.StatusOK)
			},
		},
		{
			action: auditlog.ActionLibraryDelete, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.lib = st.s.createLibrary("Fiction") },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodDelete, libPath(st.lib), nil), http.StatusNoContent)
			},
		},
		{
			action: auditlog.ActionSettingsUpdate, actor: "admin",
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPut, "/api/v1/settings", map[string]any{"appName": "My Shelf"}), http.StatusOK)
			},
		},
		{
			action: auditlog.ActionTaskCancel, actor: "admin",
			prepare: func(t *testing.T, st *state) {
				for i := range 400 {
					writeEPUB(t, st.s.root, fmt.Sprintf("fiction/Book%03d.epub", i), fmt.Sprintf("Book %d", i))
				}
				st.lib = st.s.createLibrary("Fiction")
				started := st.s.expect(st.s.do(http.MethodPost, fmt.Sprintf("/api/v1/libraries/%d/scan", st.lib), nil), http.StatusAccepted)
				st.taskID = st.s.raw(started)["id"].(string)
			},
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodDelete, "/api/v1/tasks/"+st.taskID, nil), http.StatusNoContent)
				waitForTask(t, st.s, st.taskID)
			},
		},
		{
			action: auditlog.ActionAuditVerifyStart, actor: "admin",
			act: func(t *testing.T, st *state) {
				started := st.s.expect(st.s.do(http.MethodPost, "/api/v1/audit-logs/verify", nil), http.StatusAccepted)
				waitForTask(t, st.s, st.s.raw(started)["id"].(string))
			},
		},
		{
			action: auditlog.ActionBooksPurge, system: true, actor: "system",
			prepare: func(t *testing.T, st *state) {
				st.bookID = st.s.firstBookID()
				st.s.expect(st.s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d", st.bookID), nil), http.StatusNoContent)
			},
			act: func(t *testing.T, st *state) {
				pool := coveragePool(t)
				if _, err := pool.Exec(context.Background(),
					`UPDATE books SET deleted_at = now() - interval '31 days' WHERE id = $1`, st.bookID); err != nil {
					t.Fatal(err)
				}
				covers, err := cover.New(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				w := jobs.NewDeletedBooksCleanupWorker(jobs.Deps{
					Pool: pool, Tasks: postgres.NewTaskStore(pool), Books: postgres.NewBookStore(pool),
					Covers: covers, Audit: jobs.NewAuditRecorder(st.s.audit),
				})
				job := &river.Job[jobs.CleanupArgs]{JobRow: &rivertype.JobRow{}, Args: jobs.CleanupArgs{V: 1, RetentionDays: 30}}
				if err := w.Work(context.Background(), job); err != nil {
					t.Fatalf("cleanup worker: %v", err)
				}
			},
		},
		{
			action: auditlog.ActionAuditPurge, system: true, actor: "system",
			prepare: func(t *testing.T, st *state) {
				// A row older than the 7-day minimum retention, appended to
				// the real chain so the purge has something to delete.
				if _, err := st.s.audit.Append(context.Background(), auditlog.Entry{
					OccurredAt: time.Now().Add(-30 * 24 * time.Hour),
					Action:     auditlog.ActionSettingsUpdate, Actor: "admin",
					Details: map[string]any{"changed": "old"},
				}); err != nil {
					t.Fatal(err)
				}
			},
			act: func(t *testing.T, st *state) {
				pool := coveragePool(t)
				w := jobs.NewAuditRetentionWorker(jobs.Deps{
					Pool: pool, Tasks: postgres.NewTaskStore(pool), AuditStore: st.s.audit,
				})
				job := &river.Job[jobs.AuditRetentionArgs]{JobRow: &rivertype.JobRow{},
					Args: jobs.AuditRetentionArgs{V: jobs.AuditRetentionArgsVersion, RetentionDays: 7}}
				if err := w.Work(context.Background(), job); err != nil {
					t.Fatalf("audit retention worker: %v", err)
				}
			},
		},
		{
			action: auditlog.ActionSessionRevoke, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.userID = st.s.createUserID("bob") },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPut, fmt.Sprintf("/api/v1/users/%d/password", st.userID),
					map[string]any{"newPassword": "newpassword1"}), http.StatusNoContent)
			},
		},
		{
			action: auditlog.ActionOPDSAuthFailed, actor: "anonymous",
			act: func(t *testing.T, st *state) {
				rec := coverageOPDSGet(st.s, "reader", coverageWrongPassword)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("wrong OPDS credential = %d, want 401", rec.Code)
				}
			},
			check: func(t *testing.T, e auditlog.Entry) {
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(blob), coverageWrongPassword) {
					t.Errorf("OPDS_AUTH_FAILED details contain the presented secret: %s", blob)
				}
			},
		},
		{
			// Ten failures drain the address bucket; the 11th request is
			// refused with exactly one OPDS_RATE_LIMITED row.
			action: auditlog.ActionOPDSRateLimited, actor: "anonymous",
			act: func(t *testing.T, st *state) {
				for i := 1; i <= 10; i++ {
					if rec := coverageOPDSGet(st.s, fmt.Sprintf("ghost%d", i), coverageWrongPassword); rec.Code != http.StatusUnauthorized {
						t.Fatalf("failure %d = %d, want 401", i, rec.Code)
					}
				}
				if rec := coverageOPDSGet(st.s, "ghost11", coverageWrongPassword); rec.Code != http.StatusTooManyRequests {
					t.Fatalf("11th OPDS failure = %d, want 429", rec.Code)
				}
			},
		},
		{
			action: auditlog.ActionMetadataUpdate, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.bookID = st.s.firstBookID() },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/metadata", st.bookID),
					map[string]any{"publisher": "Coverage Secret House", "tagsLocked": true}), http.StatusOK)
			},
			check: func(t *testing.T, e auditlog.Entry) {
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				// Field names and lock changes, never values.
				if strings.Contains(string(blob), "Coverage Secret House") {
					t.Errorf("METADATA_UPDATE details contain a value: %s", blob)
				}
				for _, want := range []string{"publisher", "tags:locked", "MANUAL"} {
					if !strings.Contains(string(blob), want) {
						t.Errorf("METADATA_UPDATE details %s lack %q", blob, want)
					}
				}
			},
		},
		// M2 metadata actions are registered ahead of their emitters (T009); each
		// emitting task replaces its skip with a real case.
		{
			action: auditlog.ActionCoverUpdate, actor: "admin",
			prepare: func(t *testing.T, st *state) {
				st.bookID = st.s.firstBookID()
				st.s.mdSvc.Fetcher = coverFetcherStub(t, map[string][]byte{"covers.example.test": coverTestPNG(t, 8, 12)})
			},
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPost, fmt.Sprintf("/api/v1/books/%d/cover/fetch", st.bookID),
					map[string]any{"url": "http://covers.example.test/secret/path/c.png?token=hunter2#frag"}), http.StatusOK)
			},
			check: func(t *testing.T, e auditlog.Entry) {
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				// The URL host and the source only: never path, query or fragment.
				for _, bad := range []string{"secret", "hunter2", "frag", "http://", "c.png"} {
					if strings.Contains(string(blob), bad) {
						t.Errorf("COVER_UPDATE details leak %q: %s", bad, blob)
					}
				}
				for _, want := range []string{"covers.example.test", "coverSource", "MANUAL"} {
					if !strings.Contains(string(blob), want) {
						t.Errorf("COVER_UPDATE details %s lack %q", blob, want)
					}
				}
			},
		},
		{
			action: auditlog.ActionMetadataRefreshStart, actor: "admin",
			prepare: func(t *testing.T, st *state) {
				writeEPUBWith(t, st.s.root, "cov/refresh.epub", "Coverage Secret Title", "Secret Author")
				st.lib = st.s.createLibrary("Coverage Refresh")
				st.s.scan(st.lib)
			},
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPost, "/api/v1/metadata/refresh",
					map[string]any{"libraryId": st.lib, "mode": "OVERWRITE"}), http.StatusAccepted)
			},
			check: func(t *testing.T, e auditlog.Entry) {
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				// Scope summary and options only: no titles, authors or book ids.
				for _, bad := range []string{"Secret", "bookIds"} {
					if strings.Contains(string(blob), bad) {
						t.Errorf("METADATA_REFRESH_START details leak %q: %s", bad, blob)
					}
				}
				for _, want := range []string{"taskId", "OVERWRITE", "library", "itemCount", "review"} {
					if !strings.Contains(string(blob), want) {
						t.Errorf("METADATA_REFRESH_START details %s lack %q", blob, want)
					}
				}
			},
		},
		{
			action: auditlog.ActionMetadataProposalsApply, actor: "admin",
			prepare: func(t *testing.T, st *state) {
				st.bookID = st.s.firstBookID()
				st.proposalID = seedProposal(t, st.s, st.bookID, 88, "Coverage Secret House")
			},
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPost, "/api/v1/metadata/proposals/apply",
					map[string]any{"items": []map[string]any{{"id": st.proposalID}}}), http.StatusOK)
			},
			check: func(t *testing.T, e auditlog.Entry) {
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				// Counts and field names, never values.
				for _, bad := range []string{"Secret", "http"} {
					if strings.Contains(string(blob), bad) {
						t.Errorf("METADATA_PROPOSALS_APPLY details leak %q: %s", bad, blob)
					}
				}
				for _, want := range []string{"publisher", "appliedProposals", "appliedFields", "skippedFields", "items"} {
					if !strings.Contains(string(blob), want) {
						t.Errorf("METADATA_PROPOSALS_APPLY details %s lack %q", blob, want)
					}
				}
			},
		},
		{
			action: auditlog.ActionMetadataProposalsReject, actor: "admin",
			prepare: func(t *testing.T, st *state) {
				st.bookID = st.s.firstBookID()
				st.proposalID = seedProposal(t, st.s, st.bookID, 55, "Coverage Secret House")
			},
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPost, "/api/v1/metadata/proposals/reject",
					map[string]any{"ids": []int64{st.proposalID}}), http.StatusOK)
			},
			check: func(t *testing.T, e auditlog.Entry) {
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(blob), "Secret") {
					t.Errorf("METADATA_PROPOSALS_REJECT details leak a value: %s", blob)
				}
				for _, want := range []string{"rejected", "ids"} {
					if !strings.Contains(string(blob), want) {
						t.Errorf("METADATA_PROPOSALS_REJECT details %s lack %q", blob, want)
					}
				}
			},
		},
		{
			action: auditlog.ActionMetadataBulkEdit, actor: "admin",
			prepare: func(t *testing.T, st *state) { st.bookID = st.s.firstBookID() },
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPost, "/api/v1/books/metadata/bulk-edit", map[string]any{
					"bookIds": []int64{st.bookID},
					"set":     map[string]any{"publisher": "Coverage Secret House"},
					"add":     map[string]any{"tags": []string{"Secret Tag"}},
					"locks":   map[string]any{"coverLocked": true},
				}), http.StatusOK)
			},
			check: func(t *testing.T, e auditlog.Entry) {
				blob, err := json.Marshal(e.Details)
				if err != nil {
					t.Fatal(err)
				}
				// Counts, field names and lock changes, never values or ids.
				for _, bad := range []string{"Secret", "bookIds"} {
					if strings.Contains(string(blob), bad) {
						t.Errorf("METADATA_BULK_EDIT details leak %q: %s", bad, blob)
					}
				}
				for _, want := range []string{"books", "updated", "publisher", "tags", "cover:locked", "MANUAL"} {
					if !strings.Contains(string(blob), want) {
						t.Errorf("METADATA_BULK_EDIT details %s lack %q", blob, want)
					}
				}
			},
		},
		{
			action: auditlog.ActionBookDuplicateHide, actor: "admin",
			prepare: dupPrepare(false),
			act: func(t *testing.T, st *state) {
				st.dup.postOK("hide", st.dup.hideReq(dupHideGroup{KeeperID: st.ids[0], BookIDs: st.ids[1:]}))
			},
		},
		{
			action: auditlog.ActionBookDuplicateUnhide, actor: "admin",
			prepare: dupPrepare(true),
			act:     func(t *testing.T, st *state) { st.dup.postOK("unhide", st.dup.idsReq(st.ids[1:]...)) },
		},
		{
			action: auditlog.ActionBookDuplicateKeeperChange, actor: "admin",
			prepare: dupPrepare(true),
			act: func(t *testing.T, st *state) {
				st.s.expect(st.s.do(http.MethodPost, keeperPath(st.ids[1]), nil), http.StatusOK)
			},
		},
		{
			action: auditlog.ActionBookDuplicateDismiss, actor: "admin",
			prepare: dupPrepare(false),
			act:     func(t *testing.T, st *state) { st.dup.postOK("dismiss", st.dup.idsReq(st.ids...)) },
		},
	}

	// Every registered action has a case (the table cannot silently lag the
	// vocabulary).
	covered := map[string]bool{}
	for _, c := range cases {
		covered[c.action] = true
	}
	for _, a := range auditlog.Actions() {
		if !covered[a] {
			t.Errorf("audit action %s has no TestAuditCoverage case", a)
		}
	}
	// Every emitter has landed (T043 was the last M2 one): no case may skip.
	for _, c := range cases {
		if c.skip != "" {
			t.Errorf("audit action %s is still skipped: %s", c.action, c.skip)
		}
	}

	for _, c := range cases {
		t.Run(c.action, func(t *testing.T) {
			if c.skip != "" {
				t.Skip(c.skip)
			}
			sess := &fakeSessions{}
			s := newServerFull(t, nil, nil,
				[]func(*handler.User){func(u *handler.User) { u.Sessions = sess }}, nil)
			st := &state{s: s}
			if c.action != auditlog.ActionSetupCompleted {
				s.asAdmin()
			}
			if c.prepare != nil {
				c.prepare(t, st)
			}

			before := s.auditIDs(c.action)
			start := time.Now().UTC().Add(-time.Second)
			c.act(t, st)

			var fresh []auditlog.Entry
			for _, e := range s.auditRows(c.action) {
				if !before[e.ID] {
					fresh = append(fresh, e)
				}
			}
			if len(fresh) != 1 {
				t.Fatalf("%s rows produced by the step = %d, want exactly 1: %+v", c.action, len(fresh), fresh)
			}
			e := fresh[0]

			if e.Actor == "" {
				t.Errorf("actor is empty: %+v", e)
			}
			if e.Actor != c.actor {
				t.Errorf("actor = %q, want %q", e.Actor, c.actor)
			}
			if !c.system && e.RemoteAddr == "" {
				t.Errorf("HTTP-originated row has no remote address: %+v", e)
			}
			if _, off := e.OccurredAt.Zone(); e.OccurredAt.Location() != time.UTC || off != 0 {
				t.Errorf("occurred_at = %v (%v, offset %d), want UTC", e.OccurredAt, e.OccurredAt.Location(), off)
			}
			if e.OccurredAt.Before(start) || e.OccurredAt.After(time.Now().UTC().Add(time.Second)) {
				t.Errorf("occurred_at = %v, not within the step window starting %v", e.OccurredAt, start)
			}
			if c.check != nil {
				c.check(t, e)
			}
		})
	}
}

// coverageOPDSGet sends a Basic-authenticated GET to the real chain-1 mount
// from a fixed client address.
func coverageOPDSGet(s *server, user, pass string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/opds", nil)
	req.RemoteAddr = "192.0.2.150:4000"
	req.SetBasicAuth(user, pass)
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

// coveragePool opens the test pool without truncating: postgres.TestPool
// empties every table, which would erase the rows the step is about to read.
func coveragePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestAuditCoverageM2Mutations (T063, NFR-03): every M2 mutation, driven
// through the shared m2Flow, writes exactly one audit row of the right action
// (and no row of any other action), and no row carries a value, a URL query or
// path, or an API key. Read-only steps (candidates) write no row.
func TestAuditCoverageM2Mutations(t *testing.T) {
	f := newM2Flow(t, false)
	s := f.s
	for _, st := range f.steps {
		before := s.allAuditIDs()
		st.run()
		var fresh []auditlog.Entry
		for id, e := range s.allAuditIDs() {
			if _, ok := before[id]; !ok {
				fresh = append(fresh, e)
			}
		}
		want := 1
		if st.action == "" {
			want = 0
		}
		if len(fresh) != want {
			t.Errorf("step %q wrote %d audit rows, want %d: %+v", st.name, len(fresh), want, fresh)
			continue
		}
		for _, e := range fresh {
			if e.Action != st.action {
				t.Errorf("step %q wrote action %s, want %s", st.name, e.Action, st.action)
			}
			blob, _ := json.Marshal(e)
			noSentinel(t, fmt.Sprintf("audit row of step %q", st.name), string(blob))
		}
	}
}
