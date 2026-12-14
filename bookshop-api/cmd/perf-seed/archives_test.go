package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/perf"
)

func TestRunSeedArchivesWritesZips(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	t.Setenv("DATABASE_URL", "")
	args := []string{"seed-archives", "-root", root, "-entries", "12", "-entry-bytes", "2048", "-big-bytes", "65536"}
	if err := run(context.Background(), args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "perf-many.zip (12 entries)") || !strings.Contains(out.String(), "next: scan the library") {
		t.Fatalf("output:\n%s", out.String())
	}
	dir := filepath.Join(root, archiveDir)

	zr, err := zip.OpenReader(filepath.Join(dir, "perf-many.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 12 {
		t.Fatalf("perf-many.zip has %d entries, want 12", len(zr.File))
	}
	for i, f := range zr.File {
		if f.Name != perf.ArchiveEntryName(i) {
			t.Errorf("entry %d named %q, want %q", i, f.Name, perf.ArchiveEntryName(i))
		}
		if f.UncompressedSize64 != 2048 {
			t.Errorf("entry %d size %d", i, f.UncompressedSize64)
		}
	}

	zb, err := zip.OpenReader(filepath.Join(dir, "perf-big.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zb.Close()
	if len(zb.File) != 1 || zb.File[0].Name != perf.ArchiveBigEntryName || zb.File[0].UncompressedSize64 != 65536 {
		t.Fatalf("perf-big.zip entries: %+v", zb.File)
	}
}

func TestRunSeedArchivesErrors(t *testing.T) {
	ctx := context.Background()
	var out bytes.Buffer
	t.Setenv("LIBRARY_ROOT", "")
	t.Setenv("DATABASE_URL", "")

	if err := run(ctx, []string{"seed-archives"}, &out); err == nil || !strings.Contains(err.Error(), "-root") {
		t.Fatalf("want root error, got %v", err)
	}
	if err := run(ctx, []string{"seed-archives", "-nope"}, &out); err == nil {
		t.Fatal("want flag error")
	}
	root := t.TempDir()
	if err := run(ctx, []string{"seed-archives", "-root", root, "-entries", "0"}, &out); err == nil || !strings.Contains(err.Error(), "must be positive") {
		t.Fatalf("want positive error, got %v", err)
	}
	// Root is a file, so MkdirAll fails.
	file := filepath.Join(root, "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"seed-archives", "-root", file, "-entries", "1", "-entry-bytes", "10", "-big-bytes", "10"}, &out); err == nil {
		t.Fatal("want mkdir error")
	}
	// Unreachable database after the fixtures are written.
	err := run(ctx, []string{"seed-archives", "-root", root, "-entries", "1", "-entry-bytes", "10", "-big-bytes", "10",
		"-database-url", "postgres://x:y@127.0.0.1:1/z?sslmode=disable&connect_timeout=1"}, &out)
	if err == nil {
		t.Fatal("want connect error")
	}
}

func TestRunMeasureArchivesScan(t *testing.T) {
	var out bytes.Buffer
	args := []string{"measure-archives", "-scenario", "scan", "-entries", "20", "-entry-bytes", "2048",
		"-store-latency", "0", "-tmp-dir", t.TempDir()}
	err := run(context.Background(), args[:], &out)
	// The throughput ratio is timing dependent at this size, so a "targets not
	// met" verdict is acceptable; any other error is not.
	if err != nil && !strings.Contains(err.Error(), "targets not met: NFR-008/NFR-009") {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if out.Len() == 0 {
		t.Fatal("no report written")
	}
}

func TestRunMeasureArchivesErrors(t *testing.T) {
	ctx := context.Background()
	var out bytes.Buffer
	t.Setenv("BOOKSHOP_TOKEN", "")
	t.Setenv("BOOKSHOP_PASSWORD", "")

	if err := run(ctx, []string{"measure-archives", "-scenario", "bogus"}, &out); err == nil || !strings.Contains(err.Error(), `unknown -scenario "bogus"`) {
		t.Fatalf("got %v", err)
	}
	if err := run(ctx, []string{"measure-archives", "-nope"}, &out); err == nil {
		t.Fatal("want flag error")
	}
	if err := run(ctx, []string{"measure-archives", "-scenario", "http"}, &out); err == nil || !strings.Contains(err.Error(), "-token or -user") {
		t.Fatalf("got %v", err)
	}
	if code := realMain(ctx, []string{"measure-archives", "-scenario", "bogus"}, &out, &out); code != 1 {
		t.Fatalf("code=%d", code)
	}
	if err := run(ctx, []string{"measure-archives", "-scenario", "scan", "-tmp-dir", filepath.Join(t.TempDir(), "missing")}, &out); err == nil {
		t.Fatal("want scratch dir error")
	}

	srv := archiveServer(t, 4096)
	if err := run(ctx, []string{"measure-archives", "-scenario", "http", "-base-url", srv.URL, "-user", "u", "-password", "bad"}, &out); err == nil {
		t.Fatal("want login error")
	}
	// Scan start rejected by the server.
	if err := run(ctx, []string{"measure-archives", "-scenario", "http", "-base-url", srv.URL, "-token", "tok", "-library-id", "1", "-poll", "10ms"}, &out); err == nil {
		t.Fatal("want scan error")
	}
	// A token the server rejects: the entry cannot be found.
	if err := run(ctx, []string{"measure-archives", "-scenario", "http", "-base-url", srv.URL, "-token", "wrong"}, &out); err == nil {
		t.Fatal("want find-entry error")
	}
}

// archiveServer fakes the endpoints the HTTP archive scenarios touch: login,
// the book search that finds the zip entry, a Range-capable download, and the
// plain book list.
func archiveServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	body := bytes.Repeat([]byte("x"), size)
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["password"] != "pw" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "tok"})
	})
	mux.HandleFunc("GET /api/v1/books", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		if r.URL.Query().Get("search") == "" {
			_, _ = w.Write([]byte(`{"content":[]}`))
			return
		}
		entry := "big.bin"
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{
			"id": 7,
			"files": []any{map[string]any{
				"id": 9, "fileName": "big.bin", "sizeBytes": size, "archiveEntryPath": &entry,
			}},
		}}})
	})
	mux.HandleFunc("GET /api/v1/books/7/files/9/download", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(size))
		http.ServeContent(w, r, "big.bin", time.Time{}, bytes.NewReader(body))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestRunMeasureArchivesHTTP(t *testing.T) {
	srv := archiveServer(t, 4096)
	var out bytes.Buffer
	args := []string{"measure-archives", "-scenario", "http", "-base-url", srv.URL + "/", "-user", "u", "-password", "pw",
		"-download-requests", "3", "-range-requests", "2", "-requests", "10", "-concurrency", "2", "-size", "5", "-max-page", "2"}
	if err := run(context.Background(), args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{"entry size: 4096 bytes", "deflated entry TTFB", "NFR-010/NFR-011: PASS"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}
