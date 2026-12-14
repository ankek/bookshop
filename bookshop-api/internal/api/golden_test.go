package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// -update rewrites the golden files instead of asserting against them. Run it
// deliberately, then read the diff: an unintended change to the wire is
// exactly what these files exist to make visible.
//
//	go test ./internal/api/ -run TestGolden -update
var updateGolden = flag.Bool("update", false, "rewrite the golden files under testdata/golden")

// TestGoldenResponses pins the serialized shape of every representative
// response (api-structure.md §10).
//
// The checks in internal/api/dto catch an untagged or miscased *field*. They
// cannot catch a field that stopped being emitted, a null that became an
// absent key, an envelope that lost a member, or a number that became a
// string — because they inspect types, not output. This does, by comparing
// whole documents.
//
// These are regression tests, not contract tests: the files were generated
// from this implementation, so they prove the wire has not changed since, not
// that it matches the Java app. They become contract tests the moment G1
// supplies real captures (§0) — the format is plain pretty-printed JSON
// precisely so a captured response can be dropped in as a replacement.
func TestGoldenResponses(t *testing.T) {
	s := newServer(t).asAdmin()

	// A small deterministic world. TestPool truncates with RESTART IDENTITY,
	// so the generated ids are stable across runs.
	writeEPUBWithCover(t, s.root, "Dune.epub", "Dune")
	writeEPUB(t, s.root, "Children.epub", "Children of Dune")
	lib := s.createLibrary("Fiction")
	s.scan(lib)

	page := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	bookID := int64(page["content"].([]any)[0].(map[string]any)["id"].(float64))

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
		want   int
	}{
		{"healthcheck", http.MethodGet, "/api/v1/healthcheck", nil, http.StatusOK},
		{"settings-public", http.MethodGet, "/api/v1/settings/public", nil, http.StatusOK},
		{"setup-status", http.MethodGet, "/api/v1/setup/status", nil, http.StatusOK},
		{"settings", http.MethodGet, "/api/v1/settings", nil, http.StatusOK},
		{"auth-me", http.MethodGet, "/api/v1/auth/me", nil, http.StatusOK},
		{"users", http.MethodGet, "/api/v1/users", nil, http.StatusOK},
		{"user", http.MethodGet, "/api/v1/users/1", nil, http.StatusOK},
		{"libraries", http.MethodGet, "/api/v1/libraries", nil, http.StatusOK},
		{"library", http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d", lib), nil, http.StatusOK},
		{"library-health", http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d/health", lib), nil, http.StatusOK},
		{"books-page", http.MethodGet, "/api/v1/books", nil, http.StatusOK},
		{"books-page-empty", http.MethodGet, "/api/v1/books?search=nothingmatchesthis", nil, http.StatusOK},
		{"book", http.MethodGet, fmt.Sprintf("/api/v1/books/%d", bookID), nil, http.StatusOK},
		{"book-cover-token", http.MethodGet, fmt.Sprintf("/api/v1/books/%d/cover-token", bookID), nil, http.StatusOK},
		{"authors", http.MethodGet, "/api/v1/authors", nil, http.StatusOK},
		{"series", http.MethodGet, "/api/v1/series", nil, http.StatusOK},
		{"search", http.MethodGet, "/api/v1/search?q=dune&limit=10", nil, http.StatusOK},
		{"tasks", http.MethodGet, "/api/v1/tasks", nil, http.StatusOK},

		// Error bodies are as much of the contract as success bodies: a client
		// branches on `code`, and `details` must be present-but-null rather
		// than absent.
		{"error-endpoint-not-found", http.MethodGet, "/api/v1/no-such-thing", nil, http.StatusNotFound},
		{"error-book-not-found", http.MethodGet, "/api/v1/books/999999", nil, http.StatusNotFound},
		{"error-invalid-sort-field", http.MethodGet, "/api/v1/books?sort=nope,asc", nil, http.StatusBadRequest},
		{"error-validation-details", http.MethodPut, "/api/v1/settings",
			map[string]any{"defaultPageSize": 9999}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := s.expect(s.do(tc.method, tc.path, tc.body), tc.want)
			assertGolden(t, tc.name, rec.Body.Bytes())
		})
	}

	// The caller's own status, filtered and rendered. Seeded by SQL because
	// the setter is a separate endpoint with its own tests; this pins only the
	// resource shape.
	t.Run("books-page-read-status", func(t *testing.T) {
		pool := rsPool(t)
		if _, err := pool.Exec(context.Background(),
			`INSERT INTO user_book_status (user_id, book_id, status)
			 VALUES (1, $1, 'READING')`, bookID); err != nil {
			t.Fatal(err)
		}
		rec := s.expect(s.do(http.MethodGet, "/api/v1/books?readStatus=READING", nil), http.StatusOK)
		assertGolden(t, "books-page-read-status", rec.Body.Bytes())

		bad := s.do(http.MethodGet, "/api/v1/books?readStatus=BOGUS", nil)
		if bad.Code != http.StatusBadRequest {
			t.Fatalf("invalid readStatus = %d, want 400", bad.Code)
		}
	})

	// The setter runs after the filter subtest: that one seeds the row by
	// plain INSERT, which this upsert would otherwise collide with.
	t.Run("read-status-set", func(t *testing.T) {
		rec := s.expect(s.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/read-status", bookID),
			map[string]any{"status": "READ"}), http.StatusOK)
		assertGolden(t, "read-status-set", rec.Body.Bytes())
	})

	// T013: the edit runs last, because it changes the book the goldens above
	// describe. A failed edit changes nothing.
	t.Run("metadata-put", func(t *testing.T) {
		path := fmt.Sprintf("/api/v1/books/%d/metadata", bookID)
		bad := s.expect(s.do(http.MethodPut, path,
			map[string]any{"title": nil, "pageCount": -3, "colour": "red"}), http.StatusBadRequest)
		assertGolden(t, "error-metadata-validation", bad.Body.Bytes())
		bad = s.expect(s.do(http.MethodPut, path,
			map[string]any{"title": nil, "pageCount": -3}), http.StatusBadRequest)
		assertGolden(t, "error-metadata-validation-fields", bad.Body.Bytes())

		rec := s.expect(s.do(http.MethodPut, path, map[string]any{
			"subtitle": "A Golden Subtitle", "publisher": "Golden House", "pageCount": 412,
			"tags": []string{"golden"}, "categoriesLocked": true,
		}), http.StatusOK)
		assertGolden(t, "metadata-put-book", rec.Body.Bytes())
	})

	// T028: candidates and the candidate apply, over replay servers serving the
	// provider fixtures. Open Library is down (503), Google Books answers the
	// Dune search; the apply re-fetches the Google Books volume for the score.
	t.Run("metadata-candidates", func(t *testing.T) {
		rp := newReplay(t,
			[]providertest.Route{{Path: "/search.json", Status: http.StatusServiceUnavailable, Body: []byte(`{"error":"x"}`)}},
			[]providertest.Route{
				gbFile("/books/v1/volumes", nil, "volumes-search.json"),
				gbFile("/books/v1/volumes/"+gbID, nil, "volume-hbT1kQAAQBAJ.json"),
			})
		s.mdSvc.Providers = rp.mgr
		rec := s.expect(s.do(http.MethodPost,
			fmt.Sprintf("/api/v1/books/%d/metadata/candidates", bookID), map[string]any{}), http.StatusOK)
		assertGolden(t, "metadata-candidates", rec.Body.Bytes())

		// The record pairing is fixture-only: it pins the response shape.
		rec = s.expect(s.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/metadata", bookID), map[string]any{
			"description": "Applied from a provider", "isbn13": "9780547928227", "pageCount": 300,
			"source": map[string]any{"provider": "googlebooks", "externalId": gbID},
		}), http.StatusOK)
		assertGolden(t, "metadata-put-source-book", rec.Body.Bytes())
	})

	// T036: the refresh summary of a finished run, seeded by SQL so the
	// outcomes are deterministic (the worker's own results are not what this
	// pins). All eight outcome keys are present, zero or not.
	t.Run("metadata-refresh-summary", func(t *testing.T) {
		pool := rsPool(t)
		if _, err := pool.Exec(context.Background(),
			`INSERT INTO tasks (id, type, status, finished_at) VALUES ('golden-refresh', 'METADATA_REFRESH', 'COMPLETED', now())`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(context.Background(),
			`INSERT INTO metadata_refresh_items (task_id, book_id, outcome, finished_at)
			 VALUES ('golden-refresh', $1, 'APPLIED', now())`, bookID); err != nil {
			t.Fatal(err)
		}
		rec := s.expect(s.do(http.MethodGet, "/api/v1/metadata/refresh/golden-refresh/summary", nil), http.StatusOK)
		assertGolden(t, "metadata-refresh-summary", rec.Body.Bytes())

		rec = s.expect(s.do(http.MethodGet, "/api/v1/metadata/refresh/no-such-task/summary", nil), http.StatusNotFound)
		assertGolden(t, "error-task-not-found", rec.Body.Bytes())
	})
}

