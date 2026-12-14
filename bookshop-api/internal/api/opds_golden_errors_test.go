package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Goldens for the OpenSearch description, an entry seen by a user who may not
// download, and the plain-text refusals of the error contract (SC-003, FR-012,
// FR-015, FR-025, NFR-05). Each file pins the status line, the contract headers
// and the body, so a changed challenge, Retry-After or Allow shows up in a diff.

// goldenAddr is the client address of the rate-limit scenario; no other request
// of the fixture comes from it, so its buckets start full.
const goldenAddr = "198.51.100.9:4000"

func TestOPDSGoldenDocuments(t *testing.T) {
	f := newIsoFixture(t)

	t.Run("opds-opensearch", func(t *testing.T) {
		rec := f.get("uone", opdsPath+"/search.xml")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /search.xml = %d %q, want 200", rec.Code, rec.Body)
		}
		assertGoldenRaw(t, "opds-opensearch", "xml", rec.Code, rec.Body.Bytes(), rec.Header())
	})

	// The same entry the other goldens show with its acquisition link, here for
	// a reader without CAN_DOWNLOAD: metadata and cover, no file.
	t.Run("opds-entry-no-download", func(t *testing.T) {
		rec := f.get("nodl", opdsPath+"/search?q=dune")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /search?q=dune = %d %q, want 200", rec.Code, rec.Body)
		}
		body := coverVersion.ReplaceAll(rec.Body.Bytes(), []byte("?v=<cover-version>"))
		assertGoldenRaw(t, "opds-entry-no-download", "xml", rec.Code, body, rec.Header())
	})
}

func TestOPDSGoldenErrors(t *testing.T) {
	f := newIsoFixture(t)

	pin := func(name string, rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Errorf("%s: status = %d %q, want %d", name, rec.Code, rec.Body, status)
			return
		}
		assertGoldenRaw(t, name, "txt", rec.Code, rec.Body.Bytes(), rec.Header())
	}

	t.Run("opds-401", func(t *testing.T) {
		pin("opds-401", f.routerReq(http.MethodGet, opdsPath, ""), http.StatusUnauthorized)
	})

	// Authentication never answers 403 (every account may browse, spec 007);
	// a download without CAN_DOWNLOAD is the remaining plain-text 403.
	t.Run("opds-403", func(t *testing.T) {
		pin("opds-403", f.get("nodl", fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath,
			f.books[isoDune], f.files[isoDune])), http.StatusForbidden)
	})

	t.Run("opds-404", func(t *testing.T) {
		pin("opds-404", f.get("uone", opdsPath+"/nope"), http.StatusNotFound)
	})

	t.Run("opds-405", func(t *testing.T) {
		pin("opds-405", f.routerReq(http.MethodPost, opdsPath, basic("uone", f.secrets["uone"])),
			http.StatusMethodNotAllowed)
	})

	// Ten wrong passwords spend the address bucket; the next request, even
	// with the right password, is refused with Retry-After.
	t.Run("opds-429", func(t *testing.T) {
		send := func(secret string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, opdsPath, nil)
			req.RemoteAddr = goldenAddr
			req.Header.Set("Authorization", basic("uone", secret))
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			return rec
		}
		for i := range 10 {
			if rec := send("WRONG"); rec.Code != http.StatusUnauthorized {
				t.Fatalf("failure %d = %d %q, want 401", i+1, rec.Code, rec.Body)
			}
		}
		pin("opds-429", send(f.secrets["uone"]), http.StatusTooManyRequests)
	})
}
