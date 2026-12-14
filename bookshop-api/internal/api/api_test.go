package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/api"
	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/archive"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/settings"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// server is the whole wired application over a real database and a real
// temporary library, so these tests exercise the router, the security chains,
// the handlers, and the wire shapes together — the combination that a unit
// test of any one layer cannot check (api-structure.md §10).
type server struct {
	t       *testing.T
	handler http.Handler
	root    string
	token   string
	audit   auditlog.Store
	// pool and opdsAuth are the database and the chain-1 middleware behind
	// handler, kept so the OPDS tests can seed credentials and drive the
	// middleware on its own.
	pool     *pgxpool.Pool
	opdsAuth *handler.OPDSAuth
	// meta is the metadata service behind the edit and cover routes; tests
	// swap its Fetcher and Providers. data is DATA_DIR.
	mdSvc *enrich.Service
	// refreshProviders is the registry source of the refresh worker.
	refreshProviders *switchProviders
	data             string
}

const bcryptTestCost = 4 // the lowest bcrypt accepts; these tests hash often

// TestMain silences the request log. These tests drive the real router, which
// logs one line per request, and the output buries the assertions.
func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	// Package-wide no-live-dial guard (FR-016, T063): http.DefaultTransport
	// refuses every non-loopback dial for the whole run, and the run fails if
	// any was attempted.
	http.DefaultTransport = providertest.Transport(pkgLiveDial)
	code := m.Run()
	if errs := pkgLiveDial.take(); len(errs) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: live dials attempted during the api test run: %v\n", errs)
		code = 1
	}
	os.Exit(code)
}

func newServer(t *testing.T) *server { return newServerWith(t) }

// newServerWith is newServer with hooks that adjust the library handler
// before the router is built (e.g. to inject a watcher health source).
func newServerWith(t *testing.T, libOpts ...func(*handler.Library)) *server {
	t.Helper()
	return newServerOpts(t, libOpts, nil)
}

// newServerOpts is newServerWith plus hooks for the book handler.
func newServerOpts(t *testing.T, libOpts []func(*handler.Library), bookOpts []func(*handler.Book)) *server {
	t.Helper()
	return newServerFull(t, libOpts, bookOpts, nil, nil)
}

// newServerFull is newServerOpts plus hooks for the user handler and an audit
// store (Deps.Audit).
func newServerFull(t *testing.T, libOpts []func(*handler.Library), bookOpts []func(*handler.Book),
	userOpts []func(*handler.User), auditOverride auditlog.Store) *server {
	t.Helper()
	return newServerStorage(t, false, libOpts, bookOpts, userOpts, auditOverride)
}

