package postgres

import (
	"context"
	"errors"
	"testing"
)

func newCatalogFixture(t *testing.T) (*CatalogStore, *BookStore, int64) {
	t.Helper()
	books, pool, lib := newBookFixture(t)
	return NewCatalogStore(pool), books, lib
}

// An author whose every book lives in a library the caller was not granted
// must not appear at all: otherwise the author list becomes a directory of
// what the user is not allowed to read.
func TestAuthorsAreScopedToVisibleBooks(t *testing.T) {
	catalog, books, fiction := newCatalogFixture(t)
	ctx := context.Background()

	seedBook(t, books, fiction, "Dune", withAuthors("Frank Herbert"))

	visible, total, err := catalog.Authors(ctx, admin(), "", "lower(a.name)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(visible) != 1 || visible[0].Name != "Frank Herbert" {
		t.Fatalf("administrator sees %+v, want Frank Herbert", visible)
	}
	if visible[0].BookCount != 1 {
		t.Errorf("bookCount = %d, want 1", visible[0].BookCount)
	}

	hidden, total, err := catalog.Authors(ctx, reader(), "", "lower(a.name)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(hidden) != 0 {
		t.Fatalf("unassigned user sees %+v, want nothing", hidden)
	}
}

func TestAuthorByIDIsScopedToo(t *testing.T) {
	catalog, books, fiction := newCatalogFixture(t)
	ctx := context.Background()

	seedBook(t, books, fiction, "Dune", withAuthors("Frank Herbert"))

	found, _, err := catalog.Authors(ctx, admin(), "", "lower(a.name)", 20, 0)
	if err != nil || len(found) != 1 {
		t.Fatalf("setup: %v %+v", err, found)
	}

	if _, err := catalog.AuthorByID(ctx, admin(), found[0].ID); err != nil {
		t.Errorf("administrator: %v", err)
	}
	if _, err := catalog.AuthorByID(ctx, reader(), found[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("unassigned user got %v, want ErrNotFound", err)
	}
}

// Series grouping is case-insensitive because MariaDB's was: without it "Dune"
// and "dune" become two series and every user's series view splits in half.
func TestSeriesGroupsCaseInsensitively(t *testing.T) {
	catalog, books, lib := newCatalogFixture(t)
	ctx := context.Background()

	seedBook(t, books, lib, "One", withSeries("Dune", 1))
	seedBook(t, books, lib, "Two", withSeries("dune", 2))
	seedBook(t, books, lib, "Three", withSeries("DUNE", 3))

	list, total, err := catalog.SeriesList(ctx, admin(), "", SeriesSortFields["name"], 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(list) != 1 {
		t.Fatalf("series list = %+v, want one entry", list)
	}
	if list[0].BookCount != 3 {
		t.Errorf("bookCount = %d, want 3", list[0].BookCount)
	}
}

func TestSeriesByNameMatchesCaseInsensitively(t *testing.T) {
	catalog, books, lib := newCatalogFixture(t)
	ctx := context.Background()

	seedBook(t, books, lib, "One", withSeries("Dune Chronicles", 1))

	got, err := catalog.SeriesByName(ctx, admin(), "dUnE cHrOnIcLeS")
	if err != nil {
		t.Fatalf("mixed-case series lookup failed: %v", err)
	}
	if got.BookCount != 1 {
		t.Errorf("bookCount = %d, want 1", got.BookCount)
	}

	if _, err := catalog.SeriesByName(ctx, admin(), "Nonexistent"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown series returned %v, want ErrNotFound", err)
	}
}

// Books with no series must not produce a phantom entry keyed on null.
func TestSeriesListSkipsBooksWithoutASeries(t *testing.T) {
	catalog, books, lib := newCatalogFixture(t)

	seedBook(t, books, lib, "Standalone")

	list, total, err := catalog.SeriesList(context.Background(), admin(), "",
		SeriesSortFields["name"], 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(list) != 0 {
		t.Fatalf("series list = %+v, want nothing", list)
	}
}

func TestSeriesSortByBookCount(t *testing.T) {
	catalog, books, lib := newCatalogFixture(t)

	seedBook(t, books, lib, "Alpha One", withSeries("Alpha", 1))
	seedBook(t, books, lib, "Beta One", withSeries("Beta", 1))
	seedBook(t, books, lib, "Beta Two", withSeries("Beta", 2))

	list, _, err := catalog.SeriesList(context.Background(), admin(), "",
		SeriesSortFields["bookCount"]+" DESC", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "Beta" {
		t.Fatalf("series by descending book count = %+v, want Beta first", list)
	}
}
