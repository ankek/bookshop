package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// Red tests for the tag store (spec 004-metadata, DEC-066): tags are unique on
// lower(name), a book's tag set is replaced as a whole.
//
//	(*BookStore).SetBookTags(ctx, tx pgx.Tx, bookID int64, names []string) error
//	(*BookStore).BookTags(ctx, q Queryer, bookID int64) ([]string, error)

func (f *refreshFixture) setTags(t *testing.T, bookID int64, names ...string) {
	t.Helper()
	err := NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		return f.s.SetBookTags(context.Background(), tx, bookID, names)
	})
	if err != nil {
		t.Fatalf("SetBookTags(%v): %v", names, err)
	}
}

func (f *refreshFixture) bookTags(t *testing.T, bookID int64) []string {
	t.Helper()
	got, err := f.s.BookTags(context.Background(), f.pool, bookID)
	if err != nil {
		t.Fatalf("BookTags: %v", err)
	}
	return got
}

func (f *refreshFixture) secondBook(t *testing.T) int64 {
	t.Helper()
	id, err := f.s.InsertBook(context.Background(), NewBook{
		LibraryID: f.libID,
		Metadata:  domain.BookMetadata{Title: "Second"},
		Files: []NewFile{{SubPath: "b/second.epub", FileName: "second.epub", FileType: domain.FileTypeEPUB,
			SizeBytes: 5, ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *refreshFixture) tagRows(t *testing.T, lowerName string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM tags WHERE lower(name) = $1`, lowerName).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Tags are unique case-insensitively across books; the first spelling wins.
func TestTagsCaseInsensitivelyUnique(t *testing.T) {
	f := newRefreshFixture(t)
	other := f.secondBook(t)

	f.setTags(t, f.bookID, "Sci-Fi", "Fantasy")
	f.setTags(t, other, "sci-fi", "SCI-FI") // same tag twice within one call too

	if n := f.tagRows(t, "sci-fi"); n != 1 {
		t.Errorf("tags rows for sci-fi = %d, want 1", n)
	}
	if got := f.bookTags(t, other); !slices.Equal(got, []string{"Sci-Fi"}) {
		t.Errorf("second book tags = %v, want [Sci-Fi] (first spelling, repeats collapsed)", got)
	}
	if got := f.bookTags(t, f.bookID); !slices.Equal(got, []string{"Fantasy", "Sci-Fi"}) {
		t.Errorf("first book tags = %v, want [Fantasy Sci-Fi] ordered by name", got)
	}
}

// Setting tags replaces the whole set for that book only.
func TestTagsSetReplacement(t *testing.T) {
	f := newRefreshFixture(t)
	other := f.secondBook(t)

	f.setTags(t, f.bookID, "a", "b", "c")
	f.setTags(t, other, "b")
	f.setTags(t, f.bookID, "b", "d")

	if got := f.bookTags(t, f.bookID); !slices.Equal(got, []string{"b", "d"}) {
		t.Errorf("tags = %v, want [b d]", got)
	}
	if got := f.bookTags(t, other); !slices.Equal(got, []string{"b"}) {
		t.Errorf("other book tags = %v, want [b] untouched", got)
	}

	// Re-setting a case variant keeps the single link rather than adding one.
	f.setTags(t, f.bookID, "B", "d")
	if got := f.bookTags(t, f.bookID); !slices.Equal(got, []string{"b", "d"}) {
		t.Errorf("tags after case-variant set = %v, want [b d]", got)
	}

	f.setTags(t, f.bookID) // empty set removes every link
	got := f.bookTags(t, f.bookID)
	if got == nil || len(got) != 0 {
		t.Errorf("tags after clearing = %#v, want an empty, non-nil slice", got)
	}
	if got := f.bookTags(t, other); !slices.Equal(got, []string{"b"}) {
		t.Errorf("other book tags = %v after clearing the first, want [b]", got)
	}
}

// A book without tags lists an empty set, not nil and not an error.
func TestTagsNoneIsEmptySlice(t *testing.T) {
	f := newRefreshFixture(t)
	got := f.bookTags(t, f.bookID)
	if got == nil || len(got) != 0 {
		t.Errorf("tags = %#v, want an empty, non-nil slice", got)
	}
}

// A tag that cannot be stored fails the whole replacement, leaving the old set.
func TestTagsSetReplacementIsAtomic(t *testing.T) {
	f := newRefreshFixture(t)
	f.setTags(t, f.bookID, "keep")
	err := NewDB(f.pool).WithTx(context.Background(), func(tx Tx) error {
		return f.s.SetBookTags(context.Background(), tx, f.bookID, []string{"fresh", "bad\x00tag"})
	})
	if err == nil {
		t.Fatal("expected an error for an unstorable tag name")
	}
	if got := f.bookTags(t, f.bookID); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("tags = %v after a failed replacement, want [keep]", got)
	}
}
