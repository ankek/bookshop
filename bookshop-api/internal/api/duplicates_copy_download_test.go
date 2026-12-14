package api_test

// T026 (red until T027): download of a hidden copy's file through the keeper
// (FR-031, US5 AC2/AC4; A21, R-10). The existing REST file route
// GET /api/v1/books/{copyId}/files/{fileId}/download gains an optional
// `keeper` query parameter (positive integer). A hidden copy's file is served
// only when keeper names its live keeper, the caller can see that keeper and
// holds CAN_DOWNLOAD; without the parameter a hidden copy stays 404 exactly
// like a never-existing id (TestLeakPerBookRoutes). OPDS never serves it.
//
// These tests need real bytes on disk, so they use the scanned download
// environment: one loose keeper, one loose hidden copy, one hidden copy that
// is an entry of a zip.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type copyDL struct {
	*dlEnv
	keeper, loose, zipped archiveEntryRow
	looseBody, keeperBody string
	zipBody               []byte
}

// newCopyDL scans the synthetic layout, then hides the loose and the zipped
// copy under the keeper.
func newCopyDL(t *testing.T) *copyDL {
	t.Helper()
	c := &copyDL{
		keeperBody: "%PDF-1.4 the visible keeper",
		looseBody:  "%PDF-1.4 the hidden loose copy, distinct bytes",
		zipBody:    dlEPUB(t, "Zipped Copy", 71, 8<<10),
	}
	l := newDlLayout().add("pack.zip", "copy-entry.epub", archivetest.Store, c.zipBody)
	c.dlEnv = newDlEnv(t, l, map[string]string{"keeper.pdf": c.keeperBody, "copy-loose.pdf": c.looseBody})
	c.keeper = c.looseRow("keeper.pdf")
	c.loose = c.looseRow("copy-loose.pdf")
	c.zipped = c.row("pack.zip", "copy-entry.epub")
	c.exec(`UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = ANY($1)`,
		[]int64{c.loose.BookID, c.zipped.BookID}, c.keeper.BookID)
	return c
}

func (c *copyDL) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.pool.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

// withKeeper is the file download route of a copy naming its keeper.
func withKeeper(r archiveEntryRow, keeper any) string {
	return fmt.Sprintf("%s?keeper=%v", dlFilePath(r), keeper)
}

// getAs performs a REST GET as a named member.
func (c *copyDL) getAs(user, path string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+c.tokenFor(user))
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	return rec
}

func (c *copyDL) get(path string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.req(http.MethodGet, path, false, nil)
}

// TestCopyDownloadWithKeeperParam (FR-031, US5 AC2): the file of a hidden copy
// streams its exact bytes when keeper names the live keeper, for a loose file
// and for a zip entry, for the administrator and for a plain member with
// CAN_DOWNLOAD and the library. Without the parameter it stays 404.
func TestCopyDownloadWithKeeperParam(t *testing.T) {
	c := newCopyDL(t)
	c.addMember("downloader", map[string]bool{"CAN_DOWNLOAD": true}, c.lib)
	k := c.keeper.BookID

	for _, tc := range []struct {
		name string
		row  archiveEntryRow
		want string
	}{
		{"loose copy", c.loose, c.looseBody},
		{"zip entry copy", c.zipped, string(c.zipBody)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := c.get(withKeeper(tc.row, k)); rec.Code != http.StatusOK || rec.Body.String() != tc.want {
				t.Errorf("admin: GET %s = %d (%d bytes), want 200 with the file's %d bytes",
					withKeeper(tc.row, k), rec.Code, rec.Body.Len(), len(tc.want))
			}
			if rec := c.getAs("downloader", withKeeper(tc.row, k)); rec.Code != http.StatusOK || rec.Body.String() != tc.want {
				t.Errorf("member with CAN_DOWNLOAD: = %d (%d bytes), want 200 with the file's %d bytes",
					rec.Code, rec.Body.Len(), len(tc.want))
			}
			// Without the parameter a hidden copy is a never-existing id (FR-023).
			got := c.get(dlFilePath(tc.row))
			never := c.get(dlFilePath(archiveEntryRow{BookID: 999_999, FileID: 999_999}))
			sameAnswer(t, "GET "+dlFilePath(tc.row)+" without keeper", got, never, http.StatusNotFound)
		})
	}
	// The keeper's own file is unaffected by the new parameter.
	if rec := c.get(dlFilePath(c.keeper)); rec.Code != http.StatusOK || rec.Body.String() != c.keeperBody {
		t.Errorf("keeper's own file = %d (%d bytes), want 200 with its bytes", rec.Code, rec.Body.Len())
	}
}