// assertGolden compares one response against testdata/golden/<name>.json.
func assertGolden(t *testing.T, name string, body []byte) {
	t.Helper()

	var parsed any
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("response is not JSON: %v\n%s", err, body)
	}

	// SetEscapeHTML(false): the default would render every `<` in a
	// placeholder as \u003c, and these files are meant to be read in a diff.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(normalizeVolatile(parsed)); err != nil {
		t.Fatal(err)
	}
	got := buf.Bytes()

	path := filepath.Join("testdata", "golden", name+".json")

	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden file: %v\nRegenerate with: go test ./internal/api/ -run TestGolden -update", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("wire shape changed for %s.\n--- want ---\n%s\n--- got ---\n%s\n"+
			"If this change is intended, regenerate with -update and review the diff.",
			name, want, got)
	}
}

// volatileKeys hold values that differ between runs. Their *keys* still have
// to appear — that is most of what these files check — so the value is
// replaced rather than the key removed.
var volatileKeys = map[string]bool{
	"timestamp": true, "createdAt": true, "updatedAt": true, "addedAt": true,
	"startedAt": true, "finishedAt": true, "expiresAt": true, "lastLoginAt": true,
	"coverUpdatedAt": true, "scannedAt": true,
	"lastSuccessAt": true, "lastErrorAt": true,
	"accessToken": true, "refreshToken": true, "token": true,
	"version": true, "libraryRoot": true, "importRoot": true,
}

