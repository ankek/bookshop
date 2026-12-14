package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/googlebooks"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/openlibrary"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
	"github.com/bookshop-app/bookshop/internal/push"
)

// switchProviders is the registry source of the refresh worker in the test
// server: tests install a replay manager with set.
type switchProviders struct {
	mu sync.Mutex
	p  enrich.CoverProviders
}

func (s *switchProviders) set(p enrich.CoverProviders) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p = p
}

func (s *switchProviders) Registry(ctx context.Context) (*provider.Registry, error) {
	s.mu.Lock()
	p := s.p
	s.mu.Unlock()
	return p.Registry(ctx)
}

// disabledProviders is a provider manager with every provider switched off and
// a dialer that fails the test on any non-loopback connection.
func disabledProviders(t *testing.T) *provider.Manager {
	t.Helper()
	return provider.NewManager(provider.ManagerOptions{
		Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) {
			return provider.Settings{Providers: []provider.ProviderSettings{
				{ID: provider.OpenLibrary, Enabled: false, RateLimitPerSec: 10},
				{ID: provider.GoogleBooks, Enabled: false, RateLimitPerSec: 10},
			}}, nil
		}),
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: openlibrary.NewFactory(openlibrary.Options{}),
			provider.GoogleBooks: googlebooks.NewFactory(googlebooks.Options{}),
		},
		HTTP: provider.HTTPOptions{Base: providertest.Transport(t)},
	})
}

const refreshPath = "/api/v1/metadata/refresh"

func refreshSummaryPath(id string) string { return refreshPath + "/" + id + "/summary" }