// TestCopyDownloadRefusedWithoutCanDownload (FR-031): a member who sees the
// keeper but lacks CAN_DOWNLOAD is refused 403 FORBIDDEN, exactly as for the
// keeper's own file, and no byte of the file is served.
func TestCopyDownloadRefusedWithoutCanDownload(t *testing.T) {
	c := newCopyDL(t)
	c.addMember("reader", map[string]bool{}, c.lib)
	k := c.keeper.BookID

	ref := c.getAs("reader", dlFilePath(c.keeper))
	if ref.Code != http.StatusForbidden {
		t.Fatalf("reader on the keeper's own file = %d, want 403 (the reference answer is wrong): %s", ref.Code, ref.Body)
	}
	for _, tc := range []struct {
		name string
		row  archiveEntryRow
		body string
	}{
		{"loose copy", c.loose, c.looseBody},
		{"zip entry copy", c.zipped, string(c.zipBody)},
	} {
		rec := c.getAs("reader", withKeeper(tc.row, k))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s with keeper, no CAN_DOWNLOAD = %d, want 403: %.100s", tc.name, rec.Code, rec.Body)
		}
		if rec.Body.String() == tc.body {
			t.Errorf("%s: the file was served to a caller without CAN_DOWNLOAD", tc.name)
		}
		if g, w := answer(rec), answer(ref); g != w {
			t.Errorf("%s: refusal differs from the keeper's own file refusal:\n  got:  %s\n  want: %s", tc.name, g, w)
		}
	}
}

