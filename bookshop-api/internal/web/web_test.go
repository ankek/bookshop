package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// client is a stand-in for a real Angular build: an entry document plus one
// hashed asset.
func client() fs.FS {
	return fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><app-root></app-root>")},
		"main-A1B2C3D4.js": {Data: []byte("console.log(1)")},
		"favicon.ico":      {Data: []byte("icon")},
	}
}

func TestNoClientEmbedded(t *testing.T) {
	// Without an entry document there is nothing to serve, and the caller must
	// be told so it can leave unmatched paths as API 404s rather than
	// answering HTML to a browser that would have nothing to run.
	if _, ok := handlerFor(fstest.MapFS{}); ok {
		t.Fatal("handlerFor reported a client where none exists")
	}
	if _, ok := handlerFor(fstest.MapFS{"index.html": {Data: nil}}); ok {
		t.Fatal("an empty index.html is not a client")
	}
}

func TestDeepLinkServesEntryDocument(t *testing.T) {
	h, ok := handlerFor(client())
	if !ok {
		t.Fatal("handlerFor reported no client")
	}

	// A client-side route is not a file: the entry document must come back so
	// the router can resolve it, uncached so an upgrade is picked up.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/books/42", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if body := rec.Body.String(); body != "<!doctype html><app-root></app-root>" {
		t.Errorf("body = %q", body)
	}
}

func TestHashedAssetIsCachedForever(t *testing.T) {
	h, _ := handlerFor(client())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/main-A1B2C3D4.js", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control = %q", got)
	}
}

func TestUnhashedAssetIsNotCachedForever(t *testing.T) {
	h, _ := handlerFor(client())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))

	if got := rec.Header().Get("Cache-Control"); got == "public, max-age=31536000, immutable" {
		t.Error("an unhashed asset must not be pinned for a year")
	}
}

func TestNonReadMethodIsRefused(t *testing.T) {
	h, _ := handlerFor(client())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/books", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
}

func TestHashed(t *testing.T) {
	cases := map[string]bool{
		"main-A1B2C3D4.js":    true,
		"styles-DEADBEEF.css": true,
		"main.js":             false,
		"favicon.ico":         false,
		"chunk-.js":           false,
		"a-b.js":              false,
	}

	for name, want := range cases {
		if got := hashed(name); got != want {
			t.Errorf("hashed(%q) = %v, want %v", name, got, want)
		}
	}
}