// newServerStorage is newServerFull with the storage mode chosen, as
// READ_ONLY_STORAGE does for the running service: the path resolver refuses
// every library write and the system handler reports the mode.
func newServerStorage(t *testing.T, readOnly bool, libOpts []func(*handler.Library), bookOpts []func(*handler.Book),
	userOpts []func(*handler.User), auditOverride auditlog.Store) *server {
	t.Helper()

	pool := postgres.TestPool(t)

	base := t.TempDir()
	root := filepath.Join(base, "library")
	imp := filepath.Join(base, "import")
	data := filepath.Join(base, "data")
	for _, d := range []string{root, imp, data, filepath.Join(data, "tmp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	resolver, err := pathx.New(root, imp, readOnly)
	if err != nil {
		t.Fatal(err)
	}
	covers, err := cover.New(data)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := auth.LoadSigner(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}

	users := postgres.NewUserStore(pool)
	libraries := postgres.NewLibraryStore(pool)
	books := postgres.NewBookStore(pool)
	readStatus := postgres.NewReadStatusStore(pool)
	catalog := postgres.NewCatalogStore(pool)
	tasks := postgres.NewTaskStore(pool)
	appSettings := settings.New(postgres.NewSettingStore(pool))

	archiveOpener := &archive.Opener{Paths: resolver, TempDir: filepath.Join(data, "tmp"),
		Limits: archive.DefaultLimits()}
	libraryScanner := &scanner.Scanner{
		Paths:      resolver,
		Books:      books,
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}),
		Covers:     covers,
		// Archive support wired as cmd/bookshop does.
		Archives: libraries,
		Opener:   archiveOpener,
		TempDir:  filepath.Join(data, "tmp"),
	}
	// The refresh worker runs on its own Service copy whose providers are
	// swappable: by default none is enabled, so no test run ever reaches a
	// provider (refreshProviders.set installs a replay manager).
	refreshLedger, proposalStore := postgres.NewRefreshLedger(pool), postgres.NewProposalStore(pool)
	refreshProviders := &switchProviders{p: disabledProviders(t)}
	workerSvc := &enrich.Service{
		DB: postgres.NewDB(pool), Store: books, Covers: covers, Providers: refreshProviders,
		Ledger: refreshLedger, Proposals: proposalStore,
	}
	svc, err := jobs.New(jobs.Config{Pool: pool, Tasks: tasks, Scanner: libraryScanner, Libraries: libraries,
		AuditStore: auditlog.NewStore(pool),
		RegisterWorkers: func(w *river.Workers, d jobs.Deps) error {
			if err := jobs.RegisterDefaultWorkers(w, d); err != nil {
				return err
			}
			return jobs.RegisterMetadataRefreshWorker(w, d, jobs.MetadataRefreshDeps{
				Service: workerSvc, Ledger: refreshLedger, Proposals: proposalStore,
			})
		}})
	if err != nil {
		t.Fatal(err)
	}
	// The push hub carries the task frames of /ws; the projection publishes to it.
	hub := push.NewHub(push.Options{Verifier: signer, Users: users})
	svc.Projection().SetPublisher(hub)
	if err := svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Shutdown(ctx)
		_ = hub.Shutdown(ctx)
	})
	bookHandler := &handler.Book{
		Books: books, Libraries: libraries, ReadStatus: readStatus, Covers: covers, Paths: resolver,
		Archives: archiveOpener, Signer: signer, CoverTokenTTL: 5 * time.Minute,
	}

	libHandler := &handler.Library{Libraries: libraries, Paths: resolver, Duplicates: books}
	// Promotion frames (FR-037): the delete handler pushes book-add and health.
	bookHandler.Events = &push.BookEvents{Hub: hub, Books: books, Render: bookHandler}
	bookHandler.Health = &push.LibraryHealthEvents{Hub: hub, Build: libHandler.HealthByID}
	for _, o := range bookOpts {
		o(bookHandler)
	}

	for _, o := range libOpts {
		o(libHandler)
	}

	userHandler := &handler.User{Users: users, BcryptCost: bcryptTestCost}
	for _, o := range userOpts {
		o(userHandler)
	}

	var auditStore auditlog.Store = auditlog.NewStore(pool)
	if auditOverride != nil {
		auditStore = auditOverride
	}
	limits := handler.NewRateLimits(handler.RateLimitConfig{
		LoginPerMinute: 10, LoginBurst: 10, RefreshPerMinute: 10, RefreshBurst: 10,
		OPDSPerMinute: 10, OPDSBurst: 10,
	})
	opdsAuth := &handler.OPDSAuth{
		Users:  users,
		Limits: limits,
	}
	metaSvc := &enrich.Service{DB: postgres.NewDB(pool), Store: books, Covers: covers, Providers: noLiveProviders(t),
		Ledger: refreshLedger, Proposals: proposalStore, Queue: jobs.NewMetadataRefreshQueue(svc.Projection())}
	h := api.New(api.Deps{
		Audit:      auditStore,
		RateLimits: limits,
		OPDS:       &handler.OPDS{Books: books, Libraries: libraries, Catalog: catalog, Media: bookHandler, MediaBooks: books},
		OPDSAuth:   opdsAuth,
		Auth: &handler.Auth{
			Users: users, Refresh: postgres.NewRefreshStore(pool), Signer: signer,
			AccessTTL: 15 * time.Minute, RefreshTTL: time.Hour, BcryptCost: bcryptTestCost,
		},
		System: &handler.System{
			Users:    users,
			Settings: appSettings,
			Runtime: handler.Runtime{
				Version:         "test",
				ReadOnlyStorage: readOnly,
				LibraryRoot:     root,
				ImportRoot:      root,
			},
		},
		Users:     userHandler,
		Libraries: libHandler,
		Duplicates: &handler.Duplicates{
			Libraries: libraries, Store: books,
			Events: &push.BookEvents{Hub: hub, Books: books, Render: bookHandler},
			Health: &push.LibraryHealthEvents{Hub: hub, Build: libHandler.HealthByID},
		},
		Scan:          &handler.Scan{Libraries: libraries, Jobs: svc},
		Books:         bookHandler,
		Metadata:      &handler.Metadata{Service: metaSvc, Books: bookHandler},
		MetadataCover: &handler.MetadataCover{Service: metaSvc, Books: bookHandler},
		Enrich:        &handler.Enrich{Service: metaSvc, Tasks: tasks, Summaries: refreshLedger, Settings: appSettings},
		Proposals:     &handler.Proposals{Service: metaSvc},
		BulkEdit:      &handler.BulkEdit{Service: metaSvc},
		Providers:     &handler.Providers{Registry: liveRegistry{metaSvc}},
		Catalog:       &handler.Catalog{Catalog: catalog, Books: bookHandler},
		Tasks:         &handler.Task{Tasks: tasks, Jobs: svc},
		AuditLogs:     &handler.AuditLogs{Store: auditStore, Jobs: svc},
		Push:          hub.Handler(),
		Signer:        signer,
		UserLoader:    users,
		Settings:      appSettings,
	})

	return &server{t: t, handler: h, root: root, audit: auditStore, pool: pool, opdsAuth: opdsAuth, mdSvc: metaSvc, data: data, refreshProviders: refreshProviders}
}

// do issues a request, authenticating with the current token when there is one.
func (s *server) do(method, path string, body any) *httptest.ResponseRecorder {
	s.t.Helper()

	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		reader = bytes.NewReader(buf)
	}

	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

// asAdmin completes first-run setup and holds the resulting token.
func (s *server) asAdmin() *server {
	s.t.Helper()

	if rec := s.do(http.MethodPost, "/api/v1/setup", map[string]any{
		"username": "admin", "password": "adminpassword", "email": nil,
	}); rec.Code != http.StatusNoContent {
		s.t.Fatalf("setup = %d: %s", rec.Code, rec.Body)
	}
	s.login("admin", "adminpassword")
	return s
}

