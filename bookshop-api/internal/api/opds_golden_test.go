package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// XML goldens for the OPDS feeds (SC-003, NFR-05). Every feed is rendered
// through the real router with HTTP Basic and pinned with assertGoldenRaw:
// status, content type and body, with the run-dependent timestamps replaced.
// Ids in the bodies are stable because every test database restarts its
// identities.
//
// Each fixture owns a server of its own (A77: two River clients on one queue
// steal each other's scan job), so the goldens are spread over separate
// top-level tests.

const (
	goldenPagedBooks = 51
	goldenSoloTitle  = "Solo Tale"
	goldenPagedLib   = "Paged Library"
	goldenSoloLib    = "Solo Library"
)

// coverVersion is the ?v= cache buster of an image link: the cover's update
// time in Unix seconds, which moves with every run. The route ignores it, so
// the golden pins that the parameter is present, not its value.
var coverVersion = regexp.MustCompile(`\?v=\d+`)

// goldenFeed requests path as user and pins the response as <name>.xml.
func (f *isoFixture) goldenFeed(t *testing.T, name, user, path string) {
	t.Helper()
	rec := f.get(user, path)
	if rec.Code != http.StatusOK {
		t.Errorf("%s: GET %s = %d %q, want 200", name, path, rec.Code, rec.Body)
		return
	}
	body := coverVersion.ReplaceAll(rec.Body.Bytes(), []byte("?v=<cover-version>"))
	assertGoldenRaw(t, name, "xml", rec.Code, body, rec.Header())
}

// The navigation, grouping, filter and search feeds, seen by the reader of
// library one (three books, two authors, one series, one format).
func TestOPDSGolden(t *testing.T) {
	f := newIsoFixture(t)

	// One book is being read, so opds-status-reading has an entry.
	c := f.bearer("uone")
	c.expect(c.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/read-status", f.books[isoDune]),
		map[string]any{"status": "READING"}), http.StatusOK)

	feeds := []struct{ name, path string }{
		{"opds-root", opdsPath},
		{"opds-recent", opdsPath + "/recent"},
		{"opds-authors", opdsPath + "/authors"},
		{"opds-author-books", fmt.Sprintf("%s/authors/%d", opdsPath, f.authors[isoHerbert])},
		{"opds-series", opdsPath + "/series"},
		{"opds-series-books", opdsPath + "/series/" + url.PathEscape(isoSeriesOne)},
		{"opds-libraries", opdsPath + "/libraries"},
		{"opds-library-books", fmt.Sprintf("%s/libraries/%d", opdsPath, f.lib1)},
		{"opds-formats", opdsPath + "/formats"},
		{"opds-format-books", opdsPath + "/formats/epub"},
		{"opds-status", opdsPath + "/status"},
		{"opds-status-reading", opdsPath + "/status/READING"},
		{"opds-search", opdsPath + "/search?q=dune"},
		{"opds-search-empty", opdsPath + "/search?q=nothing-matches-this"},
	}
	for _, feed := range feeds {
		t.Run(feed.name, func(t *testing.T) {
			f.goldenFeed(t, feed.name, "uone", feed.path)
		})
	}
}

// The paged, empty and random feeds need a catalog of a particular size: 51
// books for two pages, a reader with no library for the empty feed, and a
// library of exactly one book for the random feed.
func TestOPDSGoldenPaging(t *testing.T) {
	s := newOPDSServer(t)
	f := &isoFixture{
		opdsServer: s,
		users:      map[string]int64{},
		secrets:    map[string]string{},
		books:      map[string]int64{},
		files:      map[string]int64{},
		authors:    map[string]int64{},
	}

	cover := pngBytes(t)
	for i := 1; i <= goldenPagedBooks; i++ {
		writeIsoEPUB(t, s.root, fmt.Sprintf("paged/book-%02d.epub", i),
			fmt.Sprintf("Paged Book %02d", i), "Paged Author", "", 0, cover)
	}
	writeIsoEPUB(t, s.root, "solo/solo.epub", goldenSoloTitle, "Solo Author", "", 0, cover)

	paged := f.createLibraryAt(goldenPagedLib, "paged", "EPUB")
	solo := f.createLibraryAt(goldenSoloLib, "solo", "EPUB")
	s.scan(paged)
	s.scan(solo)

	f.addReader("pager", true, paged)
	f.addReader("solo", true, solo)
	f.addReader("empty", true)

	t.Run("opds-books-page0", func(t *testing.T) {
		f.goldenFeed(t, "opds-books-page0", "pager", opdsPath+"/books")
	})
	t.Run("opds-books-page1", func(t *testing.T) {
		f.goldenFeed(t, "opds-books-page1", "pager", opdsPath+"/books?page=1")
	})
	t.Run("opds-books-empty", func(t *testing.T) {
		f.goldenFeed(t, "opds-books-empty", "empty", opdsPath+"/books")
	})
	t.Run("opds-random", func(t *testing.T) {
		f.goldenFeed(t, "opds-random", "solo", opdsPath+"/random")
	})
}