// `path` is deliberately absent: in an error body it is the request path, and
// in a library it is a content-root-relative folder (§12.12). Both are stable,
// and both are worth pinning. Only the absolute deployment roots reported by
// the settings resource are volatile, and those have their own keys.

// stableStringIDs are string `id` values that are part of the contract, not
// generated: the provider ids of the candidates response (T028).
var stableStringIDs = map[string]bool{"openlibrary": true, "googlebooks": true}

// normalizeVolatile replaces run-dependent values with a placeholder of the
// same JSON type, so the file stays diffable and a null-vs-absent regression
// still shows up.
//
// `id` is deliberately not in volatileKeys: a book, library, or user id is a
// stable small integer under RESTART IDENTITY, and that it serializes as a
// JSON *number* is part of the contract (§1.6). Only a string id — a task's
// generated identifier — is volatile.
func normalizeVolatile(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			switch {
			case val == nil:
				out[k] = nil
			case volatileKeys[k]:
				out[k] = placeholder(k, val)
			case k == "id":
				if str, isString := val.(string); isString && !stableStringIDs[str] {
					out[k] = "<generated-id>"
				} else {
					out[k] = normalizeVolatile(val)
				}
			default:
				out[k] = normalizeVolatile(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = normalizeVolatile(val)
		}
		return out
	default:
		return v
	}
}

func placeholder(key string, val any) any {
	if _, isString := val.(string); !isString {
		// A volatile key that is not a string still gets normalized, but the
		// type change would itself be a contract break worth seeing.
		return val
	}
	return "<" + key + ">"
}