func (s *server) login(username, password string) {
	s.t.Helper()

	rec := s.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": username, "password": password,
	})
	if rec.Code != http.StatusOK {
		s.t.Fatalf("login as %s = %d: %s", username, rec.Code, rec.Body)
	}

	var tokens struct {
		AccessToken string `json:"accessToken"`
	}
	s.decode(rec, &tokens)
	s.token = tokens.AccessToken
}

func (s *server) decode(rec *httptest.ResponseRecorder, v any) {
	s.t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		s.t.Fatalf("decoding %s: %v", rec.Body, err)
	}
}

// raw decodes into a generic map so tests can assert on exact wire keys,
// including keys whose value is null — which a typed struct cannot distinguish
// from an absent key.
func (s *server) raw(rec *httptest.ResponseRecorder) map[string]any {
	s.t.Helper()
	var m map[string]any
	s.decode(rec, &m)
	return m
}

func (s *server) expect(rec *httptest.ResponseRecorder, want int) *httptest.ResponseRecorder {
	s.t.Helper()
	if rec.Code != want {
		s.t.Fatalf("status = %d, want %d: %s", rec.Code, want, rec.Body)
	}
	return rec
}

// createLibrary points a library at the whole temporary root.
func (s *server) createLibrary(name string) int64 {
	s.t.Helper()

	rec := s.expect(s.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": name, "paths": []string{"."},
		"organizationMode": "AUTO_DETECT",
		"allowedFormats":   []string{"EPUB", "PDF", "CBX"},
		"formatPriority":   []string{"EPUB", "PDF"},
		"watch":            false, "fileNamingPattern": nil,
	}), http.StatusCreated)

	var lib struct {
		ID int64 `json:"id"`
	}
	s.decode(rec, &lib)
	return lib.ID
}

// scan runs a library scan to completion through the real HTTP surface,
// polling the task exactly as a client does.
func (s *server) scan(libraryID int64) map[string]any {
	s.t.Helper()

	rec := s.expect(s.do(http.MethodPost,
		fmt.Sprintf("/api/v1/libraries/%d/scan", libraryID), nil), http.StatusAccepted)

	started := s.raw(rec)
	id, _ := started["id"].(string)
	if id == "" {
		s.t.Fatalf("scan response carries no task id: %v", started)
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		poll := s.expect(s.do(http.MethodGet, "/api/v1/tasks/"+id, nil), http.StatusOK)
		body := s.raw(poll)
		switch body["status"] {
		case "COMPLETED":
			return body
		case "FAILED", "CANCELLED":
			return body
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("scan %s did not finish", id)
	return nil
}

// ---------------------------------------------------------------------------
// First run and authentication
// ---------------------------------------------------------------------------

// No default credentials exist at any point (input.md §2B): the API is
// unusable until setup creates the first account.
func TestFirstRunCreatesTheAdministratorAndClosesSetup(t *testing.T) {
	s := newServer(t)

	before := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/setup/status", nil), http.StatusOK))
	if before["completed"] != false {
		t.Errorf("setup/status before setup = %v, want completed:false", before)
	}

	s.asAdmin()

	after := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/setup/status", nil), http.StatusOK))
	if after["completed"] != true {
		t.Errorf("setup/status after setup = %v, want completed:true", after)
	}

	// A second setup must not create another account.
	unauth := &server{t: t, handler: s.handler, root: s.root}
	rec := unauth.do(http.MethodPost, "/api/v1/setup", map[string]any{
		"username": "intruder", "password": "intruderpass", "email": nil,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("second setup = %d, want 409", rec.Code)
	}
	if code := s.raw(rec)["code"]; code != "SETUP_ALREADY_COMPLETED" {
		t.Errorf("code = %v, want SETUP_ALREADY_COMPLETED", code)
	}
}

// citext: a mixed-case login must succeed, as it did under MariaDB
// (api-structure.md §9).
func TestMixedCaseLoginSucceeds(t *testing.T) {
	s := newServer(t).asAdmin()

	for _, attempt := range []string{"admin", "Admin", "ADMIN", "aDmIn"} {
		rec := s.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
			"username": attempt, "password": "adminpassword",
		})
		if rec.Code != http.StatusOK {
			t.Errorf("login as %q = %d, want 200", attempt, rec.Code)
		}
	}
}

func TestUnauthenticatedRequestsAreRejected(t *testing.T) {
	s := newServer(t).asAdmin()
	s.token = ""

	for _, path := range []string{
		"/api/v1/auth/me", "/api/v1/books", "/api/v1/libraries",
		"/api/v1/users", "/api/v1/tasks", "/api/v1/authors", "/api/v1/series",
	} {
		rec := s.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s unauthenticated = %d, want 401", path, rec.Code)
		}
	}
}

// An unmatched /api path returns the API's own error shape, not the SPA's
// HTML, which would hand a client expecting JSON a page (api-structure.md
// §12.1).
func TestUnknownAPIPathReturnsJSON(t *testing.T) {
	s := newServer(t).asAdmin()

	rec := s.do(http.MethodGet, "/api/v1/nonexistent", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want JSON", ct)
	}
	if code := s.raw(rec)["code"]; code != "ENDPOINT_NOT_FOUND" {
		t.Errorf("code = %v, want ENDPOINT_NOT_FOUND", code)
	}
}

