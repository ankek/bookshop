package api_test

// T029: GET /api/v1/books sort=metadataMatchScore and matchScoreMax (FR-019,
// A14).

import (
	"context"
	"net/http"
	"testing"
)

func listTitles(t *testing.T, s *server, query string) []string {
	t.Helper()
	body := s.raw(s.expect(s.do(http.MethodGet, "/api/v1/books"+query, nil), http.StatusOK))
	var out []string
	for _, c := range body["content"].([]any) {
		out = append(out, c.(map[string]any)["metadata"].(map[string]any)["title"].(string))
	}
	return out
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestMetadataListFilter(t *testing.T) {
	s, _ := newRefreshFixture(t)
	ctx := context.Background()
	// Refresh One/Two/Three: scores 80 and 30, the third never enriched.
	for title, score := range map[string]int{"Refresh One": 80, "Refresh Two": 30} {
		if _, err := s.pool.Exec(ctx,
			`UPDATE book_metadata SET match_score = $2 WHERE title = $1`, title, score); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, query string
		want        []string
	}{
		{"sort asc, never-enriched last", "?sort=metadataMatchScore,asc", []string{"Refresh Two", "Refresh One", "Refresh Three"}},
		{"sort desc, never-enriched last", "?sort=metadataMatchScore,desc", []string{"Refresh One", "Refresh Two", "Refresh Three"}},
		{"max filter inclusive, never-enriched excluded", "?matchScoreMax=80&sort=metadataMatchScore,asc", []string{"Refresh Two", "Refresh One"}},
		{"max filter narrows", "?matchScoreMax=30", []string{"Refresh Two"}},
		{"max 100 excludes never-enriched", "?matchScoreMax=100&sort=title,asc", []string{"Refresh One", "Refresh Two"}},
		{"max 0 is empty", "?matchScoreMax=0", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := listTitles(t, s, tc.query); !sameStrings(got, tc.want) {
				t.Fatalf("%s = %v, want %v", tc.query, got, tc.want)
			}
		})
	}

	t.Run("invalid matchScoreMax is VALIDATION_FAILED", func(t *testing.T) {
		for _, v := range []string{"-1", "101", "abc", "1.5", "50x"} {
			rec := s.expect(s.do(http.MethodGet, "/api/v1/books?matchScoreMax="+v, nil), http.StatusBadRequest)
			if code := s.raw(rec)["code"]; code != "VALIDATION_FAILED" {
				t.Fatalf("matchScoreMax=%s code = %v", v, code)
			}
		}
	})

	t.Run("unknown sort still rejected", func(t *testing.T) {
		rec := s.expect(s.do(http.MethodGet, "/api/v1/books?sort=nope,asc", nil), http.StatusBadRequest)
		assertGolden(t, "error-invalid-sort-field", rec.Body.Bytes())
	})

	t.Run("golden", func(t *testing.T) {
		rec := s.expect(s.do(http.MethodGet, "/api/v1/books?matchScoreMax=80&sort=metadataMatchScore,asc", nil), http.StatusOK)
		assertGolden(t, "books-page-matchscore", rec.Body.Bytes())
	})
}
