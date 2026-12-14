package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

type fakeAuditStore struct {
	auditlog.Store
	mu      sync.Mutex
	entries []auditlog.Entry
	err     error
}

func (f *fakeAuditStore) Append(_ context.Context, e auditlog.Entry) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.entries = append(f.entries, e)
	return int64(len(f.entries)), nil
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func serveAudit(store auditlog.Store, attrs ...any) *httptest.ResponseRecorder {
	h := WithAuditStore(store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		audit(r, auditlog.ActionUserCreate, attrs...)
		w.WriteHeader(http.StatusCreated)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
	return rec
}

func TestAuditEmitsLogLineAndRow(t *testing.T) {
	logs := captureLogs(t)
	store := &fakeAuditStore{}
	rec := serveAudit(store, "userId", int64(7), "username", "bob")

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(logs.String(), `"msg":"audit"`) || !strings.Contains(logs.String(), `"action":"`+auditlog.ActionUserCreate+`"`) {
		t.Errorf("missing audit log line: %s", logs)
	}
	if len(store.entries) != 1 {
		t.Fatalf("rows = %d, want 1", len(store.entries))
	}
	e := store.entries[0]
	if e.Action != auditlog.ActionUserCreate || e.Actor != "anonymous" || e.RemoteAddr == "" {
		t.Errorf("entry = %+v", e)
	}
	if e.Details["username"] != "bob" || e.Details["userId"] != int64(7) {
		t.Errorf("details = %+v", e.Details)
	}
}

func TestAuditAppendErrorDoesNotFailRequest(t *testing.T) {
	logs := captureLogs(t)
	rec := serveAudit(&fakeAuditStore{err: errors.New("db down")}, "k", "v")

	if rec.Code/100 != 2 {
		t.Fatalf("status = %d, want 2xx", rec.Code)
	}
	var found bool
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["level"] == "ERROR" && strings.Contains(m["msg"].(string), "audit append failed") {
			found = true
		}
	}
	if !found {
		t.Errorf("no error-level log for append failure: %s", logs)
	}
	if !strings.Contains(logs.String(), `"msg":"audit"`) {
		t.Error("the info audit line must still be emitted")
	}
}

func TestAuditDeniedAttrsNeverStored(t *testing.T) {
	captureLogs(t)
	store := &fakeAuditStore{}
	serveAudit(store,
		"password", "hunter2", "token", "t", "refreshToken", "r", "refresh_token", "r2",
		"hash", "h", "passwordHash", "$2a$x", "secret", "s3", "secretHash", "sh3", "secret_hash", "sh4", "authorization", "Bearer abcdefgh12345",
		"note", "see eyJabc.def.ghi and password=secret", "userId", 1)

	if len(store.entries) != 1 {
		t.Fatalf("rows = %d", len(store.entries))
	}
	d := store.entries[0].Details
	for _, k := range []string{"password", "token", "refreshToken", "refresh_token", "hash", "passwordHash", "secret", "secretHash", "secret_hash", "authorization"} {
		if _, ok := d[k]; ok {
			t.Errorf("denylisted key %q stored", k)
		}
	}
	raw, _ := json.Marshal(d)
	for _, s := range []string{"hunter2", "secret", "eyJabc", "$2a$x", "s3", "sh3", "sh4"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("stored details leak %q: %s", s, raw)
		}
	}
	if d["userId"] != 1 {
		t.Errorf("benign attr lost: %+v", d)
	}
}

func TestAuditSystemActorUsesBackgroundContext(t *testing.T) {
	type k struct{}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), k{}, "v"))
	cancel()
	var called, inherited bool
	store := &ctxStore{fn: func(c context.Context) {
		called = true
		inherited = c.Value(k{}) != nil || c.Err() != nil
	}}
	appendAudit(ctx, store, auditlog.Entry{Actor: "system", Action: auditlog.ActionUserCreate})
	if !called || inherited {
		t.Errorf("system append must use a fresh background context (called=%v inherited=%v)", called, inherited)
	}
}

type ctxStore struct {
	auditlog.Store
	fn func(context.Context)
}

func (c *ctxStore) Append(ctx context.Context, _ auditlog.Entry) (int64, error) {
	c.fn(ctx)
	return 1, nil
}

func TestAuditWithoutStoreOnlyLogs(t *testing.T) {
	logs := captureLogs(t)
	if rec := serveAudit(nil); rec.Code != http.StatusCreated {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(logs.String(), `"msg":"audit"`) {
		t.Error("log line missing")
	}
}
