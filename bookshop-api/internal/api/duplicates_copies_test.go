package api_test

// T026 (red until T027): the copies list of a keeper (FR-030, US5; A5, A6).
// GET /api/v1/books/{id}/copies resolves {id} like any visible book, so a
// hidden id is 404 BOOK_NOT_FOUND, and returns {items: BookCopy[]} with the
// non-deleted hidden copies. Every top-level test owns exactly one live server;
// fixtures are synthetic rows inserted through the store.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func copiesPath(id int64) string { return fmt.Sprintf("/api/v1/books/%d/copies", id) }

// plainFile is a loose file row with an explicit name and size.
func plainFile(name string, ft domain.FileType, size int64) postgres.NewFile {
	return postgres.NewFile{SubPath: name, FileName: name, FileType: ft, SizeBytes: size,
		ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}
}

// answer is what a refusal says independently of which id was asked about:
// status, code, message and details (the echoed request path is left out).
func answer(rec *httptest.ResponseRecorder) string {
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		return fmt.Sprintf("%d %s", rec.Code, rec.Body)
	}
	return fmt.Sprintf("%d %v %v %v", rec.Code, m["code"], m["message"], m["details"])
}

// sameAnswer asserts got answers like ref (a never-existing id) with wantStatus.
func sameAnswer(t *testing.T, what string, got, ref *httptest.ResponseRecorder, wantStatus int) {
	t.Helper()
	if got.Code != wantStatus || ref.Code != wantStatus {
		t.Errorf("%s = %d %s (never-existing reference %d), want %d", what, got.Code, got.Body, ref.Code, wantStatus)
	}
	if g, n := answer(got), answer(ref); g != n {
		t.Errorf("%s differs from the answer for a never-existing id:\n  got:   %s\n  never: %s", what, g, n)
	}
}

// copyIDs returns the sorted bookIds of a copies response.
func copyIDs(t *testing.T, resp map[string]any) []int64 {
	t.Helper()
	items, ok := resp["items"].([]any)
	if !ok {
		t.Fatalf("copies response has no items array (want [] when empty, never null): %v", resp)
	}
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		ids = append(ids, int64(it.(map[string]any)["bookId"].(float64)))
	}
	slices.Sort(ids)
	return ids
}

// TestCopiesListVisibleKeeper (FR-030, US5 AC1): any user who can see the
// keeper, with or without CAN_DOWNLOAD, gets its hidden copies with their
// files, in the shape of the book-copies golden. A keeper without copies gets
// an empty array; a caller who cannot see the keeper gets 404.
func TestCopiesListVisibleKeeper(t *testing.T) {
	d := newDupSeed(t)
	herbert := dupAuthors("Frank Herbert")
	// Ids 1 and 2, files 1 and 2: the golden names bookId 2 / file id 2.
	keeper := d.add(dupBook{title: "Dune", authors: herbert,
		files: []postgres.NewFile{plainFile("Dune-keeper.epub", domain.FileTypeEPUB, 900)}})
	copyID := d.add(dupBook{title: "Dune", authors: herbert,
		files: []postgres.NewFile{plainFile("Dune.epub", domain.FileTypeEPUB, 716)}})
	d.hide(keeper, copyID)
	lone := d.add(dupBook{title: "Lone Book", authors: dupAuthors("Nobody")})

	d.s.addMember("reader", map[string]bool{}, d.lib)
	d.s.addMember("downloader", map[string]bool{"CAN_DOWNLOAD": true}, d.lib)
	d.s.addMember("outsider", map[string]bool{"CAN_DOWNLOAD": true})

	for _, user := range []string{"admin", "reader", "downloader"} {
		check := func() {
			rec := d.s.do(http.MethodGet, copiesPath(keeper), nil)
			if rec.Code != http.StatusOK {
				t.Errorf("GET copies of the keeper as %s = %d, want 200: %s", user, rec.Code, rec.Body)
				return
			}
			if got := copyIDs(t, d.s.raw(rec)); !slices.Equal(got, []int64{copyID}) {
				t.Errorf("copies as %s = %v, want [%d]", user, got, copyID)
			}
			requireGolden(t, "book-copies", rec.Body.Bytes())
		}
		if user == "admin" {
			check()
		} else {
			d.asUser(user, check)
		}
	}

	// A visible book without copies: 200 with an empty array, not null.
	rec := d.s.do(http.MethodGet, copiesPath(lone), nil)
	if rec.Code != http.StatusOK {
		t.Errorf("GET copies of a book without copies = %d, want 200: %s", rec.Code, rec.Body)
	} else if got := copyIDs(t, d.s.raw(rec)); len(got) != 0 {
		t.Errorf("copies of a book without copies = %v, want none", got)
	}

	// Not allowed to see the keeper: indistinguishable from a missing book.
	d.asUser("outsider", func() {
		got := d.s.do(http.MethodGet, copiesPath(keeper), nil)
		never := d.s.do(http.MethodGet, copiesPath(999_999), nil)
		sameAnswer(t, "GET copies as a user outside the library", got, never, http.StatusNotFound)
	})
}

