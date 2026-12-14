package httpx

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// The envelope is frozen by C5. This test pins the exact serialization,
// including field order-independent presence of every key, because the Angular
// services parse this shape on every list screen.
func TestPageEnvelopeShape(t *testing.T) {
	p := NewPage([]string{"a", "b"}, PageRequest{Page: 0, Size: 20}, 2)

	buf, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	if err := json.Unmarshal(buf, &got); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{
		"content":          []any{"a", "b"},
		"totalElements":    float64(2),
		"totalPages":       float64(1),
		"number":           float64(0),
		"size":             float64(20),
		"first":            true,
		"last":             true,
		"numberOfElements": float64(2),
		"empty":            false,
		"sort":             map[string]any{"sorted": false, "unsorted": true, "empty": true},
	}

	if len(got) != len(want) {
		t.Fatalf("envelope has %d keys, want %d: %s", len(got), len(want), buf)
	}
	for k, wv := range want {
		gv, ok := got[k]
		if !ok {
			t.Errorf("missing key %q", k)
			continue
		}
		if g, w := toJSON(t, gv), toJSON(t, wv); g != w {
			t.Errorf("key %q = %s, want %s", k, g, w)
		}
	}
}

// An empty page must serialize content as [] and never null: client code
// iterates it unconditionally.
func TestEmptyPageContentIsArrayNotNull(t *testing.T) {
	p := NewPage[string](nil, PageRequest{Page: 0, Size: 20}, 0)

	buf, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}

	var got map[string]json.RawMessage
	if err := json.Unmarshal(buf, &got); err != nil {
		t.Fatal(err)
	}
	if string(got["content"]) != "[]" {
		t.Fatalf("content = %s, want []", got["content"])
	}
	if string(got["totalPages"]) != "0" {
		t.Fatalf("totalPages = %s, want 0", got["totalPages"])
	}
	if string(got["last"]) != "true" {
		t.Fatalf("last = %s, want true for an empty page", got["last"])
	}
}

func TestPageBoundaryFlags(t *testing.T) {
	tests := []struct {
		name                string
		page, size          int32
		total               int64
		items               int
		wantPages           int32
		wantFirst, wantLast bool
	}{
		{"single full page", 0, 20, 20, 20, 1, true, true},
		{"first of three", 0, 10, 25, 10, 3, true, false},
		{"middle of three", 1, 10, 25, 10, 3, false, false},
		{"last of three", 2, 10, 25, 5, 3, false, true},
		{"partial single page", 0, 20, 3, 3, 1, true, true},
		{"page past the end", 5, 10, 25, 0, 3, false, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			content := make([]int, tc.items)
			p := NewPage(content, PageRequest{Page: tc.page, Size: tc.size}, tc.total)

			if p.TotalPages != tc.wantPages {
				t.Errorf("totalPages = %d, want %d", p.TotalPages, tc.wantPages)
			}
			if p.First != tc.wantFirst {
				t.Errorf("first = %v, want %v", p.First, tc.wantFirst)
			}
			if p.Last != tc.wantLast {
				t.Errorf("last = %v, want %v", p.Last, tc.wantLast)
			}
			if p.NumberOfElements != int32(tc.items) {
				t.Errorf("numberOfElements = %d, want %d", p.NumberOfElements, tc.items)
			}
		})
	}
}

func TestParsePageRequest(t *testing.T) {
	tests := []struct {
		name     string
		query    string
		wantPage int32
		wantSize int32
		wantSort []SortOrder
		wantErr  bool
	}{
		{"defaults", "", 0, DefaultPageSize, nil, false},
		{"explicit", "page=2&size=50", 2, 50, nil, false},
		{"size clamped to max", "size=100000", 0, MaxPageSize, nil, false},
		{"sort asc default", "sort=title", 0, DefaultPageSize, []SortOrder{{Field: "title"}}, false},
		{"sort desc", "sort=title,desc", 0, DefaultPageSize, []SortOrder{{Field: "title", Descending: true}}, false},
		{"repeatable sort", "sort=series,asc&sort=title,desc", 0, DefaultPageSize,
			[]SortOrder{{Field: "series"}, {Field: "title", Descending: true}}, false},
		{"negative page", "page=-1", 0, 0, nil, true},
		{"zero size", "size=0", 0, 0, nil, true},
		{"bad direction", "sort=title,sideways", 0, 0, nil, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/api/v1/books?"+tc.query, nil)
			got, err := ParsePageRequest(r)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Page != tc.wantPage || got.Size != tc.wantSize {
				t.Fatalf("page=%d size=%d, want page=%d size=%d", got.Page, got.Size, tc.wantPage, tc.wantSize)
			}
			if len(got.Sort) != len(tc.wantSort) {
				t.Fatalf("sort = %+v, want %+v", got.Sort, tc.wantSort)
			}
			for i := range got.Sort {
				if got.Sort[i] != tc.wantSort[i] {
					t.Fatalf("sort[%d] = %+v, want %+v", i, got.Sort[i], tc.wantSort[i])
				}
			}
		})
	}
}

// The sort parameter is user input that reaches an ORDER BY clause. It must be
// whitelisted, never interpolated.
func TestOrderByRejectsUnknownField(t *testing.T) {
	allowed := map[string]string{"title": "bm.title", "added": "b.added_at"}

	req := PageRequest{Sort: []SortOrder{{Field: "title", Descending: true}, {Field: "added"}}}
	got, err := req.OrderBy(allowed, "b.id ASC")
	if err != nil {
		t.Fatal(err)
	}
	if want := "bm.title DESC, b.added_at ASC"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}

	injection := PageRequest{Sort: []SortOrder{{Field: "title; DROP TABLE books--"}}}
	if _, err := injection.OrderBy(allowed, "b.id ASC"); err == nil {
		t.Fatal("an unknown sort field must be rejected, not interpolated")
	}

	empty := PageRequest{}
	if got, _ := empty.OrderBy(allowed, "b.id ASC"); got != "b.id ASC" {
		t.Fatalf("empty sort should fall back, got %q", got)
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