// TestCopyDownloadWrongKeeper404: whenever keeper is not the copy's live
// visible keeper, or the copy or its file is not downloadable, the answer is
// the 404 of a never-existing id and no byte is served: another visible book,
// a hidden sibling, a keeper in another library, a keeper the caller cannot
// see, a soft-deleted copy, a missing parameter. A malformed parameter is 400
// VALIDATION_FAILED (A19, A36).
func TestCopyDownloadWrongKeeper404(t *testing.T) {
	c := newCopyDL(t)
	k := c.keeper.BookID
	c.addMember("no-library", map[string]bool{"CAN_DOWNLOAD": true})

	// A keeper in another library, visible to the administrator.
	ctx := context.Background()
	other, err := postgres.NewLibraryStore(c.pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "Elsewhere", Paths: []string{"/elsewhere"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := postgres.NewBookStore(c.pool).InsertBook(ctx, postgres.NewBook{
		LibraryID: other, Metadata: domain.BookMetadata{Title: "Foreign Keeper"},
		Files: []postgres.NewFile{plainFile("foreign.pdf", domain.FileTypePDF, 10)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A second visible book of the same library that keeps nothing.
	bystander, err := postgres.NewBookStore(c.pool).InsertBook(ctx, postgres.NewBook{
		LibraryID: c.lib, Metadata: domain.BookMetadata{Title: "Bystander"},
		Files: []postgres.NewFile{plainFile("bystander.pdf", domain.FileTypePDF, 10)},
	})
	if err != nil {
		t.Fatal(err)
	}

	get := func(user, path string) *httptest.ResponseRecorder {
		if user == "" {
			return c.get(path)
		}
		return c.getAs(user, path)
	}
	// expect404 requests path as user and wants the answer for a never-existing
	// book; keeper (0 = none) is the id the caller named.
	expect404 := func(what, user, path string, row archiveEntryRow, keeper int64) {
		t.Helper()
		neverPath := dlFilePath(archiveEntryRow{BookID: 999_999, FileID: 999_999})
		if keeper != 0 {
			neverPath += fmt.Sprintf("?keeper=%d", keeper)
		}
		got := get(user, path)
		sameAnswer(t, what+" ("+path+")", got, get(user, neverPath), http.StatusNotFound)
		if got.Code == http.StatusOK || got.Body.String() == c.looseBody || got.Body.String() == string(c.zipBody) {
			t.Errorf("%s: the hidden file was served (%d, %d bytes)", what, got.Code, got.Body.Len())
		}
	}

	// Control: the right keeper works, so the refusals below are not vacuous.
	if rec := c.get(withKeeper(c.loose, k)); rec.Code != http.StatusOK || rec.Body.String() != c.looseBody {
		t.Errorf("control: the right keeper = %d (%d bytes), want 200 with the file", rec.Code, rec.Body.Len())
	}

	expect404("hidden sibling named as keeper", "", withKeeper(c.loose, c.zipped.BookID), c.loose, c.zipped.BookID)
	expect404("keeper in another library", "", withKeeper(c.loose, foreign), c.loose, foreign)
	expect404("keeper the caller cannot see", "no-library", withKeeper(c.loose, k), c.loose, k)
	expect404("keeper that does not exist", "", withKeeper(c.loose, 999_998), c.loose, 999_998)
	expect404("another visible book named as keeper", "", withKeeper(c.loose, bystander), c.loose, bystander)
	expect404("missing keeper parameter", "", dlFilePath(c.loose), c.loose, 0)
	// The file of one copy is not reachable through another copy's id.
	crossed := archiveEntryRow{BookID: c.loose.BookID, FileID: c.zipped.FileID}
	expect404("file of another copy under this copy's id", "", withKeeper(crossed, k), crossed, k)

	for _, bad := range []string{"abc", "0", "-3", "1.5"} {
		rec := c.get(withKeeper(c.loose, bad))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("keeper=%s = %d, want 400: %.100s", bad, rec.Code, rec.Body)
		} else if code := c.raw(rec)["code"]; code != "VALIDATION_FAILED" {
			t.Errorf("keeper=%s: code = %v, want VALIDATION_FAILED (A36)", bad, code)
		}
	}

	// A soft-deleted copy is gone even with its keeper named.
	c.exec(`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, c.zipped.BookID)
	expect404("soft-deleted copy", "", withKeeper(c.zipped, k), c.zipped, k)
}

// TestCopyNotServedByOPDS (FR-031, US5 AC4, A21): OPDS never serves a hidden
// copy's file, with or without a keeper parameter; the keeper's own file is
// still served there.
func TestCopyNotServedByOPDS(t *testing.T) {
	c := newCopyDL(t)
	k := c.keeper.BookID

	if rec := c.req(http.MethodGet, dlOPDSPath(c.keeper), true, nil); rec.Code != http.StatusOK || rec.Body.String() != c.keeperBody {
		t.Fatalf("OPDS keeper file = %d (%d bytes), want 200 (control)", rec.Code, rec.Body.Len())
	}
	never := c.req(http.MethodGet, dlOPDSPath(archiveEntryRow{BookID: 999_999, FileID: 999_999}), true, nil)
	for _, tc := range []struct {
		name string
		row  archiveEntryRow
		body string
	}{
		{"loose copy", c.loose, c.looseBody},
		{"zip entry copy", c.zipped, string(c.zipBody)},
	} {
		for _, path := range []string{dlOPDSPath(tc.row), fmt.Sprintf("%s?keeper=%d", dlOPDSPath(tc.row), k)} {
			rec := c.req(http.MethodGet, path, true, nil)
			sameAnswer(t, tc.name+" OPDS "+path, rec, never, http.StatusNotFound)
			if rec.Body.String() == tc.body {
				t.Errorf("%s: OPDS served the hidden file", path)
			}
		}
	}
}