// ---------------------------------------------------------------------------
// The wire contract
// ---------------------------------------------------------------------------

// FROZEN BY C5. The Angular services parse this envelope on every list screen,
// so a missing or renamed field breaks the whole client at once
// (api-structure.md §4).
func TestPaginationEnvelopeShape(t *testing.T) {
	s := newServer(t).asAdmin()

	body := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))

	for _, key := range []string{
		"content", "totalElements", "totalPages", "number", "size",
		"first", "last", "numberOfElements", "empty", "sort",
	} {
		if _, ok := body[key]; !ok {
			t.Errorf("pagination envelope is missing %q", key)
		}
	}

	if content, ok := body["content"].([]any); !ok || content == nil {
		t.Errorf("content = %v, want [] — a nil slice serializes as null and breaks iteration", body["content"])
	}

	sortObj, ok := body["sort"].(map[string]any)
	if !ok {
		t.Fatalf("sort = %v, want an object", body["sort"])
	}
	for _, key := range []string{"sorted", "unsorted", "empty"} {
		if _, ok := sortObj[key]; !ok {
			t.Errorf("sort object is missing %q", key)
		}
	}

	if body["size"] != float64(20) {
		t.Errorf("default size = %v, want 20", body["size"])
	}
	if body["number"] != float64(0) {
		t.Errorf("page number = %v, want 0 (zero-based, as Spring emitted)", body["number"])
	}
}

// Jackson emitted explicit nulls; omitempty would drop them and the Angular
// detail view binds to the keys (api-structure.md §1 rule 2).
func TestBookResourceEmitsExplicitNulls(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUB(t, s.root, "Dune.epub", "Dune")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	content := page["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content holds %d books, want 1", len(content))
	}

	book := content[0].(map[string]any)
	metadata, ok := book["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("metadata = %v, want an object", book["metadata"])
	}

	// Nothing filled these in, so each must be present AND null.
	for _, key := range []string{
		"subtitle", "description", "publisher", "publishedDate",
		"seriesName", "seriesNumber", "seriesTotal", "isbn10", "isbn13",
	} {
		value, present := metadata[key]
		if !present {
			t.Errorf("metadata is missing %q — omitempty dropped it", key)
			continue
		}
		if value != nil {
			t.Errorf("metadata[%q] = %v, want null", key, value)
		}
	}

	// Collections are [] rather than null: the client iterates them.
	for _, key := range []string{"authors", "categories", "tags"} {
		if _, ok := metadata[key].([]any); !ok {
			t.Errorf("metadata[%q] = %v, want an array", key, metadata[key])
		}
	}

	if metadata["title"] != "Dune" {
		t.Errorf("title = %v, want Dune", metadata["title"])
	}
	if authors, _ := metadata["authors"].([]any); len(authors) != 1 || authors[0] != "Frank Herbert" {
		t.Errorf("authors = %v, want [Frank Herbert] from the embedded metadata", metadata["authors"])
	}
}

// Timestamps are RFC 3339 in UTC with a Z suffix, never a local offset
// (api-structure.md §12.2).
func TestTimestampsAreUTC(t *testing.T) {
	s := newServer(t).asAdmin()

	me := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/auth/me", nil), http.StatusOK))
	createdAt, ok := me["createdAt"].(string)
	if !ok {
		t.Fatalf("createdAt = %v, want a string", me["createdAt"])
	}
	if !strings.HasSuffix(createdAt, "Z") {
		t.Errorf("createdAt = %q, want a Z suffix — a local offset breaks any client doing a string comparison", createdAt)
	}
}

// The error body is frozen: `details` is always present as a key, null when
// there is nothing to say (api-structure.md §5).
func TestErrorBodyShape(t *testing.T) {
	s := newServer(t).asAdmin()

	rec := s.do(http.MethodGet, "/api/v1/books/999999", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}

	body := s.raw(rec)
	for _, key := range []string{"code", "message", "status", "timestamp", "path", "details"} {
		if _, ok := body[key]; !ok {
			t.Errorf("error body is missing %q", key)
		}
	}
	if body["code"] != "BOOK_NOT_FOUND" {
		t.Errorf("code = %v, want BOOK_NOT_FOUND", body["code"])
	}
	if body["status"] != float64(404) {
		t.Errorf("status field = %v, want 404", body["status"])
	}
	if body["path"] != "/api/v1/books/999999" {
		t.Errorf("path = %v, want the request path", body["path"])
	}
}

