package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// Red in T018, green in T019 (download handler). Each test below is its own
// top-level Test* with one live server: a second fixture in one Test* lets its
// River scan job be stolen by the first.

const dlBig = 20 << 20 // the entry size SC-003 names

// TestArchiveDownloadByteIdentity (SC-003, FR-021, FR-023): a stored and a
// deflated 20 MB entry download byte-identically, whole and by Range, on the
// primary route, the per-file route and the OPDS acquisition route.
func TestArchiveDownloadByteIdentity(t *testing.T) {
	storedBody := dlEPUB(t, "Big Stored", 1, dlBig)
	deflatedBody := dlEPUB(t, "Big Deflated", 2, dlBig)
	l := newDlLayout().
		add("big-stored.zip", "big-stored.epub", archivetest.Store, storedBody).
		add("big-deflated.zip", "big-deflated.epub", archivetest.Deflate, deflatedBody)
	e := newDlEnv(t, l, nil)

	for _, f := range l.fx {
		row := e.row(f.Zip, f.Entry)
		want := f.Body
		for _, rt := range dlRoutes {
			t.Run(f.Entry+"/"+rt.name+"/full", func(t *testing.T) {
				rec := e.req(http.MethodGet, rt.path(row), rt.opds, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %.120s", rec.Code, rec.Body)
				}
				if got := dlSum(rec.Body.Bytes()); got != dlSum(want) {
					t.Errorf("body SHA-256 differs from the source entry: got %d bytes %s, want %d bytes %s",
						rec.Body.Len(), got, len(want), dlSum(want))
				}
			})
			for _, rg := range []struct {
				name, header string
				from, to     int // inclusive
			}{
				{"suffix-1MiB", "bytes=-1048576", len(want) - 1048576, len(want) - 1},
				{"interior", "bytes=5000000-5000999", 5000000, 5000999},
				{"open-ended", fmt.Sprintf("bytes=%d-", len(want)-777), len(want) - 777, len(want) - 1},
			} {
				t.Run(f.Entry+"/"+rt.name+"/range-"+rg.name, func(t *testing.T) {
					rec := e.req(http.MethodGet, rt.path(row), rt.opds, map[string]string{"Range": rg.header})
					if rec.Code != http.StatusPartialContent {
						t.Fatalf("status = %d, want 206: %.120s", rec.Code, rec.Body)
					}
					wantCR := fmt.Sprintf("bytes %d-%d/%d", rg.from, rg.to, len(want))
					if cr := rec.Header().Get("Content-Range"); cr != wantCR {
						t.Errorf("Content-Range = %q, want %q", cr, wantCR)
					}
					if got, w := dlSum(rec.Body.Bytes()), dlSum(want[rg.from:rg.to+1]); got != w {
						t.Errorf("range body (%d bytes) differs from the entry slice (%d bytes)",
							rec.Body.Len(), rg.to-rg.from+1)
					}
				})
			}
		}
	}
}
