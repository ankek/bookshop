package api_test

import (
	"fmt"
	"hash/crc32"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// dlDisposition is Content-Disposition as the handler builds it today
// ("exactly as today", contracts/wire.md): the quoted/RFC 2231 form and the
// RFC 5987 form of the entry's base name.
func dlDisposition(name string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": name}) +
		"; filename*=UTF-8''" + url.PathEscape(name)
}

// TestArchiveDownloadHeaders (FR-022, A16, A30): declared Content-Length, the
// entry's base name in Content-Disposition (ASCII and RFC 5987), the MIME of
// the entry's format, the three-part ETag, Last-Modified of the zip, 304 on
// If-None-Match, If-Range, and the loose-file ETag unchanged. HEAD on OPDS
// (the only download route that serves it) is a header-only answer.
func TestArchiveDownloadHeaders(t *testing.T) {
	asciiBody := dlEPUB(t, "Ascii Name", 11, 64<<10)
	utfBody := dlEPUB(t, "Unicode Name", 12, 64<<10)
	l := newDlLayout().
		add("headers.zip", "shelf/inner dir/Plain Book.epub", archivetest.Store, asciiBody).
		add("headers-deflated.zip", "Дом/Книга №1.epub", archivetest.Deflate, utfBody)
	const looseName, looseBody = "Loose.pdf", "%PDF-1.4 the loose book"
	e := newDlEnv(t, l, map[string]string{looseName: looseBody})

	type tc struct {
		zip, entry, base string
		body             []byte
	}
	cases := []tc{
		{"headers.zip", "shelf/inner dir/Plain Book.epub", "Plain Book.epub", asciiBody},
		{"headers-deflated.zip", "Дом/Книга №1.epub", "Книга №1.epub", utfBody},
	}
	etagRE := func(fileID int64, zipMtimeNs int64) *regexp.Regexp {
		return regexp.MustCompile(fmt.Sprintf(`^"%d-%d-([0-9a-f]{1,8})"$`, fileID, zipMtimeNs))
	}

	for _, c := range cases {
		row := e.row(c.zip, c.entry)
		st, err := os.Stat(filepath.Join(e.root, c.zip))
		if err != nil {
			t.Fatal(err)
		}
		for _, rt := range dlRoutes {
			t.Run(c.base+"/"+rt.name, func(t *testing.T) {
				rec := e.req(http.MethodGet, rt.path(row), rt.opds, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %.120s", rec.Code, rec.Body)
				}
				h := rec.Header()
				if got := h.Get("Content-Length"); got != strconv.Itoa(len(c.body)) {
					t.Errorf("Content-Length = %q, want the declared uncompressed size %d", got, len(c.body))
				}
				if got, want := h.Get("Content-Disposition"), dlDisposition(c.base); got != want {
					t.Errorf("Content-Disposition = %q, want %q (the entry base name, not the zip or the path)", got, want)
				}
				if got := h.Get("Content-Type"); got != "application/epub+zip" {
					t.Errorf("Content-Type = %q, want application/epub+zip", got)
				}
				if h.Get("Accept-Ranges") != "bytes" {
					t.Errorf("Accept-Ranges = %q, want bytes", h.Get("Accept-Ranges"))
				}
				m := etagRE(row.FileID, st.ModTime().UnixNano()).FindStringSubmatch(h.Get("ETag"))
				if m == nil {
					t.Fatalf(`ETag = %q, want "<fileId>-<zipMtimeNs>-<crc32hex>" = "%d-%d-<hex>"`,
						h.Get("ETag"), row.FileID, st.ModTime().UnixNano())
				}
				if crc, err := strconv.ParseUint(m[1], 16, 32); err != nil || uint32(crc) != crc32.ChecksumIEEE(c.body) {
					t.Errorf("ETag crc part %q is not the entry's CRC-32 %08x", m[1], crc32.ChecksumIEEE(c.body))
				}
				lm, err := http.ParseTime(h.Get("Last-Modified"))
				if err != nil || !lm.Equal(st.ModTime().UTC().Truncate(time.Second)) {
					t.Errorf("Last-Modified = %q, want the zip mtime %s", h.Get("Last-Modified"), st.ModTime().UTC().Format(http.TimeFormat))
				}
				if string(rec.Body.Bytes()) != string(c.body) {
					t.Errorf("body differs from the entry (%d bytes, want %d)", rec.Body.Len(), len(c.body))
				}

				etag := h.Get("ETag")
				if got := e.req(http.MethodGet, rt.path(row), rt.opds, map[string]string{"If-None-Match": etag}); got.Code != http.StatusNotModified {
					t.Errorf("If-None-Match = %d, want 304", got.Code)
				}
				// If-Range with the current ETag honours the range; with a stale
				// one the full body comes back.
				got := e.req(http.MethodGet, rt.path(row), rt.opds, map[string]string{"Range": "bytes=2-9", "If-Range": etag})
				if got.Code != http.StatusPartialContent || got.Body.String() != string(c.body[2:10]) {
					t.Errorf("If-Range (current ETag) = %d %q, want 206 with bytes 2-9", got.Code, got.Body.Bytes())
				}
				got = e.req(http.MethodGet, rt.path(row), rt.opds, map[string]string{"Range": "bytes=2-9", "If-Range": `"stale-etag"`})
				if got.Code != http.StatusOK || got.Body.Len() != len(c.body) {
					t.Errorf("If-Range (stale ETag) = %d with %d bytes, want 200 with the full %d bytes", got.Code, got.Body.Len(), len(c.body))
				}
			})
		}
	}

	t.Run("loose-file-etag-unchanged", func(t *testing.T) {
		row := e.looseRow(looseName)
		st, err := os.Stat(filepath.Join(e.root, looseName))
		if err != nil {
			t.Fatal(err)
		}
		rec := e.req(http.MethodGet, dlFilePath(row), false, nil)
		if rec.Code != http.StatusOK || rec.Body.String() != looseBody {
			t.Fatalf("loose download = %d %q, want 200 with the file", rec.Code, rec.Body.Bytes())
		}
		if want := fmt.Sprintf(`"%d-%d"`, row.FileID, st.ModTime().UnixNano()); rec.Header().Get("ETag") != want {
			t.Errorf("loose ETag = %q, want %s (two parts, unchanged by archive support)", rec.Header().Get("ETag"), want)
		}
	})

	// A30: rewriting the zip (same entries, new mtime) invalidates the ETag once;
	// (size, CRC) still match, so the download succeeds and a conditional
	// request with the old ETag is a 200, not a 304.
	t.Run("zip-rewrite-changes-etag", func(t *testing.T) {
		c := cases[0]
		row := e.row(c.zip, c.entry)
		old := e.req(http.MethodGet, dlFilePath(row), false, nil).Header().Get("ETag")
		if old == "" {
			t.Fatal("no ETag before the rewrite")
		}
		path := filepath.Join(e.root, c.zip)
		later := time.Now().Add(3 * time.Hour)
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatal(err)
		}
		rec := e.req(http.MethodGet, dlFilePath(row), false, map[string]string{"If-None-Match": old})
		if rec.Code != http.StatusOK {
			t.Fatalf("old ETag after a zip mtime change = %d, want 200 (A30)", rec.Code)
		}
		if string(rec.Body.Bytes()) != string(c.body) {
			t.Errorf("entry bytes after a zip touch differ (%d bytes, want %d)", rec.Body.Len(), len(c.body))
		}
		if rec.Header().Get("ETag") == old || rec.Header().Get("ETag") == "" {
			t.Errorf("ETag = %q after the zip mtime changed, want a new value (was %q)", rec.Header().Get("ETag"), old)
		}
	})
}