// A feed carries a weak ETag and a revalidation with it is a 304 with no body
// (FR-026); the same request twice yields the same bytes, <updated> included
// (NFR-05).
func TestOPDSETag(t *testing.T) {
	f := newIsoFixture(t)
	feeds := []string{
		opdsPath,
		opdsPath + "/recent",
		opdsPath + "/books",
		opdsPath + "/authors",
		opdsPath + "/series",
		opdsPath + "/formats/epub",
		opdsPath + "/search?q=dune",
	}

	t.Run("two identical requests give identical bodies", func(t *testing.T) {
		for _, path := range feeds {
			first, second := f.get("uone", path), f.get("uone", path)
			if first.Code != http.StatusOK || second.Code != http.StatusOK {
				t.Errorf("GET %s = %d / %d, want 200", path, first.Code, second.Code)
				continue
			}
			if first.Body.String() != second.Body.String() {
				t.Errorf("GET %s differs between two identical requests:\n%s\n---\n%s", path, first.Body, second.Body)
			}
			if a, b := first.Header().Get("ETag"), second.Header().Get("ETag"); a != b {
				t.Errorf("GET %s ETag = %q then %q, want the same", path, a, b)
			}
		}
	})

	t.Run("feed carries a weak ETag and a private no-cache policy", func(t *testing.T) {
		rec := f.get("uone", opdsPath)
		etag := rec.Header().Get("ETag")
		if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) {
			t.Errorf("ETag = %q, want a weak validator", etag)
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, no-cache" {
			t.Errorf("Cache-Control = %q, want private, no-cache", got)
		}
	})

	revalidate := func(path, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "192.0.2.77:4000"
		req.Header.Set("Authorization", basic("uone", f.secrets["uone"]))
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	t.Run("matching If-None-Match is a 304 with no body", func(t *testing.T) {
		for _, path := range feeds {
			etag := f.get("uone", path).Header().Get("ETag")
			if etag == "" {
				t.Errorf("GET %s carries no ETag", path)
				continue
			}
			for name, header := range map[string]string{
				"exact":       etag,
				"list":        `W/"other", ` + etag,
				"strong form": strings.TrimPrefix(etag, "W/"),
				"wildcard":    "*",
			} {
				rec := revalidate(path, header)
				if rec.Code != http.StatusNotModified {
					t.Errorf("GET %s If-None-Match (%s) = %d, want 304", path, name, rec.Code)
				}
				if rec.Body.Len() != 0 {
					t.Errorf("GET %s If-None-Match (%s) 304 has a body of %d bytes", path, name, rec.Body.Len())
				}
				if got := rec.Header().Get("ETag"); got != etag {
					t.Errorf("GET %s If-None-Match (%s) 304 ETag = %q, want %q", path, name, got, etag)
				}
			}
		}
	})

	t.Run("other validator is a full 200", func(t *testing.T) {
		rec := revalidate(opdsPath, `W/"0000"`)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("GET with a stale validator = %d with %d bytes, want 200 with the feed", rec.Code, rec.Body.Len())
		}
	})

	t.Run("changed content changes the validator", func(t *testing.T) {
		before := f.get("uone", opdsPath+"/status/READING").Header().Get("ETag")
		c := f.bearer("uone")
		c.expect(c.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/read-status", f.books[isoDune]),
			map[string]any{"status": "READING"}), http.StatusOK)
		after := f.get("uone", opdsPath+"/status/READING")
		if after.Header().Get("ETag") == before {
			t.Errorf("ETag stayed %q after the feed gained an entry", before)
		}
		if stale := revalidate(opdsPath+"/status/READING", before); stale.Code != http.StatusOK {
			t.Errorf("revalidating with the old ETag = %d, want 200", stale.Code)
		}
	})
}
