package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/bookshop-app/bookshop/internal/config"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// captureLogs routes the process log to a buffer for the test's duration.
func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := logOut
	logOut = buf
	t.Cleanup(func() { logOut = prev })
	return buf
}

// testConfig builds a config over temp dirs and the integration database. The
// database is migrated and truncated first (via TestPool, which also skips the
// test when TEST_DATABASE_URL is unset).
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	pool := postgres.TestPool(t)
	pool.Close()

	return &config.Config{
		Addr:             "127.0.0.1:0",
		LibraryRoot:      t.TempDir(),
		ImportRoot:       t.TempDir(),
		DataDir:          t.TempDir(),
		DatabaseURL:      os.Getenv("TEST_DATABASE_URL"),
		DBMaxConns:       4,
		DBMinConns:       1,
		StatementTimeout: 30 * time.Second,
		AccessTokenTTL:   15 * time.Minute,
		RefreshTokenTTL:  time.Hour,
		CoverTokenTTL:    time.Minute,
		BcryptCost:       4,
		LogLevel:         "info",
		LogFormat:        "json",
	}
}

// startRun launches run in a goroutine and returns the bound address.
func startRun(t *testing.T, ctx context.Context, cfg *config.Config) (addr string, done <-chan error) {
	t.Helper()
	addrc := make(chan net.Addr, 1)
	errc := make(chan error, 1)
	go func() {
		errc <- run(ctx, cfg, func(o *runOptions) {
			o.onListen = func(a net.Addr) { addrc <- a }
		})
	}()
	select {
	case a := <-addrc:
		return a.String(), errc
	case err := <-errc:
		t.Fatalf("run exited before listening: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("run did not start listening")
	}
	return "", nil
}

func jsonReq(t *testing.T, c *http.Client, method, url, token string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestRunBootAndShutdown(t *testing.T) {
	cfg := testConfig(t)
	logs := captureLogs(t)

	// Goroutine baseline after the pool used by testConfig is closed.
	time.Sleep(200 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, done := startRun(t, ctx, cfg)
	base := "http://" + addr

	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}

	// Healthcheck.
	code, body := jsonReq(t, client, http.MethodGet, base+"/api/v1/healthcheck", "", nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"UP"`) {
		t.Fatalf("healthcheck = %d %s", code, body)
	}

	// Setup then login.
	code, body = jsonReq(t, client, http.MethodPost, base+"/api/v1/setup", "", map[string]any{
		"username": "admin", "password": "adminpassword", "email": nil,
	})
	if code != http.StatusNoContent {
		t.Fatalf("setup = %d %s", code, body)
	}
	code, body = jsonReq(t, client, http.MethodPost, base+"/api/v1/auth/login", "", map[string]any{
		"username": "admin", "password": "adminpassword",
	})
	if code != http.StatusOK {
		t.Fatalf("login = %d %s", code, body)
	}
	var tokens struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(body, &tokens); err != nil || tokens.AccessToken == "" {
		t.Fatalf("login body %s: %v", body, err)
	}

	// A library over a real directory exercises the watcher wiring (the create
	// handler syncs the late-bound Manager) and the health endpoint.
	if err := os.Mkdir(cfg.LibraryRoot+"/shelf", 0o755); err != nil {
		t.Fatal(err)
	}
	code, body = jsonReq(t, client, http.MethodPost, base+"/api/v1/libraries", tokens.AccessToken, map[string]any{
		"name": "Shelf", "paths": []string{"shelf"},
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create library = %d %s", code, body)
	}
	var lib struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(body, &lib)
	if code, body = jsonReq(t, client, http.MethodGet, fmt.Sprintf("%s/api/v1/libraries/%d/health", base, lib.ID),
		tokens.AccessToken, nil); code != http.StatusOK {
		t.Fatalf("library health = %d %s", code, body)
	}

	// An authenticated API call, and the log topic subscription path.
	if code, body = jsonReq(t, client, http.MethodGet, base+"/api/v1/setup/status", "", nil); code != http.StatusOK {
		t.Fatalf("setup status = %d %s", code, body)
	}

	// /ws upgrade, auth frame, subscribe to the log topic (ring snapshot).
	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	defer wcancel()
	conn, _, err := websocket.Dial(wctx, "ws://"+addr+"/ws", nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	authFrame, _ := json.Marshal(map[string]string{"type": "auth", "token": tokens.AccessToken})
	if err := conn.Write(wctx, websocket.MessageText, authFrame); err != nil {
		t.Fatalf("ws auth write: %v", err)
	}
	_, msg, err := conn.Read(wctx)
	if err != nil || !strings.Contains(string(msg), "/control/authenticated") {
		t.Fatalf("ws first frame = %q, %v", msg, err)
	}
	subFrame, _ := json.Marshal(map[string]string{"type": "subscribe", "topic": "/queue/log"})
	if err := conn.Write(wctx, websocket.MessageText, subFrame); err != nil {
		t.Fatalf("ws subscribe write: %v", err)
	}
	if _, msg, err = conn.Read(wctx); err != nil || !strings.Contains(string(msg), "/queue/log") {
		t.Fatalf("ws log snapshot = %q, %v", msg, err)
	}

	// Cancel: run returns nil, with the documented shutdown order.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v after cancel", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	conn.CloseNow()

	logsFirst := logs.String()
	// Restart over the same database: the persisted library makes the watcher
	// Manager resolve roots and load known files at boot.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	addr2, done2 := startRun(t, ctx2, cfg)
	if code, body := jsonReq(t, client, http.MethodGet, "http://"+addr2+"/api/v1/healthcheck", "", nil); code != http.StatusOK {
		t.Fatalf("healthcheck after restart = %d %s", code, body)
	}
	cancel2()
	if err := <-done2; err != nil {
		t.Fatalf("second run returned %v", err)
	}

	out := logsFirst
	order := []string{"shutting down", "http server stopped", "library watcher stopped",
		"push hub stopped", "job service stopped"}
	prev := -1
	for _, line := range order {
		i := strings.Index(out, `"msg":"`+line+`"`)
		if i < 0 {
			t.Fatalf("log line %q missing:\n%s", line, out)
		}
		if i < prev {
			t.Fatalf("log line %q out of order:\n%s", line, out)
		}
		prev = i
	}
	for _, line := range []string{"starting bookshop", "listening", "CORS is same-origin only"} {
		if !strings.Contains(out, `"msg":"`+line+`"`) {
			t.Errorf("startup log line %q missing", line)
		}
	}

	// No goroutine leak: allow background runtime/pgx goroutines to wind down.
	client.CloseIdleConnections()
	deadline := time.Now().Add(10 * time.Second)
	var now int
	for {
		now = runtime.NumGoroutine()
		if now <= baseline+2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if now > baseline+2 {
		buf := make([]byte, 1<<16)
		buf = buf[:runtime.Stack(buf, true)]
		t.Fatalf("goroutine leak: baseline %d, after shutdown %d\n%s", baseline, now, buf)
	}
}

func TestRunSafeModeAndCORSBranches(t *testing.T) {
	cfg := testConfig(t)
	cfg.ReadOnlyStorage = true
	cfg.AllowedOrigins = []string{"https://example.test"}
	cfg.LogFormat = "text"
	cfg.LogLevel = "debug"
	logs := captureLogs(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, done := startRun(t, ctx, cfg)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	out := logs.String()
	for _, want := range []string{"safe mode active", "CORS allows cross-origin requests"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
}

func TestRunListenErrorWhenAddressInUse(t *testing.T) {
	cfg := testConfig(t)
	captureLogs(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg.Addr = ln.Addr().String()

	errc := make(chan error, 1)
	go func() { errc <- run(context.Background(), cfg) }()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("expected a listen error")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not fail on a busy address")
	}
}

func TestRunStartupErrors(t *testing.T) {
	good := func(t *testing.T) *config.Config {
		return &config.Config{
			Addr: "127.0.0.1:0", LibraryRoot: t.TempDir(), ImportRoot: t.TempDir(), DataDir: t.TempDir(),
			DatabaseURL: "postgres://x:y@127.0.0.1:1/none?sslmode=disable&connect_timeout=2",
			DBMaxConns:  2, DBMinConns: 0, StatementTimeout: time.Second,
			LogLevel: "warn", LogFormat: "json",
		}
	}
	tests := []struct {
		name   string
		mutate func(*config.Config)
	}{
		{"unparseable DATABASE_URL", func(c *config.Config) { c.DatabaseURL = "://not a url" }},
		{"unreachable database", func(c *config.Config) {}},
		{"bad library root", func(c *config.Config) { c.LibraryRoot = "/nonexistent/bookshop-t131" }},
		{"data dir is a file", func(c *config.Config) {
			f := c.ImportRoot + "/file"
			if err := os.WriteFile(f, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			c.DataDir = f
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			cfg := good(t)
			tc.mutate(cfg)
			errc := make(chan error, 1)
			go func() { errc <- run(context.Background(), cfg) }()
			select {
			case err := <-errc:
				if err == nil {
					t.Fatal("expected a startup error")
				}
			case <-time.After(20 * time.Second):
				t.Fatal("startup error took too long")
			}
		})
	}
}

func TestRunMainConfigErrors(t *testing.T) {
	dir := t.TempDir()
	setEnv := func(t *testing.T, proxies string) {
		t.Setenv("LIBRARY_ROOT", dir)
		t.Setenv("IMPORT_DIR", dir)
		t.Setenv("DATA_DIR", dir)
		t.Setenv("DATABASE_URL", "postgres://x:y@127.0.0.1:1/none")
		t.Setenv("TRUSTED_PROXIES", proxies)
	}

	t.Run("invalid TRUSTED_PROXIES", func(t *testing.T) {
		setEnv(t, "bogus")
		err := runMain()
		if err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
			t.Fatalf("runMain = %v, want a TRUSTED_PROXIES error", err)
		}
	})
	t.Run("missing DATABASE_URL", func(t *testing.T) {
		setEnv(t, "")
		t.Setenv("DATABASE_URL", "")
		err := runMain()
		if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
			t.Fatalf("runMain = %v, want a DATABASE_URL error", err)
		}
	})
}

// TestRunMainSignalShutdown drives the production entry point end to end: env
// config, then SIGTERM to ourselves for graceful shutdown.
func TestRunMainSignalShutdown(t *testing.T) {
	cfg := testConfig(t)
	captureLogs(t)

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	probe.Close()

	t.Setenv("SERVER_ADDR", addr)
	t.Setenv("LIBRARY_ROOT", cfg.LibraryRoot)
	t.Setenv("IMPORT_DIR", cfg.ImportRoot)
	t.Setenv("DATA_DIR", cfg.DataDir)
	t.Setenv("DATABASE_URL", cfg.DatabaseURL)
	t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8")

	errc := make(chan error, 1)
	go func() { errc <- runMain() }()

	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := client.Get(fmt.Sprintf("http://%s/api/v1/healthcheck", addr))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-errc:
			t.Fatalf("runMain exited early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("server never became healthy")
		}
		time.Sleep(100 * time.Millisecond)
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("runMain = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runMain did not return after SIGTERM")
	}
}

// TestRunMountsOPDSChain proves the production wiring mounts chain 1 at the
// top-level /opds (spec 007): a feed with no credentials answers a 401
// text/plain Basic challenge (an unmounted chain would fall through to the
// SPA), while the retired /api/v1/opds and /api/v1/opds-credentials paths are
// plain JSON 404s.
func TestRunMountsOPDSChain(t *testing.T) {
	cfg := testConfig(t)
	captureLogs(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, done := startRun(t, ctx, cfg)
	base := "http://" + addr
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}

	for _, path := range []string{"/opds", "/opds/", "/opds/recent", "/opds/no-such-feed"} {
		resp, err := client.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Errorf("GET %s Content-Type = %q, want text/plain", path, ct)
		}
		if resp.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("GET %s carried no Basic challenge", path)
		}
	}

	for _, path := range []string{"/api/v1/opds/", "/api/v1/opds/recent", "/api/v1/opds-credentials"} {
		if code, body := jsonReq(t, client, http.MethodGet, base+path, "", nil); code != http.StatusNotFound ||
			!strings.Contains(string(body), "ENDPOINT_NOT_FOUND") {
			t.Errorf("GET %s = %d %s, want 404 ENDPOINT_NOT_FOUND", path, code, body)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not shut down")
	}
}