// The sort parameter is the one place a list endpoint would otherwise
// concatenate user input into SQL.
func TestUnknownSortFieldIsRejectedNotInterpolated(t *testing.T) {
	s := newServer(t).asAdmin()

	rec := s.do(http.MethodGet, "/api/v1/books?sort=title%29%3B+DROP+TABLE+books+--,asc", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if code := s.raw(rec)["code"]; code != "INVALID_SORT_FIELD" {
		t.Errorf("code = %v, want INVALID_SORT_FIELD", code)
	}
}

// ---------------------------------------------------------------------------
// Libraries and scanning
// ---------------------------------------------------------------------------

// The headline M1 criterion: the same title as EPUB and PDF appears once, with
// both files listed and the preferred format offered first (input.md §2B).
func TestScanProducesABrowsableLibrary(t *testing.T) {
	s := newServer(t).asAdmin()

	writeEPUB(t, s.root, "fiction/Dune.epub", "Dune")
	writeRaw(t, s.root, "fiction/Dune.pdf", "%PDF-1.4 fake")
	writeEPUB(t, s.root, "fiction/Neuromancer.epub", "Neuromancer")

	lib := s.createLibrary("Fiction")
	finished := s.scan(lib)

	if finished["status"] != "COMPLETED" {
		t.Fatalf("scan finished as %v: %v", finished["status"], finished["error"])
	}

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?sort=title,asc", nil), http.StatusOK))
	if page["totalElements"] != float64(2) {
		t.Fatalf("totalElements = %v, want 2 — EPUB and PDF of one title are one book",
			page["totalElements"])
	}

	dune := page["content"].([]any)[0].(map[string]any)
	files := dune["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("Dune has %d files, want 2", len(files))
	}

	var primary map[string]any
	for _, raw := range files {
		f := raw.(map[string]any)
		if f["primary"] == true {
			primary = f
		}
	}
	if primary == nil {
		t.Fatal("no file is marked primary")
	}
	if primary["fileType"] != "EPUB" {
		t.Errorf("primary file is %v, want EPUB — the library's format priority", primary["fileType"])
	}
}

// A second scan of the same library while one is running is refused
// (api-structure.md §7.3).
func TestConcurrentScanIsRefused(t *testing.T) {
	s := newServer(t).asAdmin()

	// Enough files that the first scan is still running when the second
	// request arrives.
	for i := range 200 {
		writeEPUB(t, s.root, fmt.Sprintf("fiction/Book%03d.epub", i), fmt.Sprintf("Book %d", i))
	}
	lib := s.createLibrary("Fiction")

	first := s.expect(s.do(http.MethodPost, fmt.Sprintf("/api/v1/libraries/%d/scan", lib), nil),
		http.StatusAccepted)
	id := s.raw(first)["id"].(string)

	second := s.do(http.MethodPost, fmt.Sprintf("/api/v1/libraries/%d/scan", lib), nil)
	if second.Code != http.StatusConflict {
		t.Fatalf("second scan = %d, want 409 — one run per job type at a time", second.Code)
	}
	if code := s.raw(second)["code"]; code != "SCAN_ALREADY_RUNNING" {
		t.Errorf("code = %v, want SCAN_ALREADY_RUNNING", code)
	}

	waitForTask(t, s, id)
}

// THE GUARD. A rescan that finds zero files in a library that holds books
// aborts and changes nothing. This is the single most important safety
// property in M1 (reverse-engineering.md §6.1, §19).
func TestRescanOfAnEmptiedLibraryChangesNothing(t *testing.T) {
	s := newServer(t).asAdmin()

	writeEPUB(t, s.root, "fiction/Dune.epub", "Dune")
	writeEPUB(t, s.root, "fiction/Neuromancer.epub", "Neuromancer")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	before := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	if before["totalElements"] != float64(2) {
		t.Fatalf("setup: totalElements = %v, want 2", before["totalElements"])
	}

	// The disk is unmounted: the folder is still there, and empty.
	if err := os.RemoveAll(filepath.Join(s.root, "fiction")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.root, "fiction"), 0o755); err != nil {
		t.Fatal(err)
	}

	finished := s.scan(lib)
	if finished["status"] != "FAILED" {
		t.Fatalf("scan of an emptied library finished as %v, want FAILED", finished["status"])
	}

	after := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	if after["totalElements"] != float64(2) {
		t.Fatalf("books after the aborted scan = %v, want 2 — the guard must change nothing",
			after["totalElements"])
	}
}

// Files that reappear restore their book with its history intact, rather than
// creating a duplicate (input.md §2B).
func TestVanishedBookIsRestoredWithItsIdentity(t *testing.T) {
	s := newServer(t).asAdmin()

	writeEPUB(t, s.root, "fiction/Dune.epub", "Dune")
	writeEPUB(t, s.root, "fiction/Neuromancer.epub", "Neuromancer")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	before := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?sort=title,asc", nil), http.StatusOK))
	duneID := before["content"].([]any)[0].(map[string]any)["id"]

	// One file goes; the other stays, so the library is not unreachable.
	if err := os.Remove(filepath.Join(s.root, "fiction/Dune.epub")); err != nil {
		t.Fatal(err)
	}
	s.scan(lib)

	hidden := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	if hidden["totalElements"] != float64(1) {
		t.Fatalf("after the file vanished, totalElements = %v, want 1", hidden["totalElements"])
	}

	writeEPUB(t, s.root, "fiction/Dune.epub", "Dune")
	s.scan(lib)

	restored := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?sort=title,asc", nil), http.StatusOK))
	if restored["totalElements"] != float64(2) {
		t.Fatalf("after the file returned, totalElements = %v, want 2", restored["totalElements"])
	}
	if got := restored["content"].([]any)[0].(map[string]any)["id"]; got != duneID {
		t.Errorf("restored book id = %v, want the original %v — history was lost", got, duneID)
	}
}

