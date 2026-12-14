package opds

import (
	"net/url"
	"testing"
)

func TestPageSizeIsFifty(t *testing.T) {
	if PageSize != 50 {
		t.Errorf("PageSize = %d, want 50", PageSize)
	}
}

func TestNewPagingMath(t *testing.T) {
	tests := []struct {
		name        string
		page, total int
		wantStart   int
	}{
		{"empty catalog", 0, 0, 1},
		{"one item", 0, 1, 1},
		{"exactly one page", 0, 50, 1},
		{"first of three", 0, 120, 1},
		{"middle of three", 1, 120, 51},
		{"last of three", 2, 120, 101},
		{"past the end", 9, 120, 451},
		{"past the end of empty catalog", 4, 0, 201},
		{"negative page is page zero", -3, 120, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewPaging(tt.page, tt.total)
			if p == nil {
				t.Fatal("NewPaging returned nil")
			}
			if p.TotalResults != tt.total {
				t.Errorf("TotalResults = %d, want %d", p.TotalResults, tt.total)
			}
			if p.ItemsPerPage != 50 {
				t.Errorf("ItemsPerPage = %d, want 50", p.ItemsPerPage)
			}
			if p.StartIndex != tt.wantStart {
				t.Errorf("StartIndex = %d, want %d", p.StartIndex, tt.wantStart)
			}
		})
	}
}

func linksByRel(links []Link) map[string]Link {
	m := make(map[string]Link, len(links))
	for _, l := range links {
		m[l.Rel] = l
	}
	return m
}

func TestPagingLinks(t *testing.T) {
	const path = "/api/v1/opds/books"
	tests := []struct {
		name        string
		page, total int
		want        map[string]string
	}{
		{"empty catalog has no links", 0, 0, map[string]string{}},
		{"single page has no links", 0, 50, map[string]string{}},
		{"first page has next and last", 0, 120, map[string]string{
			"next": path + "?page=1", "last": path + "?page=2",
		}},
		{"middle page has all four", 1, 120, map[string]string{
			"first": path + "?page=0", "previous": path + "?page=0",
			"next": path + "?page=2", "last": path + "?page=2",
		}},
		{"last page has first and previous", 2, 120, map[string]string{
			"first": path + "?page=0", "previous": path + "?page=1",
		}},
		{"51 items make two pages", 0, 51, map[string]string{
			"next": path + "?page=1", "last": path + "?page=1",
		}},
		{"second of two pages", 1, 51, map[string]string{
			"first": path + "?page=0", "previous": path + "?page=0",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := linksByRel(NewPaging(tt.page, tt.total).Links(path, nil))
			if len(got) != len(tt.want) {
				t.Errorf("rels = %v, want %v", got, tt.want)
			}
			for rel, href := range tt.want {
				l, ok := got[rel]
				if !ok {
					t.Errorf("missing rel %q", rel)
					continue
				}
				if l.Href != href {
					t.Errorf("%s href = %q, want %q", rel, l.Href, href)
				}
				if l.Type != acqType {
					t.Errorf("%s type = %q, want %q", rel, l.Type, acqType)
				}
			}
		})
	}
}

func TestPagingLinksPastTheEnd(t *testing.T) {
	got := linksByRel(NewPaging(9, 120).Links("/api/v1/opds/books", nil))
	if _, ok := got["next"]; ok {
		t.Error("past the end must not link next")
	}
	if l, ok := got["first"]; !ok || l.Href != "/api/v1/opds/books?page=0" {
		t.Errorf("first = %+v, want page=0", l)
	}
	empty := linksByRel(NewPaging(3, 0).Links("/api/v1/opds/books", nil))
	if _, ok := empty["next"]; ok {
		t.Error("empty catalog must not link next")
	}
	if _, ok := empty["last"]; ok {
		t.Error("empty catalog must not link last")
	}
}

func TestPagingLinksKeepQuery(t *testing.T) {
	q := url.Values{"q": {"go lang"}}
	got := linksByRel(NewPaging(1, 120).Links("/api/v1/opds/search", q))
	if l := got["next"]; l.Href != "/api/v1/opds/search?page=2&q=go+lang" {
		t.Errorf("next href = %q", l.Href)
	}
	if l := got["first"]; l.Href != "/api/v1/opds/search?page=0&q=go+lang" {
		t.Errorf("first href = %q", l.Href)
	}
	if q.Get("page") != "" {
		t.Error("Links must not mutate the caller's query")
	}
}

func TestPagingLinksNilPagingYieldsNoLinks(t *testing.T) {
	var p *Paging
	if got := p.Links("/api/v1/opds/books", nil); len(got) != 0 {
		t.Errorf("nil Paging produced links: %+v", got)
	}
}
