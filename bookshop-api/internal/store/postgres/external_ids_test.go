package postgres

import (
	"context"
	"maps"
	"testing"
	"time"
)

// Red tests for the provider external-id store (spec 004-metadata, DEC-066).
//
//	(*BookStore).UpsertExternalID(ctx, q Execer, bookID int64, provider, externalID string) error
//	(*BookStore).ExternalIDs(ctx, q Queryer, bookID int64) (map[string]string, error)

func (f *refreshFixture) externalIDs(t *testing.T) map[string]string {
	t.Helper()
	got, err := f.s.ExternalIDs(context.Background(), f.pool, f.bookID)
	if err != nil {
		t.Fatalf("ExternalIDs: %v", err)
	}
	return got
}

func (f *refreshFixture) upsertID(t *testing.T, provider, id string) error {
	t.Helper()
	return f.s.UpsertExternalID(context.Background(), f.pool, f.bookID, provider, id)
}

// One row per (book, provider): a second upsert replaces the id, and the other
// provider's row is untouched.
func TestExternalIDsUpsertPerProvider(t *testing.T) {
	f := newRefreshFixture(t)

	if err := f.upsertID(t, "openlibrary", "OL123M"); err != nil {
		t.Fatal(err)
	}
	if err := f.upsertID(t, "googlebooks", "gb-1"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"openlibrary": "OL123M", "googlebooks": "gb-1"}
	if got := f.externalIDs(t); !maps.Equal(got, want) {
		t.Fatalf("ExternalIDs = %v, want %v", got, want)
	}

	if err := f.upsertID(t, "openlibrary", "OL999M"); err != nil {
		t.Fatalf("second upsert for the same provider: %v", err)
	}
	want["openlibrary"] = "OL999M"
	if got := f.externalIDs(t); !maps.Equal(got, want) {
		t.Errorf("ExternalIDs after re-upsert = %v, want %v", got, want)
	}
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM book_external_ids WHERE book_id = $1`, f.bookID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("book_external_ids rows = %d, want 2", n)
	}
}

// updated_at moves forward when the id is replaced.
func TestExternalIDsUpsertBumpsUpdatedAt(t *testing.T) {
	f := newRefreshFixture(t)
	if err := f.upsertID(t, "openlibrary", "OL1M"); err != nil {
		t.Fatal(err)
	}
	read := func() time.Time {
		var at time.Time
		if err := f.pool.QueryRow(context.Background(),
			`SELECT updated_at FROM book_external_ids WHERE book_id = $1 AND provider = 'openlibrary'`,
			f.bookID).Scan(&at); err != nil {
			t.Fatalf("read updated_at (was the row written?): %v", err)
		}
		return at
	}
	before := read()
	if err := f.upsertID(t, "openlibrary", "OL2M"); err != nil {
		t.Fatal(err)
	}
	if after := read(); !after.After(before) {
		t.Errorf("updated_at %v -> %v, want it to advance", before, after)
	}
}

// No ids reads as an empty, non-nil map (wire `{}`).
func TestExternalIDsNoneIsEmptyMap(t *testing.T) {
	f := newRefreshFixture(t)
	got := f.externalIDs(t)
	if got == nil || len(got) != 0 {
		t.Errorf("ExternalIDs = %#v, want an empty, non-nil map", got)
	}
}

// The provider CHECK constraint rejects a provider that was never migrated in.
func TestExternalIDsUnknownProviderRejected(t *testing.T) {
	f := newRefreshFixture(t)
	if err := f.upsertID(t, "hardcover", "x"); err == nil {
		t.Error("upsert for an unknown provider succeeded, want the CHECK violation")
	}
}