var refreshOutcomeKeys = []string{
	"APPLIED", "FAILED", "NO_MATCH", "PENDING", "PROPOSED", "PROVIDER_UNAVAILABLE", "SKIPPED_LOCKED", "UNCHANGED",
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// newRefreshFixture scans a library of three books as admin.
func newRefreshFixture(t *testing.T) (*server, int64) {
	t.Helper()
	s := newServer(t).asAdmin()
	writeEPUBWith(t, s.root, "r/one.epub", "Refresh One", "Ann One")
	writeEPUBWith(t, s.root, "r/two.epub", "Refresh Two", "Ann One")
	writeEPUBWith(t, s.root, "r/three.epub", "Refresh Three", "Bob Two")
	lib := s.createLibrary("Refresh Library")
	s.scan(lib)
	return s, lib
}

// waitTask polls the task until it is terminal.
func waitTask(t *testing.T, s *server, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		body := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/tasks/"+id, nil), http.StatusOK))
		switch body["status"] {
		case "COMPLETED", "FAILED", "CANCELLED":
			return body
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish", id)
	return nil
}

func TestMetadataRefreshStartAndSummary(t *testing.T) {
	s, lib := newRefreshFixture(t)

	rec := s.expect(s.do(http.MethodPost, refreshPath, map[string]any{"libraryId": lib, "mode": "FILL_GAPS"}), http.StatusAccepted)
	task := s.raw(rec)
	// The existing task wire shape, unchanged.
	want := []string{"error", "finishedAt", "id", "libraryId", "progress", "startedAt", "status", "type"}
	if got := keysOf(task); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("task keys = %v, want %v", got, want)
	}
	if task["type"] != "METADATA_REFRESH" || task["libraryId"] != float64(lib) {
		t.Errorf("task = %v, want a METADATA_REFRESH task of library %d", task, lib)
	}
	id, _ := task["id"].(string)
	if id == "" {
		t.Fatalf("no task id: %v", task)
	}

	// One audit row: scope summary and options, no values, no id list.
	row := s.onlyAuditRow(auditlog.ActionMetadataRefreshStart)
	blob, _ := json.Marshal(row.Details)
	for _, w := range []string{id, "FILL_GAPS", "library", "itemCount"} {
		if !strings.Contains(string(blob), w) {
			t.Errorf("METADATA_REFRESH_START details %s lack %q", blob, w)
		}
	}

	// The worker (no provider enabled) finishes the run.
	done := waitTask(t, s, id)
	if done["status"] != "COMPLETED" {
		t.Fatalf("refresh task = %v, want COMPLETED", done)
	}

	// The summary carries all eight keys and counts every book of the library.
	sum := s.raw(s.expect(s.do(http.MethodGet, refreshSummaryPath(id), nil), http.StatusOK))
	if sum["taskId"] != id || sum["total"] != float64(3) {
		t.Errorf("summary = %v, want task %s total 3", sum, id)
	}
	outcomes, _ := sum["outcomes"].(map[string]any)
	if got := keysOf(outcomes); strings.Join(got, ",") != strings.Join(refreshOutcomeKeys, ",") {
		t.Errorf("summary outcome keys = %v, want %v", got, refreshOutcomeKeys)
	}
	if outcomes["PENDING"] != float64(0) {
		t.Errorf("finished run still has PENDING items: %v", outcomes)
	}
	var n float64
	for _, v := range outcomes {
		n += v.(float64)
	}
	if n != 3 {
		t.Errorf("outcomes sum to %v, want 3: %v", n, outcomes)
	}
}

func TestMetadataRefreshValidation(t *testing.T) {
	s, lib := newRefreshFixture(t)
	ids := []int64{s.firstBookIDNoScan()}

	for _, tc := range []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"no body", nil, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"bad mode", map[string]any{"libraryId": lib, "mode": "REPLACE"}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"no mode", map[string]any{"libraryId": lib}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"no scope", map[string]any{"mode": "FILL_GAPS"}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"empty bookIds", map[string]any{"bookIds": []int64{}, "mode": "FILL_GAPS"}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"both scopes", map[string]any{"bookIds": ids, "libraryId": lib, "mode": "FILL_GAPS"}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"unknown key", map[string]any{"libraryId": lib, "mode": "FILL_GAPS", "colour": "red"}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"unknown field group", map[string]any{"libraryId": lib, "mode": "FILL_GAPS",
			"fieldPriority": map[string]any{"nonsense": []string{"openlibrary"}}}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"unknown library", map[string]any{"libraryId": lib + 999, "mode": "FILL_GAPS"}, http.StatusNotFound, "LIBRARY_NOT_FOUND"},
		{"only unknown books", map[string]any{"bookIds": []int64{987654}, "mode": "FILL_GAPS"}, http.StatusBadRequest, "VALIDATION_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantMetadataError(t, s, s.do(http.MethodPost, refreshPath, tc.body), tc.status, tc.code, tc.name)
		})
	}
	if rows := s.auditRows(auditlog.ActionMetadataRefreshStart); len(rows) != 0 {
		t.Errorf("rejected requests wrote %d METADATA_REFRESH_START rows", len(rows))
	}
	var tasks int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM tasks WHERE type = 'METADATA_REFRESH'`).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if tasks != 0 {
		t.Errorf("rejected requests left %d refresh tasks behind", tasks)
	}

	// Summary: unknown task and a task of another type are the same 404.
	wantMetadataError(t, s, s.do(http.MethodGet, refreshSummaryPath("no-such-task"), nil), http.StatusNotFound, "TASK_NOT_FOUND", "unknown task")
	if _, err := s.pool.Exec(context.Background(),
		`INSERT INTO tasks (id, type, status, finished_at) VALUES ('rf-scan', 'LIBRARY_SCAN', 'COMPLETED', now())`); err != nil {
		t.Fatal(err)
	}
	wantMetadataError(t, s, s.do(http.MethodGet, refreshSummaryPath("rf-scan"), nil), http.StatusNotFound, "TASK_NOT_FOUND", "non-refresh task")
}

func TestMetadataRefreshAlreadyRunning(t *testing.T) {
	s, lib := newRefreshFixture(t)

	// An active refresh (no River job: it never finishes on its own).
	if _, err := s.pool.Exec(context.Background(),
		`INSERT INTO tasks (id, type, status) VALUES ('rf-active', 'METADATA_REFRESH', 'RUNNING')`); err != nil {
		t.Fatal(err)
	}
	wantMetadataError(t, s, s.do(http.MethodPost, refreshPath, map[string]any{"libraryId": lib, "mode": "FILL_GAPS"}),
		http.StatusConflict, "METADATA_REFRESH_ALREADY_RUNNING", "second refresh")
	if rows := s.auditRows(auditlog.ActionMetadataRefreshStart); len(rows) != 0 {
		t.Errorf("a refused start wrote %d audit rows", len(rows))
	}
	var items int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM metadata_refresh_items`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if items != 0 {
		t.Errorf("a refused start left %d ledger rows behind", items)
	}
}

// A refresh task is announced on /queue/task-progress like any task, in the
// REST task shape (fake providers only: nothing is dialled).
func TestMetadataRefreshTaskProgressFrames(t *testing.T) {
	s, lib := newRefreshFixture(t)
	srv := httptest.NewServer(s.handler)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if err := wsjson.Write(ctx, c, push.ClientFrame{Type: push.FrameAuth, Token: s.token}); err != nil {
		t.Fatal(err)
	}
	var env push.Envelope
	if err := wsjson.Read(ctx, c, &env); err != nil || env.Topic != push.TopicControlAuthed {
		t.Fatalf("auth ack = %+v, %v", env, err)
	}

	task := s.raw(s.expect(s.do(http.MethodPost, refreshPath, map[string]any{"libraryId": lib, "mode": "FILL_GAPS"}), http.StatusAccepted))
	id := task["id"].(string)

	for {
		if err := wsjson.Read(ctx, c, &env); err != nil {
			t.Fatalf("no /queue/task-progress frame for refresh task %s: %v", id, err)
		}
		if env.Topic != push.TopicTaskProgress {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p["id"] != id {
			continue
		}
		want := []string{"error", "finishedAt", "id", "libraryId", "progress", "startedAt", "status", "type"}
		if got := keysOf(p); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("frame keys = %v, want %v", got, want)
		}
		if p["type"] != "METADATA_REFRESH" {
			t.Errorf("frame type = %v, want METADATA_REFRESH", p["type"])
		}
		return
	}
}
