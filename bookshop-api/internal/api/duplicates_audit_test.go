package api_test

// T017 (red until T018): audit rows (FR-038, A42) and the read-only guarantee
// (constitution I) of the duplicate mutations. Rows are appended by the
// handler after commit, one row per mutation request, with the id lists
// (research R-12 detail shapes).

import (
	"net/http"
	"slices"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

// TestDuplicatesHideAudit: a bulk hide of two groups writes exactly ONE
// BOOK_DUPLICATE_HIDE row holding both id lists, attributed to the caller;
// an unhide writes one BOOK_DUPLICATE_UNHIDE row; a failed request writes none.
func TestDuplicatesHideAudit(t *testing.T) {
	d := newDupSeed(t)
	k1, a1 := d.pair("Audit One", "Audit Author")
	a2 := d.add(dupBook{title: "Audit One", authors: dupAuthors("Audit Author")})
	k2, b1 := d.pair("Audit Two", "Other Auditor")

	// A rejected request leaves no row.
	d.s.expect(d.post("hide", d.hideReq(dupHideGroup{KeeperID: k1, BookIDs: []int64{k1}})), http.StatusUnprocessableEntity)
	if n := len(d.s.auditRows(auditlog.ActionBookDuplicateHide)); n != 0 {
		t.Fatalf("a rejected hide wrote %d audit rows, want 0", n)
	}

	d.postOK("hide", d.hideReq(
		dupHideGroup{KeeperID: k1, BookIDs: []int64{a1, a2}},
		dupHideGroup{KeeperID: k2, BookIDs: []int64{b1}}))

	row := d.s.onlyAuditRow(auditlog.ActionBookDuplicateHide)
	if row.Actor != "admin" {
		t.Errorf("hide row actor = %q, want admin", row.Actor)
	}
	groups, ok := row.Details["groups"].([]any)
	if !ok || len(groups) != 2 {
		t.Fatalf("hide row details = %v, want groups with 2 entries", row.Details)
	}
	got := map[int64][]int64{}
	for _, g := range groups {
		m := g.(map[string]any)
		got[int64(m["keeperId"].(float64))] = intIDs(t, m["bookIds"])
	}
	if !slices.Equal(got[k1], sortedIDs(a1, a2)) || !slices.Equal(got[k2], sortedIDs(b1)) {
		t.Errorf("hide row groups = %v, want keeper %d -> %v and keeper %d -> %v",
			got, k1, sortedIDs(a1, a2), k2, sortedIDs(b1))
	}

	d.postOK("unhide", d.idsReq(a1, a2))
	un := d.s.onlyAuditRow(auditlog.ActionBookDuplicateUnhide)
	if ids := intIDs(t, un.Details["bookIds"]); !slices.Equal(ids, sortedIDs(a1, a2)) {
		t.Errorf("unhide row bookIds = %v, want %v", ids, sortedIDs(a1, a2))
	}
	if n := len(d.s.auditRows(auditlog.ActionBookDuplicateHide)); n != 1 {
		t.Errorf("hide rows after unhide = %d, want still 1", n)
	}
}

// TestDuplicatesNoFilesystemWrite (constitution I, FR-024..FR-027): hide,
// unhide, keeper change, dismiss and undismiss only move database rows; the
// library tree (paths, sizes, mtimes, bytes) is identical afterwards.
func TestDuplicatesNoFilesystemWrite(t *testing.T) {
	d := newDupSeed(t)
	for _, name := range []string{"fs/one.epub", "fs/two.epub", "fs/three.epub"} {
		writeEPUBWith(t, d.s.root, name, "Same Title", "Same Author")
	}
	keeper, c1 := d.pair("Same Title", "Same Author")
	c2 := d.add(dupBook{title: "Same Title", authors: dupAuthors("Same Author")})

	before := snapshotTree(t, d.s.root)
	if len(before) < 3 {
		t.Fatalf("fixture tree has %d entries, want the three EPUBs and their directory", len(before))
	}
	dataBefore := snapshotTree(t, d.s.data)

	d.postOK("hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{c1, c2}}))
	d.s.expect(d.s.do(http.MethodPost, keeperPath(c1), nil), http.StatusOK)
	d.postOK("unhide", d.idsReq(c2))
	d.postOK("dismiss", d.idsReq(keeper, c1, c2))
	d.postOK("undismiss", d.idsReq(keeper, c1))

	requireTreeUnchanged(t, "the library tree", before, snapshotTree(t, d.s.root))
	requireTreeUnchanged(t, "DATA_DIR", dataBefore, snapshotTree(t, d.s.data))
}
