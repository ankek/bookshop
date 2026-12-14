// Package web serves the compiled Angular client from the binary.
//
// The client is embedded rather than read from disk so the deployment stays
// one container plus one database with nothing to mount (input.md §4,
// PACKAGING). A build that has not run the client stage embeds only the
// placeholder document, and Handler reports that so the caller can decide
// whether to serve a fallback at all.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// dist is the client build output. The directory is committed empty (it holds
// only a .gitkeep, which the all: prefix embeds) so `go build` works without
// the client stage; the Docker build fills it before compiling.
//
//go:embed all:dist
var dist embed.FS

// Handler serves the client: hashed assets with a long cache lifetime, and
// every unmatched path with index.html so the router owns client-side routes.
//
// It reports false when no client has been built into this binary, so the
// server can leave unmatched paths as 404s instead of answering HTML.
func Handler() (http.Handler, bool) {
	root, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil, false
	}
	return handlerFor(root)
}

// handlerFor is Handler over an arbitrary filesystem, so the behaviour can be
// tested without depending on whether this particular build embedded a client.
func handlerFor(root fs.FS) (http.Handler, bool) {
	index, err := fs.ReadFile(root, "index.html")
	if err != nil || len(index) == 0 {
		return nil, false
	}

	files := http.FileServer(http.FS(root))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			serveIndex(w, r, index)
			return
		}

		file, err := root.Open(name)
		if err != nil {
			// Not a file: a deep link such as /books/42, which the client
			// resolves itself once the document loads.
			serveIndex(w, r, index)
			return
		}
		_ = file.Close()

		// Every emitted asset carries a content hash in its name, so a stale
		// copy is impossible and a year is safe. index.html is the exception
		// and is handled above.
		if hashed(name) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	}), true
}

func serveIndex(w http.ResponseWriter, r *http.Request, index []byte) {
	// The entry document names the hashed bundles, so caching it would pin the
	// client to a version that no longer exists after an upgrade.
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(index)
}

// hashed reports whether a filename carries a content hash, which is what
// makes an immutable cache lifetime safe.
func hashed(name string) bool {
	base := path.Base(name)
	ext := path.Ext(base)
	if ext != ".js" && ext != ".css" {
		return false
	}
	stem := strings.TrimSuffix(base, ext)
	idx := strings.LastIndex(stem, "-")
	if idx < 0 || idx == len(stem)-1 {
		return false
	}
	for _, c := range stem[idx+1:] {
		isHex := (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		if !isHex {
			return false
		}
	}
	return len(stem)-idx-1 >= 8
}