// The picker is rooted at the content root; escape attempts are rejected by
// the shared resolver, not by a check at the call site (gate G4).
func TestDirectoryPickerRefusesToEscapeTheContentRoot(t *testing.T) {
	s := newServer(t).asAdmin()
	writeRaw(t, s.root, "fiction/placeholder.txt", "x")

	listing := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/filesystem/browse", nil), http.StatusOK))
	dirs := listing["directories"].([]any)
	if len(dirs) != 1 || dirs[0].(map[string]any)["name"] != "fiction" {
		t.Errorf("browse listed %v, want the fiction folder", dirs)
	}

	for _, attempt := range []string{"..", "../..", "/etc", "fiction/../../.."} {
		rec := s.do(http.MethodGet, "/api/v1/filesystem/browse?path="+attempt, nil)
		if rec.Code == http.StatusOK {
			t.Errorf("browse %q succeeded; the resolver must confine it", attempt)
		}
	}
}

func TestLibraryHealthReportsItsFolders(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUB(t, s.root, "Dune.epub", "Dune")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	health := s.raw(s.expect(s.do(http.MethodGet,
		fmt.Sprintf("/api/v1/libraries/%d/health", lib), nil), http.StatusOK))

	if health["reachable"] != true {
		t.Errorf("reachable = %v, want true", health["reachable"])
	}
	if health["bookCount"] != float64(1) {
		t.Errorf("bookCount = %v, want 1", health["bookCount"])
	}
	byFormat := health["filesByFormat"].(map[string]any)
	if byFormat["EPUB"] != float64(1) {
		t.Errorf("filesByFormat = %v, want one EPUB", byFormat)
	}
}

// ---------------------------------------------------------------------------
// Permissions and isolation
// ---------------------------------------------------------------------------

// A user without a capability must have no path to the action, including by
// constructing a request by hand (input.md §2B).
func TestCapabilitiesGateActions(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUB(t, s.root, "Dune.epub", "Dune")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	bookID := int64(page["content"].([]any)[0].(map[string]any)["id"].(float64))

	// A reader with library access but no download or delete capability.
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "reader", "password": "readerpassword", "email": nil,
		"admin": false, "permissions": map[string]bool{}, "libraryIds": []int64{lib},
	}), http.StatusNoContent)

	adminToken := s.token
	s.login("reader", "readerpassword")

	// Browsing works.
	s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, fmt.Sprintf("/api/v1/books/%d/download", bookID)},
		{http.MethodDelete, fmt.Sprintf("/api/v1/books/%d", bookID)},
		{http.MethodPost, "/api/v1/libraries"},
		{http.MethodGet, "/api/v1/filesystem/browse"},
		{http.MethodPost, fmt.Sprintf("/api/v1/libraries/%d/scan", lib)},
		{http.MethodGet, "/api/v1/users"},
	} {
		rec := s.do(tc.method, tc.path, nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without the capability = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	s.token = adminToken
}

// A user cannot see, search, or address a book in a library they were not
// granted.
func TestUnassignedLibraryIsInvisible(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUBWithCover(t, s.root, "Dune.epub", "Dune")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	bookID := int64(page["content"].([]any)[0].(map[string]any)["id"].(float64))

	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "outsider", "password": "outsiderpass", "email": nil,
		"admin": false, "permissions": map[string]bool{"CAN_DOWNLOAD": true},
		"libraryIds": []int64{},
	}), http.StatusNoContent)

	s.login("outsider", "outsiderpass")

	list := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	if list["totalElements"] != float64(0) {
		t.Errorf("outsider sees %v books, want 0", list["totalElements"])
	}

	if rec := s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", bookID), nil); rec.Code != http.StatusNotFound {
		t.Errorf("addressing an invisible book = %d, want 404", rec.Code)
	}
	if rec := s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d/download", bookID), nil); rec.Code == http.StatusOK {
		t.Error("outsider downloaded a book from a library they were not granted")
	}

	// The cover is content too. Chain 4 accepts a Bearer token, so an
	// authenticated outsider reaches the media route with no per-book check
	// behind it; serving here would leak the artwork — and the existence — of
	// restricted books while every other route correctly refuses.
	if rec := s.do(http.MethodGet, fmt.Sprintf("/api/v1/media/book/%d/cover", bookID), nil); rec.Code == http.StatusOK {
		t.Error("outsider fetched the cover of a book from a library they were not granted")
	}
	if rec := s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d/cover-token", bookID), nil); rec.Code == http.StatusOK {
		t.Error("outsider minted a cover token for a book from a library they were not granted")
	}

	var found []map[string]any
	s.decode(s.expect(s.do(http.MethodGet, "/api/v1/search?q=Dune", nil), http.StatusOK), &found)
	if len(found) != 0 {
		t.Errorf("outsider's search returned %v, want nothing", found)
	}
}

// User creation responds 204 with no body, not 201: a client expecting a body
// would break (reverse-engineering.md §15.1 point 6).
func TestUserCreationReturns204WithNoBody(t *testing.T) {
	s := newServer(t).asAdmin()

	rec := s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "someone", "password": "somepassword", "email": nil,
		"admin": false, "permissions": map[string]bool{}, "libraryIds": []int64{},
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204: %s", rec.Code, rec.Body)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q, want empty", rec.Body)
	}
}

