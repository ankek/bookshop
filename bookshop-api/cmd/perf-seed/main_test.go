package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func TestPlanDeterministicAndErrors(t *testing.T) {
	o := SeedOptions{Books: 50, Files: 100, Fixtures: "sparse", Seed: 7}
	b1, f1, na, err := plan(o)
	if err != nil {
		t.Fatal(err)
	}
	b2, f2, _, _ := plan(o)
	if len(b1) != 50 || len(f1) != 100 || na != 6 {
		t.Fatalf("got %d books %d files %d authors", len(b1), len(f1), na)
	}
	for i := range b1 {
		if b1[i].title != b2[i].title {
			t.Fatal("plan not deterministic")
		}
	}
	if f1[0].size != sparseSize || f2[0].subPath != f1[0].subPath {
		t.Fatal("unexpected file plan")
	}
	// uneven split: extra files go to the first books
	_, f, _, err := plan(SeedOptions{Books: 3, Files: 5, Fixtures: "empty"})
	if err != nil || len(f) != 5 || f[0].size != 0 {
		t.Fatalf("uneven: %v %d", err, len(f))
	}

	for name, bad := range map[string]SeedOptions{
		"no books":    {Books: 0, Files: 1, Fixtures: "none"},
		"few files":   {Books: 5, Files: 4, Fixtures: "none"},
		"too many":    {Books: 1, Files: 100, Fixtures: "none"},
		"bad fixture": {Books: 1, Files: 1, Fixtures: "weird"},
	} {
		if _, _, _, err := plan(bad); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestPlanDuplicateRate(t *testing.T) {
	base := SeedOptions{Books: 1000, Files: 1000, Fixtures: "none", Seed: 3}
	plain, _, _, err := plan(base)
	if err != nil {
		t.Fatal(err)
	}

	o := base
	o.DuplicateRate = 0.05
	books, _, _, err := plan(o)
	if err != nil {
		t.Fatal(err)
	}
	const k = 50
	key := func(b bookPlan) string { return b.title + "|" + fmt.Sprint(b.authors) }
	seen := map[string]int{}
	for _, b := range books {
		seen[key(b)]++
	}
	groups := 0
	for _, n := range seen {
		if n == 2 {
			groups++
		} else if n != 1 {
			t.Fatalf("a title/author key occurs %d times, want 1 or 2", n)
		}
	}
	if groups != k {
		t.Errorf("duplicate groups = %d, want %d (5%% of 1000)", groups, k)
	}
	// Everything before the copied tail is untouched, and rate 0 changes nothing.
	for i := 0; i < len(books)-k; i++ {
		if key(books[i]) != key(plain[i]) {
			t.Fatalf("book %d changed by the duplicate rate", i)
		}
	}
	again, _, _, _ := plan(o)
	for i := range books {
		if key(books[i]) != key(again[i]) {
			t.Fatal("duplicate plan not deterministic")
		}
	}

	for _, bad := range []float64{-0.1, 0.51} {
		o.DuplicateRate = bad
		if _, _, _, err := plan(o); err == nil {
			t.Errorf("rate %v: expected error", bad)
		}
	}
}

func TestSeedFixturesAndReset(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	root := t.TempDir()
	o := SeedOptions{Root: root, Books: 50, Files: 100, Fixtures: "sparse", Seed: 1, Workers: 2}

	id, err := Seed(ctx, pool, o)
	if err != nil {
		t.Fatal(err)
	}
	var books, files, authors, links int
	q := func(dst *int, sql string) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, id).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	q(&books, `SELECT count(*) FROM books WHERE library_id=$1`)
	q(&files, `SELECT count(*) FROM book_files bf JOIN books b ON b.id=bf.book_id WHERE b.library_id=$1`)
	q(&authors, `SELECT count(*) FROM authors WHERE name LIKE 'Perf Author %' AND $1::bigint > 0`)
	q(&links, `SELECT count(*) FROM book_authors ba JOIN books b ON b.id=ba.book_id WHERE b.library_id=$1`)
	if books != 50 || files != 100 || authors != 6 || links < 50 {
		t.Fatalf("rows: books=%d files=%d authors=%d links=%d", books, files, authors, links)
	}

	fi, err := os.Stat(filepath.Join(root, "perf", "d0000", "book-000000.epub"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != sparseSize || !fi.ModTime().Equal(fixtureTime) {
		t.Fatalf("fixture size=%d mtime=%v", fi.Size(), fi.ModTime())
	}

	// A second seed without -reset refuses.
	if _, err := Seed(ctx, pool, o); err == nil || !strings.Contains(err.Error(), "-reset") {
		t.Fatalf("want already-exists error, got %v", err)
	}
	// With reset it replaces the library and fixtures.
	o.Reset, o.Fixtures = true, "empty"
	id2, err := Seed(ctx, pool, o)
	if err != nil {
		t.Fatal(err)
	}
	if id2 == id {
		t.Fatal("expected a new library id")
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM libraries WHERE name='perf-library'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("libraries=%d err=%v", n, err)
	}
	fi, err = os.Stat(filepath.Join(root, "perf", "d0000", "book-000000.epub"))
	if err != nil || fi.Size() != 0 {
		t.Fatalf("after reset: %v %v", fi, err)
	}
}

func TestSeedNoneAndValidation(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()

	// Defaults for Workers/Fixtures with no root: sparse needs a root.
	if _, err := Seed(ctx, pool, SeedOptions{Books: 2, Files: 2}); err == nil || !strings.Contains(err.Error(), "-root") {
		t.Fatalf("want -root error, got %v", err)
	}
	if _, err := Seed(ctx, pool, SeedOptions{Books: 0, Files: 0, Fixtures: "none"}); err == nil {
		t.Fatal("want plan error")
	}
	id, err := Seed(ctx, pool, SeedOptions{Books: 10, Files: 20, Fixtures: "none"})
	if err != nil || id <= 0 {
		t.Fatalf("id=%d err=%v", id, err)
	}
}

func TestWriteFixturesCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	files := []filePlan{{subPath: "perf/d0000/a.epub"}, {subPath: "perf/d0000/b.epub"}}
	if err := writeFixtures(ctx, t.TempDir(), files, 1); err == nil {
		t.Fatal("want context error")
	}
}

func TestWriteFixtureErrors(t *testing.T) {
	root := t.TempDir()
	// directory missing -> create error
	if err := writeFixture(root, filePlan{subPath: "nope/x.epub"}); err == nil {
		t.Fatal("want create error")
	}
	// root is a file -> MkdirAll fails
	f := filepath.Join(root, "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := writeFixtures(context.Background(), f, []filePlan{{subPath: "perf/d0000/a.epub"}}, 1)
	if err == nil {
		t.Fatal("want mkdir error")
	}
}

func TestRunDispatch(t *testing.T) {
	ctx := context.Background()
	var out, errb bytes.Buffer
	if code := realMain(ctx, nil, &out, &errb); code != 1 || !strings.Contains(errb.String(), "usage: perf-seed") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	errb.Reset()
	if code := realMain(ctx, []string{"bogus"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), `unknown command "bogus"`) {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if err := run(ctx, []string{"seed", "-nope"}, &out); err == nil {
		t.Fatal("want flag error")
	}
	if err := run(ctx, []string{"measure", "-nope"}, &out); err == nil {
		t.Fatal("want flag error")
	}
}

func TestRunSeedCLI(t *testing.T) {
	pool := postgres.TestPool(t) // skips without a DB and resets it
	_ = pool
	url := os.Getenv("TEST_DATABASE_URL")
	root := t.TempDir()
	ctx := context.Background()

	var out bytes.Buffer
	t.Setenv("DATABASE_URL", "")
	if err := run(ctx, []string{"seed", "-root", root}, &out); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("want DATABASE_URL error, got %v", err)
	}
	if err := run(ctx, []string{"seed", "-database-url", "postgres://x:y@127.0.0.1:1/z?sslmode=disable&connect_timeout=1", "-root", root}, &out); err == nil {
		t.Fatal("want connect error")
	}

	t.Setenv("DATABASE_URL", url)
	t.Setenv("LIBRARY_ROOT", root)
	out.Reset()
	if err := run(ctx, []string{"seed", "-books", "50", "-files", "100", "-reset"}, &out); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^seeded library id=([0-9]+) books=50 files=100 fixtures=sparse in .+\n` +
		`next: perf-seed measure -base-url http://HOST:PORT -user U -password P -library-id [0-9]+\n$`)
	if !re.MatchString(out.String()) {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

// fakeServer implements the endpoints the driver touches.
func fakeServer(t *testing.T, scanStatus int, slow bool) *httptest.Server {
	t.Helper()
	var polls atomic.Int32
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
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if slow {
			time.Sleep(20 * time.Millisecond)
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	mux.HandleFunc("POST /api/v1/libraries/{id}/scan", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(scanStatus)
		_, _ = w.Write([]byte(`{"id":"t1","status":"RUNNING"}`))
	})
	mux.HandleFunc("GET /api/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		st := "RUNNING"
		if polls.Add(1) >= 2 {
			st = "COMPLETED"
		}
		_, _ = w.Write([]byte(`{"id":"t1","status":"` + st + `"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestRunMeasure(t *testing.T) {
	srv := fakeServer(t, http.StatusAccepted, false)
	ctx := context.Background()
	common := []string{"-base-url", srv.URL + "/", "-requests", "20", "-concurrency", "2", "-size", "5", "-max-page", "3", "-poll", "10ms"}

	// idle only, with -token
	var out bytes.Buffer
	if err := run(ctx, append([]string{"measure", "-token", "tok"}, common...), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "GET /books") || !strings.Contains(out.String(), "NFR-05: PASS") {
		t.Fatalf("output:\n%s", out.String())
	}

	// login + during-scan phase
	out.Reset()
	args := append([]string{"measure", "-user", "u", "-password", "pw", "-library-id", "3"}, common...)
	if err := run(ctx, args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "during scan") || !strings.Contains(out.String(), "scan task t1 ended COMPLETED") {
		t.Fatalf("output:\n%s", out.String())
	}
}

func TestRunMeasureErrors(t *testing.T) {
	srv := fakeServer(t, http.StatusAccepted, false)
	ctx := context.Background()
	var out bytes.Buffer
	t.Setenv("BOOKSHOP_TOKEN", "")
	t.Setenv("BOOKSHOP_PASSWORD", "")

	if err := run(ctx, []string{"measure", "-base-url", srv.URL}, &out); err == nil || !strings.Contains(err.Error(), "-token or -user") {
		t.Fatalf("got %v", err)
	}
	if err := run(ctx, []string{"measure", "-base-url", srv.URL, "-user", "u", "-password", "bad"}, &out); err == nil {
		t.Fatal("want login error")
	}
	// bad token -> every request errors -> measure error / targets not met
	out.Reset()
	err := run(ctx, []string{"measure", "-base-url", srv.URL, "-token", "wrong", "-requests", "5", "-concurrency", "1"}, &out)
	if err == nil {
		t.Fatal("want failure")
	}
	if !strings.Contains(out.String(), "NFR-05: FAIL") {
		t.Fatalf("output:\n%s", out.String())
	}
	// scan start rejected
	bad := fakeServer(t, http.StatusInternalServerError, false)
	out.Reset()
	err = run(ctx, []string{"measure", "-base-url", bad.URL, "-token", "tok", "-requests", "5", "-concurrency", "1",
		"-library-id", "1", "-poll", "10ms"}, &out)
	if err == nil || !strings.Contains(err.Error(), "scan") {
		t.Fatalf("got %v", err)
	}
}

func TestPlanMatchScores(t *testing.T) {
	books, _, _, err := plan(SeedOptions{Books: 2000, Files: 2000, Fixtures: "none", Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	var nulls, low, high int
	for _, b := range books {
		switch {
		case b.matchScore == nil:
			nulls++
		case *b.matchScore < 0 || *b.matchScore > 100:
			t.Fatalf("score out of range: %d", *b.matchScore)
		case *b.matchScore <= 20:
			low++
		case *b.matchScore >= 80:
			high++
		}
	}
	if nulls < 250 || nulls > 550 || low == 0 || high == 0 {
		t.Errorf("nulls=%d low=%d high=%d", nulls, low, high)
	}
	again, _, _, _ := plan(SeedOptions{Books: 2000, Files: 2000, Fixtures: "none", Seed: 3})
	for i := range books {
		if (books[i].matchScore == nil) != (again[i].matchScore == nil) ||
			books[i].matchScore != nil && *books[i].matchScore != *again[i].matchScore {
			t.Fatal("scores not deterministic")
		}
	}
}

func TestRunMeasureMetadata(t *testing.T) {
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
		if r.URL.Query().Get("page") != "0" && r.URL.Query().Get("size") == "100" {
			_, _ = w.Write([]byte(`{"content":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"content":[{"id":1},{"id":2},{"id":3}]}`))
	})
	mux.HandleFunc("PUT /api/v1/books/{id}/metadata", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("POST /api/v1/books/metadata/bulk-edit", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"updated":3}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx := context.Background()
	t.Setenv("BOOKSHOP_TOKEN", "")
	t.Setenv("BOOKSHOP_PASSWORD", "")

	common := []string{"-base-url", srv.URL + "/", "-put-requests", "6", "-bulk-runs", "2", "-bulk-size", "3",
		"-list-requests", "4", "-concurrency", "2", "-size", "5", "-max-page", "3"}
	var out bytes.Buffer
	if err := run(ctx, append([]string{"measure-metadata", "-user", "u", "-password", "pw"}, common...), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "SC-011: PASS") {
		t.Fatalf("output:\n%s", out.String())
	}

	if err := run(ctx, []string{"measure-metadata", "-base-url", srv.URL}, &out); err == nil || !strings.Contains(err.Error(), "-token or -user") {
		t.Fatalf("got %v", err)
	}
	if err := run(ctx, []string{"measure-metadata", "-base-url", srv.URL, "-user", "u", "-password", "bad"}, &out); err == nil {
		t.Fatal("want login error")
	}
	if err := run(ctx, []string{"measure-metadata", "-nope"}, &out); err == nil {
		t.Fatal("want flag error")
	}
	// targets not met: every request fails with a wrong-method server
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	out.Reset()
	if err := run(ctx, []string{"measure-metadata", "-base-url", dead.URL, "-token", "x"}, &out); err == nil {
		t.Fatal("want failure")
	}
	out.Reset()
	bad := append([]string{"measure-metadata", "-token", "x", "-base-url", srv.URL}, "-bulk-size", "3", "-put-requests", "1")
	_ = bad
}
