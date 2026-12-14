package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// TestArchiveDownloadGone (FR-023, A17, A20): after the scan, a zip that was
// removed, an entry that was removed, an entry whose (size, CRC32) changed and
// a zip that is no longer readable all answer 404 FILE_NOT_FOUND on REST and
// the OPDS 404 (text/plain), never the zip's bytes and never a 5xx.
func TestArchiveDownloadGone(t *testing.T) {
	keep := dlEPUB(t, "Keeper", 41, 32<<10)
	victim := dlEPUB(t, "Victim", 42, 32<<10)
	changedOld := dlEPUB(t, "Changed Old", 43, 32<<10)
	changedNew := dlEPUB(t, "Changed New Longer", 44, 48<<10)
	l := newDlLayout().
		add("removed.zip", "victim.epub", archivetest.Deflate, victim).
		add("entry-gone.zip", "victim.epub", archivetest.Store, victim).
		add("entry-gone.zip", "keeper.epub", archivetest.Store, keep).
		add("changed.zip", "victim.epub", archivetest.Deflate, changedOld).
		add("unreadable.zip", "victim.epub", archivetest.Store, victim)
	e := newDlEnv(t, l, nil)

	rows := map[string]archiveEntryRow{}
	for _, z := range []string{"removed.zip", "entry-gone.zip", "changed.zip", "unreadable.zip"} {
		rows[z] = e.row(z, "victim.epub")
	}
	// Every case downloads before the disk changes.
	for z, row := range rows {
		if rec := e.req(http.MethodGet, dlFilePath(row), false, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s before the change = %d, want 200", z, rec.Code)
		}
	}

	rewrite := func(zipRel string, entries ...archivetest.Spec) {
		if err := os.WriteFile(filepath.Join(e.root, zipRel), archivetest.Build(entries...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(e.root, "removed.zip")); err != nil {
		t.Fatal(err)
	}
	rewrite("entry-gone.zip", archivetest.Spec{Name: "keeper.epub", Body: keep, Method: archivetest.Store})
	rewrite("changed.zip", archivetest.Spec{Name: "victim.epub", Body: changedNew, Method: archivetest.Deflate})
	if err := os.WriteFile(filepath.Join(e.root, "unreadable.zip"), []byte("this is no longer a zip file"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, z := range []string{"removed.zip", "entry-gone.zip", "changed.zip", "unreadable.zip"} {
		row := rows[z]
		for _, rt := range dlRoutes {
			t.Run(z+"/"+rt.name, func(t *testing.T) {
				rec := e.req(http.MethodGet, rt.path(row), rt.opds, nil)
				if rec.Code != http.StatusNotFound {
					t.Fatalf("status = %d, want 404 (%d bytes served): %.100s", rec.Code, rec.Body.Len(), rec.Body)
				}
				if rt.opds {
					if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
						t.Errorf("OPDS 404 Content-Type = %q, want text/plain; charset=utf-8", ct)
					}
					return
				}
				var body struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				}
				e.decode(rec, &body)
				if body.Code != "FILE_NOT_FOUND" || body.Message != "File is missing from disk" {
					t.Errorf("error = %q %q, want FILE_NOT_FOUND \"File is missing from disk\"", body.Code, body.Message)
				}
			})
		}
	}
}
