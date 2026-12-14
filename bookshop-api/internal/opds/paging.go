package opds

import (
	"net/url"
	"strconv"
)

// NewPaging computes the OpenSearch counters for a 0-based page of total results.
func NewPaging(page, total int) *Paging {
	if page < 0 {
		page = 0
	}
	return &Paging{TotalResults: total, ItemsPerPage: PageSize, StartIndex: page*PageSize + 1}
}

// Links returns the first, previous, next and last links that apply to the page.
func (p *Paging) Links(path string, query url.Values) []Link {
	if p == nil {
		return nil
	}
	page := (p.StartIndex - 1) / PageSize
	last := 0
	if p.TotalResults > 0 {
		last = (p.TotalResults - 1) / PageSize
	}
	href := func(n int) string {
		q := make(url.Values, len(query)+1)
		for k, v := range query {
			q[k] = append([]string(nil), v...)
		}
		q.Set("page", strconv.Itoa(n))
		return path + "?" + q.Encode()
	}
	var links []Link
	add := func(rel string, n int) {
		links = append(links, Link{Rel: rel, Href: href(n), Type: acquisitionType})
	}
	if page > 0 {
		add("first", 0)
		add("previous", min(page-1, last))
	}
	if page < last {
		add("next", page+1)
		add("last", last)
	}
	return links
}