// Every known capability appears as a key even when false: the settings screen
// binds checkboxes to them, and a missing key renders as a box that cannot be
// checked.
func TestUserResourceCarriesEveryPermissionKey(t *testing.T) {
	s := newServer(t).asAdmin()

	me := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/auth/me", nil), http.StatusOK))
	perms, ok := me["permissions"].(map[string]any)
	if !ok {
		t.Fatalf("permissions = %v, want an object", me["permissions"])
	}

	for _, capability := range []string{
		"CAN_UPLOAD", "CAN_DOWNLOAD", "CAN_EDIT_METADATA", "CAN_MANAGE_LIBRARY",
		"CAN_DELETE_BOOK", "CAN_MANAGE_TASKS", "CAN_BULK_EDIT",
	} {
		if _, present := perms[capability]; !present {
			t.Errorf("permissions is missing %q", capability)
		}
	}
}

// Granting yourself capabilities is a one-request privilege escalation if the
// self-edit path is not distinguished from the administrative one.
func TestNonAdminCannotGrantThemselvesCapabilities(t *testing.T) {
	s := newServer(t).asAdmin()

	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "climber", "password": "climberpass", "email": nil,
		"admin": false, "permissions": map[string]bool{}, "libraryIds": []int64{},
	}), http.StatusNoContent)

	s.login("climber", "climberpass")
	me := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/auth/me", nil), http.StatusOK))
	id := int64(me["id"].(float64))

	for _, body := range []map[string]any{
		{"email": nil, "admin": true, "permissions": nil, "libraryIds": nil},
		{"email": nil, "admin": nil, "permissions": map[string]bool{"CAN_DELETE_BOOK": true}, "libraryIds": nil},
		{"email": nil, "admin": nil, "permissions": nil, "libraryIds": []int64{1}},
	} {
		rec := s.do(http.MethodPut, fmt.Sprintf("/api/v1/users/%d", id), body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("self-escalation with %v = %d, want 403", body, rec.Code)
		}
	}

	// Editing their own profile still works.
	email := "climber@example.com"
	s.expect(s.do(http.MethodPut, fmt.Sprintf("/api/v1/users/%d", id), map[string]any{
		"email": email, "admin": nil, "permissions": nil, "libraryIds": nil,
	}), http.StatusOK)
}

