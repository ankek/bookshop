package api_test

// T029 (red until T030): a COMIC zip (image-only) is ONE loose CBX book, so it
// downloads through the loose path and can be deleted with deleteFiles=true
// (FR-010, FR-013; A13). Each test is its own top-level test with ONE server;
// fixtures are synthetic (archivetest.Build, tiny real JPEG pages).

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

const comicZipName = "Zine.zip"

// comicJPEG is a tiny decodable JPEG.
func comicJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			img.Set(x, y, color.RGBA{R: uint8(x * 30), G: uint8(y * 30), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// comicServer writes a three-page comic zip with a fixed mtime, scans a
// scanArchives library and returns the server, the zip bytes and the ids of
// the loose CBX row (failing clearly when the scan did not produce it).
func comicServer(t *testing.T) (s *server, zipBytes []byte, row archiveEntryRow) {
	t.Helper()
	s = newServer(t).asAdmin()
	page := comicJPEG(t)
	zips := writeArchiveZips(t, s.root, map[string][]archivetest.Spec{
		comicZipName: {
			{Name: "page01.jpg", Body: page, Method: archivetest.Store, Flags: archivetest.FlagUTF8},
			{Name: "page02.jpg", Body: page, Method: archivetest.Store, Flags: archivetest.FlagUTF8},
			{Name: "page03.jpg", Body: page, Method: archivetest.Store, Flags: archivetest.FlagUTF8},
			{Name: "ComicInfo.xml", Body: []byte("<ComicInfo><Title>Galactus Zine</Title></ComicInfo>"), Flags: archivetest.FlagUTF8},
		},
	})
	zipBytes = zips[comicZipName]
	mt := time.Date(2022, 5, 6, 7, 8, 9, 123456789, time.UTC)
	if err := os.Chtimes(filepath.Join(s.root, comicZipName), mt, mt); err != nil {
		t.Fatal(err)
	}

	lib := s.createArchiveLibrary("Comic Zips")
	if task := s.scan(lib); task["status"] != "COMPLETED" {
		t.Fatalf("scan ended %v, want COMPLETED: %v", task["status"], task)
	}
	var archiveEntry *string
	err := s.pool.QueryRow(context.Background(),
		`SELECT book_id, id, archive_entry FROM book_files WHERE file_name = $1`, comicZipName).
		Scan(&row.BookID, &row.FileID, &archiveEntry)
	if err != nil {
		t.Fatalf("the scan indexed no book for the image-only zip %s (want one loose CBX row): %v", comicZipName, err)
	}
	if archiveEntry != nil {
		t.Fatalf("the comic zip's row has archive_entry %q, want NULL (loose CBX)", *archiveEntry)
	}
	return s, zipBytes, row
}

// TestArchiveComicDownload: the COMIC zip downloads as-is through the loose
// path, with the CBX MIME type and the LOOSE two-part ETag, never the entry
// form "<fileId>-<mtimeNs>-<crc32hex>".
func TestArchiveComicDownload(t *testing.T) {
	s, zipBytes, row := comicServer(t)
	st, err := os.Stat(filepath.Join(s.root, comicZipName))
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		fmt.Sprintf("/api/v1/books/%d/download", row.BookID),
		fmt.Sprintf("/api/v1/books/%d/files/%d/download", row.BookID, row.FileID),
	} {
		rec := s.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200: %.120s", path, rec.Code, rec.Body)
			continue
		}
		if !bytes.Equal(rec.Body.Bytes(), zipBytes) {
			t.Errorf("GET %s body (%d bytes) differs from the zip (%d bytes): a comic zip downloads as-is",
				path, rec.Body.Len(), len(zipBytes))
		}
		if got := rec.Header().Get("Content-Type"); got != "application/vnd.comicbook+zip" {
			t.Errorf("GET %s Content-Type = %q, want application/vnd.comicbook+zip (CBX)", path, got)
		}
		wantETag := fmt.Sprintf(`"%d-%d"`, row.FileID, st.ModTime().UnixNano())
		if got := rec.Header().Get("ETag"); got != wantETag {
			t.Errorf("GET %s ETag = %q, want the loose form %s (no CRC part)", path, got, wantETag)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, comicZipName) {
			t.Errorf("GET %s Content-Disposition = %q, want the zip's name %s", path, cd, comicZipName)
		}
	}

	rec := s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d/files/%d/download", row.BookID, row.FileID), nil)
	if etag := rec.Header().Get("ETag"); etag != "" {
		creq := httptest.NewRequest(http.MethodGet,
			fmt.Sprintf("/api/v1/books/%d/files/%d/download", row.BookID, row.FileID), nil)
		creq.Header.Set("Authorization", "Bearer "+s.token)
		creq.Header.Set("If-None-Match", etag)
		cond := httptest.NewRecorder()
		s.handler.ServeHTTP(cond, creq)
		if cond.Code != http.StatusNotModified {
			t.Errorf("If-None-Match %s = %d, want 304", etag, cond.Code)
		}
	}
}

// TestDeleteArchiveComicAllowed (A13): the zip IS the comic book's file, so
// deleteFiles=true removes it (204) although it lives under scanArchives.
func TestDeleteArchiveComicAllowed(t *testing.T) {
	s, _, row := comicServer(t)

	rec := s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", row.BookID), nil)
	if rec.Code != http.StatusNoContent {
		t.Errorf("DELETE ?deleteFiles=true on a COMIC zip book = %d, want 204: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(s.root, comicZipName)); !os.IsNotExist(err) {
		t.Errorf("the comic zip is still on disk after deleteFiles=true (err=%v), want it removed (A13)", err)
	}
	if n := s.bookFileRows(row.BookID); n != 0 {
		t.Errorf("book_files rows of the deleted comic = %d, want 0", n)
	}
	s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", row.BookID), nil), http.StatusNotFound)
}
