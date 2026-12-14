package api_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// T063 / A100 (US5 scale, SC-007 shape): bulk edit at the 500-id limit over
// HTTP. 499 visible ids plus 1 invisible id is 500 ids: one is not visible to
// the caller, so the whole request is 404 BOOK_NOT_FOUND and nothing changes;
// exactly 500 visible ids succeed in under five seconds with one audit row.
func TestMetadataBulkScale(t *testing.T) {
	f := newMDFixture(t, []mdUser{{name: "bulker", perms: []domain.Permission{domain.PermBulkEdit}, libs: []int{1}}})
	ctx := context.Background()

	// Library one holds 2 scanned books; add 498 by SQL for 500 visible ones.
	if _, err := f.pool.Exec(ctx, `INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, 498)`, f.lib1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO book_metadata (book_id, title)
		   SELECT b.id, 'Scale ' || b.id FROM books b
		  WHERE b.library_id = $1 AND NOT EXISTS (SELECT 1 FROM book_metadata m WHERE m.book_id = b.id)`, f.lib1); err != nil {
		t.Fatal(err)
	}
	rows, err := f.pool.Query(ctx, `SELECT id FROM books WHERE library_id = $1 AND NOT deleted ORDER BY id`, f.lib1)
	if err != nil {
		t.Fatal(err)
	}
	var visible []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		visible = append(visible, id)
	}
	rows.Close()
	if len(visible) != 500 {
		t.Fatalf("visible books = %d, want 500", len(visible))
	}
	invisible := f.books[2][0]
	c := f.client(t, "bulker")
	all := append(append([]int64{}, visible...), invisible)
	set := map[string]any{"publisher": "Scale House"}

	// 499 visible + 1 invisible: 404, nothing written, no audit row.
	before := f.fingerprint(t, all...)
	mixed := append(append([]int64{}, visible[:499]...), invisible)
	rec := c.do(http.MethodPost, bulkPath, map[string]any{"bookIds": mixed, "set": set})
	wantMetadataError(t, c, rec, http.StatusNotFound, "BOOK_NOT_FOUND", "499 visible + 1 invisible")
	if after := f.fingerprint(t, all...); after != before {
		t.Errorf("the refused bulk edit changed data")
	}
	if n := len(f.admin.auditRows(auditlog.ActionMetadataBulkEdit)); n != 0 {
		t.Errorf("refused request wrote %d METADATA_BULK_EDIT rows", n)
	}

	// Exactly 500 visible ids: 200 {"updated":500}, one audit row, < 5 s.
	start := time.Now()
	rec = c.do(http.MethodPost, bulkPath, map[string]any{"bookIds": visible, "set": set})
	elapsed := time.Since(start)
	c.expect(rec, http.StatusOK)
	if got := c.raw(rec)["updated"]; got != float64(500) {
		t.Errorf("updated = %v, want 500 (%s)", got, rec.Body)
	}
	if elapsed >= 5*time.Second {
		t.Errorf("500-book bulk edit took %s, want < 5s", elapsed)
	}
	t.Logf("500-book bulk edit took %s", elapsed)
	row := f.admin.onlyAuditRow(auditlog.ActionMetadataBulkEdit)
	if fmt.Sprint(row.Details["updated"]) != "500" {
		t.Errorf("audit details = %v", row.Details)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM book_metadata WHERE publisher = 'Scale House'`).Scan(&n); err != nil || n != 500 {
		t.Errorf("books with the new publisher = %d (%v), want 500", n, err)
	}
	// The invisible book is untouched.
	if p := publisherOfID(t, f, invisible); p == "Scale House" {
		t.Errorf("the invisible book was edited")
	}
}

func publisherOfID(t *testing.T, f *mdFixture, id int64) string {
	t.Helper()
	var p *string
	if err := f.pool.QueryRow(context.Background(), `SELECT publisher FROM book_metadata WHERE book_id = $1`, id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	if p == nil {
		return ""
	}
	return *p
}