// An installation with no administrator is recoverable only by editing the
// database by hand.
func TestLastAdministratorCannotBeRemoved(t *testing.T) {
	s := newServer(t).asAdmin()

	me := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/auth/me", nil), http.StatusOK))
	id := int64(me["id"].(float64))

	rec := s.do(http.MethodPut, fmt.Sprintf("/api/v1/users/%d", id), map[string]any{
		"email": nil, "admin": false, "permissions": nil, "libraryIds": nil,
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("demoting the last administrator = %d, want 400", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// Downloads and covers
// ---------------------------------------------------------------------------

// http.ServeContent gives range, ETag, and conditional requests correctly;
// hand-rolled range parsing is where e-reader downloads break.
func TestDownloadSupportsRangeAndConditionalRequests(t *testing.T) {
	s := newServer(t).asAdmin()
	writeRaw(t, s.root, "Dune.pdf", "%PDF-1.4 the whole book")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	bookID := int64(page["content"].([]any)[0].(map[string]any)["id"].(float64))
	path := fmt.Sprintf("/api/v1/books/%d/download", bookID)

	full := s.expect(s.do(http.MethodGet, path, nil), http.StatusOK)
	if got := full.Body.String(); got != "%PDF-1.4 the whole book" {
		t.Errorf("body = %q, want the file's contents", got)
	}
	if cd := full.Header().Get("Content-Disposition"); !strings.Contains(cd, "Dune.pdf") {
		t.Errorf("Content-Disposition = %q, want the file name", cd)
	}
	if full.Header().Get("Accept-Ranges") != "bytes" {
		t.Error("Accept-Ranges is missing; e-readers resume downloads with it")
	}
	etag := full.Header().Get("ETag")
	if etag == "" {
		t.Fatal("ETag is missing")
	}

	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Range", "bytes=0-4")
	partial := httptest.NewRecorder()
	s.handler.ServeHTTP(partial, req)

	if partial.Code != http.StatusPartialContent {
		t.Errorf("range request = %d, want 206", partial.Code)
	}
	if got := partial.Body.String(); got != "%PDF-" {
		t.Errorf("range body = %q, want the first five bytes", got)
	}

	req = httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("If-None-Match", etag)
	cached := httptest.NewRecorder()
	s.handler.ServeHTTP(cached, req)

	if cached.Code != http.StatusNotModified {
		t.Errorf("conditional request = %d, want 304", cached.Code)
	}
}

// The cover token is bound to one book and carries the cover audience: a URL
// leaked through a proxy log grants one book's cover for a few minutes and
// nothing else (input.md §4, HTTP LAYER).
func TestCoverTokenIsScopedToOneBook(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUBWithCover(t, s.root, "Dune.epub", "Dune")
	writeEPUB(t, s.root, "Other.epub", "Other")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?sort=title,asc", nil), http.StatusOK))
	content := page["content"].([]any)
	dune := int64(content[0].(map[string]any)["id"].(float64))
	other := int64(content[1].(map[string]any)["id"].(float64))

	minted := s.raw(s.expect(s.do(http.MethodGet,
		fmt.Sprintf("/api/v1/books/%d/cover-token", dune), nil), http.StatusOK))
	token, _ := minted["token"].(string)
	if token == "" {
		t.Fatalf("no token in %v", minted)
	}

	// The token works for its own book, without an Authorization header.
	anon := &server{t: t, handler: s.handler, root: s.root}
	rec := anon.expect(anon.do(http.MethodGet,
		fmt.Sprintf("/api/v1/media/book/%d/cover?token=%s", dune, token), nil), http.StatusOK)
	if rec.Body.Len() == 0 {
		t.Error("cover response is empty")
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store — chain 4 disables caching", cc)
	}

	// And for nothing else.
	if got := anon.do(http.MethodGet,
		fmt.Sprintf("/api/v1/media/book/%d/cover?token=%s", other, token), nil); got.Code != http.StatusUnauthorized {
		t.Errorf("cover token reused on another book = %d, want 401", got.Code)
	}

	// A session token is not a cover token: the audience check is what keeps a
	// URL-borne credential from becoming a session.
	if got := anon.do(http.MethodGet,
		fmt.Sprintf("/api/v1/media/book/%d/cover?token=%s", dune, s.token), nil); got.Code != http.StatusUnauthorized {
		t.Errorf("session token accepted as a cover token = %d, want 401", got.Code)
	}

	// No credential at all is refused.
	if got := anon.do(http.MethodGet,
		fmt.Sprintf("/api/v1/media/book/%d/cover", dune), nil); got.Code != http.StatusUnauthorized {
		t.Errorf("cover without a credential = %d, want 401", got.Code)
	}
}

// Deletion is a paired operation: the destructive half is opt-in, and the
// default retains the row so a returning file restores the book.
func TestDeleteSoftDeletesByDefaultAndRemovesFilesOnRequest(t *testing.T) {
	s := newServer(t).asAdmin()
	writeEPUB(t, s.root, "Dune.epub", "Dune")
	writeEPUB(t, s.root, "Neuromancer.epub", "Neuromancer")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books?sort=title,asc", nil), http.StatusOK))
	content := page["content"].([]any)
	dune := int64(content[0].(map[string]any)["id"].(float64))
	neuromancer := int64(content[1].(map[string]any)["id"].(float64))

	s.expect(s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d", dune), nil), http.StatusNoContent)

	if _, err := os.Stat(filepath.Join(s.root, "Dune.epub")); err != nil {
		t.Errorf("the default delete removed the file from disk: %v", err)
	}

	after := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	if after["totalElements"] != float64(1) {
		t.Errorf("after a soft delete, totalElements = %v, want 1", after["totalElements"])
	}

	s.expect(s.do(http.MethodDelete,
		fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", neuromancer), nil), http.StatusNoContent)

	if _, err := os.Stat(filepath.Join(s.root, "Neuromancer.epub")); !os.IsNotExist(err) {
		t.Errorf("deleteFiles=true left the file on disk: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Authors, series, search
// ---------------------------------------------------------------------------

func TestAuthorsSeriesAndSearch(t *testing.T) {
	s := newServer(t).asAdmin()

	writeEPUBWith(t, s.root, "Dune.epub", "Dune", "Frank Herbert")
	writeEPUBWith(t, s.root, "Messiah.epub", "Dune Messiah", "Frank Herbert")
	writeEPUBWith(t, s.root, "Neuromancer.epub", "Neuromancer", "William Gibson")

	lib := s.createLibrary("Fiction")
	s.scan(lib)

	authors := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/authors?sort=name,asc", nil), http.StatusOK))
	if authors["totalElements"] != float64(2) {
		t.Fatalf("authors totalElements = %v, want 2", authors["totalElements"])
	}
	herbert := authors["content"].([]any)[0].(map[string]any)
	if herbert["name"] != "Frank Herbert" || herbert["bookCount"] != float64(2) {
		t.Errorf("first author = %v, want Frank Herbert with 2 books", herbert)
	}

	byAuthor := s.raw(s.expect(s.do(http.MethodGet,
		fmt.Sprintf("/api/v1/authors/%v/books", herbert["id"]), nil), http.StatusOK))
	if byAuthor["totalElements"] != float64(2) {
		t.Errorf("author's books = %v, want 2", byAuthor["totalElements"])
	}

	found := s.expect(s.do(http.MethodGet, "/api/v1/search?q=Neuromancer", nil), http.StatusOK)
	var results []map[string]any
	s.decode(found, &results)
	if len(results) != 1 || results[0]["metadata"].(map[string]any)["title"] != "Neuromancer" {
		t.Errorf("search returned %v, want Neuromancer", results)
	}

	empty := s.expect(s.do(http.MethodGet, "/api/v1/search?q=", nil), http.StatusOK)
	var none []map[string]any
	s.decode(empty, &none)
	if len(none) != 0 {
		t.Errorf("empty search returned %v, want nothing", none)
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func waitForTask(t *testing.T, s *server, id string) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		body := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/tasks/"+id, nil), http.StatusOK))
		switch body["status"] {
		case "COMPLETED", "FAILED", "CANCELLED":
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish", id)
}

func writeRaw(t *testing.T, root, relPath, contents string) {
	t.Helper()
	full := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}
