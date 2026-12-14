package api_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// TestArchiveDownloadPermissions (FR-049): archive entries obey the same
// gates as loose files. REST: CAN_DOWNLOAD (403 without), library grant (404
// outside). OPDS (any member, own login): CAN_DOWNLOAD (403 without),
// library grant (404 outside).
func TestArchiveDownloadPermissions(t *testing.T) {
	body := dlEPUB(t, "Gated", 51, 32<<10)
	l := newDlLayout().add("gated.zip", "gated.epub", archivetest.Deflate, body)
	e := newDlEnv(t, l, nil)
	row := e.row("gated.zip", "gated.epub")

	e.addMember("allowed", map[string]bool{"CAN_DOWNLOAD": true}, e.lib)
	e.addMember("nodownload", map[string]bool{}, e.lib)
	e.addMember("outsider", map[string]bool{"CAN_DOWNLOAD": true})

	rest := func(user, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+e.tokenFor(user))
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)
		return rec
	}
	opds := func(user string) *httptest.ResponseRecorder {
		e.next++
		req := httptest.NewRequest(http.MethodGet, dlOPDSPath(row), nil)
		req.RemoteAddr = "192.0.2." + itoa(int64(1+e.next%250)) + ":4000"
		req.Header.Set("Authorization", login(user))
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)
		return rec
	}

	for _, path := range []string{dlPrimaryPath(row), dlFilePath(row)} {
		t.Run("rest/"+path, func(t *testing.T) {
			if rec := rest("allowed", path); rec.Code != http.StatusOK || rec.Body.String() != string(body) {
				t.Errorf("a member with CAN_DOWNLOAD and the library = %d (%d bytes), want 200 with the entry", rec.Code, rec.Body.Len())
			}
			if rec := rest("nodownload", path); rec.Code != http.StatusForbidden {
				t.Errorf("without CAN_DOWNLOAD = %d, want 403", rec.Code)
			}
			if rec := rest("outsider", path); rec.Code != http.StatusNotFound {
				t.Errorf("outside the library = %d, want 404", rec.Code)
			}
		})
	}
	t.Run("opds", func(t *testing.T) {
		if rec := opds("allowed"); rec.Code != http.StatusOK || rec.Body.String() != string(body) {
			t.Errorf("OPDS member with CAN_DOWNLOAD and the library = %d (%d bytes), want 200 with the entry", rec.Code, rec.Body.Len())
		}
		if rec := opds("nodownload"); rec.Code != http.StatusForbidden {
			t.Errorf("OPDS without CAN_DOWNLOAD = %d, want 403", rec.Code)
		}
		if rec := opds("outsider"); rec.Code != http.StatusNotFound {
			t.Errorf("OPDS outside the library = %d, want 404", rec.Code)
		}
	})
}

// TestNoWholeZipEndpoint (FR-026): nothing in the router serves a zip. The
// route table names no zip or archive path, a battery of plausible URLs never
// answers with a zip's bytes, and the download routes of an archive entry
// serve the entry, not the container.
func TestNoWholeZipEndpoint(t *testing.T) {
	entry := dlEPUB(t, "Inside", 61, 32<<10)
	l := newDlLayout().add("whole.zip", "inside.epub", archivetest.Store, entry)
	e := newDlEnv(t, l, nil)
	row := e.row("whole.zip", "inside.epub")
	zipBytes := e.zips["whole.zip"]

	t.Run("route-table", func(t *testing.T) {
		routes, ok := e.handler.(chi.Routes)
		if !ok {
			t.Fatalf("router is %T, not a chi.Routes: cannot walk the route table", e.handler)
		}
		re := regexp.MustCompile(`(?i)zip|archive`)
		n := 0
		_ = chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			n++
			if re.MatchString(route) {
				t.Errorf("%s %s: a route names a zip or an archive; no route may serve a container", method, route)
			}
			return nil
		})
		if n == 0 {
			t.Error("the route walk found no routes")
		}
	})

	t.Run("probe-urls", func(t *testing.T) {
		id := itoa(row.BookID)
		for _, p := range []string{
			"/api/v1/archives", "/api/v1/archives/1", "/api/v1/archives/1/download",
			"/api/v1/libraries/" + itoa(e.lib) + "/archives", "/api/v1/libraries/" + itoa(e.lib) + "/archives/whole.zip",
			"/api/v1/libraries/" + itoa(e.lib) + "/download", "/api/v1/books/" + id + "/archive",
			"/api/v1/books/" + id + "/archive/download", "/api/v1/books/" + id + "/zip",
			"/api/v1/books/" + id + "/download.zip", "/api/v1/files/whole.zip", "/api/v1/media/whole.zip",
			"/api/v1/library/whole.zip", "/api/v1/download/whole.zip", "/whole.zip", "/library/whole.zip",
			"/opds/archives", "/opds/books/" + id + "/archive", "/opds/books/" + id + "/zip",
		} {
			rec := e.req(http.MethodGet, p, strings.HasPrefix(p, "/opds"), nil)
			if rec.Code == http.StatusOK && bytes.Equal(rec.Body.Bytes(), zipBytes) {
				t.Errorf("GET %s answered 200 with zip bytes (%d bytes)", p, rec.Body.Len())
			}
		}
	})

	t.Run("entry-download-is-not-the-container", func(t *testing.T) {
		for _, rt := range dlRoutes {
			rec := e.req(http.MethodGet, rt.path(row), rt.opds, nil)
			if rec.Code != http.StatusOK {
				t.Errorf("%s = %d, want 200", rt.name, rec.Code)
				continue
			}
			if rec.Body.String() == string(zipBytes) {
				t.Errorf("%s served the whole zip (%d bytes) instead of the entry (%d bytes)", rt.name, rec.Body.Len(), len(entry))
			}
			if rec.Body.String() != string(entry) {
				t.Errorf("%s body (%d bytes) is not the entry (%d bytes)", rt.name, rec.Body.Len(), len(entry))
			}
		}
	})
}