// TestCopiesOnHiddenIs404 (A6, US5 AC3): the copies list of a hidden copy's
// own id is 404 BOOK_NOT_FOUND, identical to a never-existing id, while the
// list of its keeper names it.
func TestCopiesOnHiddenIs404(t *testing.T) {
	d := newDupSeed(t)
	keeper, copyID := d.pair("Hidden Copies", "Hidden Author")
	d.hide(keeper, copyID)
	d.s.addMember("reader", map[string]bool{}, d.lib)

	probe := func(who string) {
		t.Helper()
		if rec := d.s.do(http.MethodGet, copiesPath(keeper), nil); rec.Code != http.StatusOK {
			t.Errorf("as %s: GET copies of the keeper = %d, want 200 (control): %s", who, rec.Code, rec.Body)
		} else if got := copyIDs(t, d.s.raw(rec)); !slices.Equal(got, []int64{copyID}) {
			t.Errorf("as %s: copies of the keeper = %v, want [%d] (control)", who, got, copyID)
		}
		got := d.s.do(http.MethodGet, copiesPath(copyID), nil)
		never := d.s.do(http.MethodGet, copiesPath(999_999), nil)
		sameAnswer(t, fmt.Sprintf("as %s: GET copies of the hidden copy %d", who, copyID), got, never, http.StatusNotFound)
		if d.s.raw(got)["code"] != "BOOK_NOT_FOUND" {
			t.Errorf("as %s: copies of a hidden copy: code = %v, want BOOK_NOT_FOUND (A6): %s", who, d.s.raw(got)["code"], got.Body)
		}
	}
	probe("admin")
	d.asUser("reader", func() { probe("reader") })
}

// TestCopiesHiddenCountExcludesDeleted (A5, FR-035): hiddenCopyCount on the
// book resource and the copies list both count non-deleted hidden copies only
// and agree; the key is present (0) when nothing is left.
func TestCopiesHiddenCountExcludesDeleted(t *testing.T) {
	d := newDupSeed(t)
	a := dupAuthors("Count Author")
	keeper := d.add(dupBook{title: "Counted", authors: a})
	c1 := d.add(dupBook{title: "Counted", authors: a})
	c2 := d.add(dupBook{title: "Counted", authors: a})
	c3 := d.add(dupBook{title: "Counted", authors: a})
	d.hide(keeper, c1, c2, c3)

	listed := func() []int64 {
		t.Helper()
		rec := d.s.do(http.MethodGet, copiesPath(keeper), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET copies = %d, want 200: %s", rec.Code, rec.Body)
		}
		return copyIDs(t, d.s.raw(rec))
	}
	listCount := func() float64 {
		t.Helper()
		var page struct {
			Content []map[string]any `json:"content"`
		}
		d.s.decode(d.s.expect(d.s.do(http.MethodGet, "/api/v1/books?size=100", nil), http.StatusOK), &page)
		for _, b := range page.Content {
			if int64(b["id"].(float64)) == keeper {
				n, _ := b["hiddenCopyCount"].(float64)
				return n
			}
		}
		t.Fatalf("keeper %d is not on the book list", keeper)
		return -1
	}
	softDelete := func(id int64) { d.exec(`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, id) }
	require := func(step string, want ...int64) {
		t.Helper()
		if got := listed(); !slices.Equal(got, want) {
			t.Errorf("%s: copies = %v, want %v", step, got, want)
		}
		if n := d.hiddenCopyCount(keeper); n != float64(len(want)) {
			t.Errorf("%s: hiddenCopyCount = %v, want %d", step, n, len(want))
		}
		if n := listCount(); n != float64(len(want)) {
			t.Errorf("%s: hiddenCopyCount on the book list = %v, want %d", step, n, len(want))
		}
	}

	require("three live copies", c1, c2, c3)
	softDelete(c2)
	require("one copy soft-deleted", c1, c3)
	softDelete(c1)
	softDelete(c3)
	require("every copy soft-deleted")
}
