package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// seedBook writes one book with metadata, authors, and one file.
func seedBook(t *testing.T, s *BookStore, libraryID int64, title string, opts ...func(*NewBook)) int64 {
	t.Helper()

	b := NewBook{
		LibraryID: libraryID,
		Metadata:  domain.BookMetadata{Title: title},
		Files: []NewFile{{
			SubPath: title + ".epub", FileName: title + ".epub",
			FileType: domain.FileTypeEPUB, SizeBytes: 100, ModifiedAt: time.Now(),
		}},
	}
	for _, opt := range opts {
		opt(&b)
	}

	id, err := s.InsertBook(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func withAuthors(names ...string) func(*NewBook) {
	return func(b *NewBook) { b.Authors = names }
}

func withSeries(name string, number float64) func(*NewBook) {
	return func(b *NewBook) {
		b.Metadata.SeriesName = &name
		b.Metadata.SeriesNumber = &number
	}
}

func withLanguage(lang string) func(*NewBook) {
	return func(b *NewBook) { b.Metadata.Language = &lang }
}

func withFile(subPath string, t domain.FileType) func(*NewBook) {
	return func(b *NewBook) {
		b.Files = append(b.Files, NewFile{
			SubPath: subPath, FileName: subPath, FileType: t,
			SizeBytes: 200, ModifiedAt: time.Now(),
		})
	}
}

func admin() *domain.User { return &domain.User{ID: 1, Username: "admin", Admin: true} }

func reader(libraryIDs ...int64) *domain.User {
	return &domain.User{ID: 2, Username: "reader", LibraryIDs: libraryIDs}
}

func titles(books []*domain.Book) []string {
	out := make([]string, 0, len(books))
	for _, b := range books {
		out = append(out, b.Metadata.Title)
	}
	return out
}

func newBookFixture(t *testing.T) (*BookStore, *pgxpool.Pool, int64) {
	t.Helper()
	pool := TestPool(t)
	return NewBookStore(pool), pool, insertLibrary(t, pool, "Fiction")
}

// A user cannot see, search, or address a book in a library they were not
// granted (input.md §2B). The restriction lives in the query, so no call site
// can forget it.
func TestListIsScopedToAssignedLibraries(t *testing.T) {
	books, pool, fiction := newBookFixture(t)
	scifi := insertLibrary(t, pool, "SciFi")
	ctx := context.Background()

	seedBook(t, books, fiction, "Fiction Book")
	seedBook(t, books, scifi, "SciFi Book")

	got, total, err := books.List(ctx, reader(fiction), BookFilter{}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(got) != 1 || got[0].Metadata.Title != "Fiction Book" {
		t.Fatalf("assigned-library scope leaked: total=%d titles=%v", total, titles(got))
	}

	all, _, err := books.List(ctx, admin(), BookFilter{}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("administrator sees %d books, want 2", len(all))
	}
}

// Asking for a library the caller was not granted must return nothing, not
// that library's books.
func TestListRejectsUnassignedLibraryFilter(t *testing.T) {
	books, pool, fiction := newBookFixture(t)
	scifi := insertLibrary(t, pool, "SciFi")

	seedBook(t, books, scifi, "SciFi Book")

	got, _, err := books.List(context.Background(), reader(fiction),
		BookFilter{LibraryIDs: []int64{scifi}}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("filtering by an unassigned library returned %v", titles(got))
	}
}

// A soft-deleted book is hidden from every read path.
func TestListHidesSoftDeletedBooks(t *testing.T) {
	books, _, lib := newBookFixture(t)
	ctx := context.Background()

	id := seedBook(t, books, lib, "Gone")
	seedBook(t, books, lib, "Here")

	if _, err := books.SoftDeleteBook(ctx, id); err != nil {
		t.Fatal(err)
	}

	got, total, err := books.List(ctx, admin(), BookFilter{}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(got) != 1 || got[0].Metadata.Title != "Here" {
		t.Fatalf("soft-deleted book still listed: %v", titles(got))
	}

	if _, err := books.ByID(ctx, admin(), id); err == nil {
		t.Error("ByID returned a soft-deleted book")
	}
}

// Joining across the multi-valued author association multiplies rows. Without
// DISTINCT the total is wrong for every book with two authors, and the client
// paginates against a number that does not exist.
func TestPaginationCountsBooksNotJoinedRows(t *testing.T) {
	books, _, lib := newBookFixture(t)

	seedBook(t, books, lib, "Good Omens", withAuthors("Terry Pratchett", "Neil Gaiman"))
	seedBook(t, books, lib, "Solo", withAuthors("One Author"))

	got, total, err := books.List(context.Background(), admin(),
		BookFilter{Authors: []string{"Terry Pratchett", "Neil Gaiman", "One Author"}},
		"lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Errorf("totalElements = %d, want 2 — the join multiplied rows", total)
	}
	if len(got) != 2 {
		t.Errorf("content = %v, want two distinct books", titles(got))
	}
}

// Author matching is case-insensitive, as it was under MariaDB.
func TestAuthorFilterIsCaseInsensitive(t *testing.T) {
	books, _, lib := newBookFixture(t)

	seedBook(t, books, lib, "Dune", withAuthors("Frank Herbert"))

	got, _, err := books.List(context.Background(), admin(),
		BookFilter{Authors: []string{"frank HERBERT"}}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("mixed-case author filter found %v, want Dune", titles(got))
	}
}

// Multi-valued parameters are ORed within a kind and ANDed across kinds, which
// is what makes the filter sidebar behave the way users expect.
func TestFiltersAreOrWithinAKindAndAndAcross(t *testing.T) {
	books, _, lib := newBookFixture(t)
	ctx := context.Background()

	seedBook(t, books, lib, "English Dune", withSeries("Dune", 1), withLanguage("en"))
	seedBook(t, books, lib, "French Dune", withSeries("Dune", 2), withLanguage("fr"))
	seedBook(t, books, lib, "English Other", withSeries("Other", 1), withLanguage("en"))

	both, _, err := books.List(ctx, admin(),
		BookFilter{Languages: []string{"en", "fr"}}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(both) != 3 {
		t.Errorf("two languages returned %v, want all three books (OR within a kind)", titles(both))
	}

	narrowed, _, err := books.List(ctx, admin(),
		BookFilter{Series: []string{"Dune"}, Languages: []string{"en"}}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(narrowed) != 1 || narrowed[0].Metadata.Title != "English Dune" {
		t.Errorf("series plus language returned %v, want just English Dune (AND across kinds)", titles(narrowed))
	}
}

func TestFormatFilterMatchesAnyOfABooksFiles(t *testing.T) {
	books, _, lib := newBookFixture(t)

	seedBook(t, books, lib, "Both", withFile("Both.pdf", domain.FileTypePDF))
	seedBook(t, books, lib, "EpubOnly")

	got, _, err := books.List(context.Background(), admin(),
		BookFilter{Formats: []domain.FileType{domain.FileTypePDF}}, "lower(m.title)", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Metadata.Title != "Both" {
		t.Fatalf("format filter returned %v, want the book with a PDF", titles(got))
	}
}

// Search runs over the generated tsvector, and additionally over author names,
// which live in their own table and are therefore not in the vector.
func TestSearchCoversTitleSeriesAndAuthors(t *testing.T) {
	books, _, lib := newBookFixture(t)
	ctx := context.Background()

	seedBook(t, books, lib, "Dune", withAuthors("Frank Herbert"), withSeries("Dune Chronicles", 1))
	seedBook(t, books, lib, "Neuromancer", withAuthors("William Gibson"))

	for _, tc := range []struct{ query, want string }{
		{"Dune", "Dune"},
		{"Chronicles", "Dune"},
		{"Gibson", "Neuromancer"},
		{"gibson", "Neuromancer"},
	} {
		got, _, err := books.List(ctx, admin(), BookFilter{Search: tc.query}, "lower(m.title)", 20, 0)
		if err != nil {
			t.Fatalf("search %q: %v", tc.query, err)
		}
		if len(got) != 1 || got[0].Metadata.Title != tc.want {
			t.Errorf("search %q returned %v, want %q", tc.query, titles(got), tc.want)
		}
	}
}

func TestSortIsAppliedAndPaged(t *testing.T) {
	books, _, lib := newBookFixture(t)
	ctx := context.Background()

	for _, title := range []string{"Charlie", "alpha", "Bravo"} {
		seedBook(t, books, lib, title)
	}

	got, total, err := books.List(ctx, admin(), BookFilter{}, "lower(m.title) DESC", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("totalElements = %d, want 3", total)
	}
	if want := []string{"Charlie", "Bravo"}; !equal(titles(got), want) {
		t.Errorf("first page = %v, want %v", titles(got), want)
	}

	second, _, err := books.List(ctx, admin(), BookFilter{}, "lower(m.title) DESC", 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"alpha"}; !equal(titles(second), want) {
		t.Errorf("second page = %v, want %v", titles(second), want)
	}
}

// A file marked missing is not on disk; serving it would fail from the
// filesystem, so it is not offered.
func TestMissingFilesAreNotServedOrListed(t *testing.T) {
	books, pool, lib := newBookFixture(t)
	ctx := context.Background()

	id := seedBook(t, books, lib, "Dune", withFile("Dune.pdf", domain.FileTypePDF))

	book, err := books.ByID(ctx, admin(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Files) != 2 {
		t.Fatalf("book has %d files, want 2", len(book.Files))
	}

	var pdfID int64
	if err := pool.QueryRow(ctx,
		`SELECT id FROM book_files WHERE book_id = $1 AND file_type = 'PDF'`, id).Scan(&pdfID); err != nil {
		t.Fatal(err)
	}
	if err := books.MarkFilesMissing(ctx, []int64{pdfID}); err != nil {
		t.Fatal(err)
	}

	book, err = books.ByID(ctx, admin(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Files) != 1 || book.Files[0].FileType != domain.FileTypeEPUB {
		t.Errorf("missing file still listed: %+v", book.Files)
	}

	if _, err := books.FileByID(ctx, admin(), id, pdfID); err == nil {
		t.Error("FileByID served a file marked missing")
	}
}

func TestUpsertCoverRecordsHashAndTimestamp(t *testing.T) {
	books, _, lib := newBookFixture(t)
	ctx := context.Background()

	id := seedBook(t, books, lib, "Dune")

	if err := books.UpsertCover(ctx, id, "abc123", 120, 180); err != nil {
		t.Fatal(err)
	}

	hash, err := books.CoverHash(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if hash != "abc123" {
		t.Errorf("cover hash = %q, want abc123", hash)
	}

	book, err := books.ByID(ctx, admin(), id)
	if err != nil {
		t.Fatal(err)
	}
	if book.Metadata.CoverUpdatedAt == nil {
		t.Error("coverUpdatedAt is null after a cover was stored")
	}

	// Re-storing replaces rather than failing on the primary key.
	if err := books.UpsertCover(ctx, id, "def456", 10, 10); err != nil {
		t.Fatal(err)
	}
	if hash, _ := books.CoverHash(ctx, id); hash != "def456" {
		t.Errorf("cover hash = %q after replacement, want def456", hash)
	}
}

func TestCoverHashIsEmptyWhenThereIsNoCover(t *testing.T) {
	books, _, lib := newBookFixture(t)

	id := seedBook(t, books, lib, "Dune")

	hash, err := books.CoverHash(context.Background(), id)
	if err != nil {
		t.Fatalf("CoverHash on a book with no cover: %v", err)
	}
	if hash != "" {
		t.Errorf("hash = %q, want empty", hash)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func insertReadStatusUser(t *testing.T, pool *pgxpool.Pool, name string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO users (username, password_hash) VALUES ($1, 'hash') RETURNING id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func setReadStatus(t *testing.T, pool *pgxpool.Pool, userID, bookID int64, status string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO user_book_status (user_id, book_id, status) VALUES ($1, $2, $3)`,
		userID, bookID, status); err != nil {
		t.Fatal(err)
	}
}

func TestBooksQueryReadStatusFilter(t *testing.T) {
	books, pool, lib := newBookFixture(t)
	ctx := context.Background()

	alice := &domain.User{ID: insertReadStatusUser(t, pool, "alice"), Admin: true}
	bob := &domain.User{ID: insertReadStatusUser(t, pool, "bob"), Admin: true}

	dune := seedBook(t, books, lib, "Dune", withAuthors("Frank Herbert", "Co Author"), withSeries("Dune", 1))
	messiah := seedBook(t, books, lib, "Dune Messiah", withAuthors("Frank Herbert"), withSeries("Dune", 2))
	seedBook(t, books, lib, "Neuromancer", withAuthors("William Gibson"))
	setReadStatus(t, pool, alice.ID, dune, "READ")
	setReadStatus(t, pool, alice.ID, messiah, "READING")
	setReadStatus(t, pool, bob.ID, messiah, "READ")

	list := func(u *domain.User, f BookFilter) ([]string, int64) {
		t.Helper()
		got, total, err := books.List(ctx, u, f, "lower(m.title)", 20, 0)
		if err != nil {
			t.Fatal(err)
		}
		return titles(got), total
	}

	tests := []struct {
		name string
		user *domain.User
		f    BookFilter
		want []string
	}{
		{"read", alice, BookFilter{ReadStatus: []string{"READ"}}, []string{"Dune"}},
		{"unread includes books with no row", alice, BookFilter{ReadStatus: []string{"UNREAD"}}, []string{"Neuromancer"}},
		{"repeatable values are ORed", alice, BookFilter{ReadStatus: []string{"READING", "READ"}}, []string{"Dune", "Dune Messiah"}},
		{"another user's status is not visible", bob, BookFilter{ReadStatus: []string{"READ"}}, []string{"Dune Messiah"}},
		{"unread for a user with other rows", bob, BookFilter{ReadStatus: []string{"UNREAD"}}, []string{"Dune", "Neuromancer"}},
		{"author books (two authors, no duplicates)", alice, BookFilter{Authors: []string{"Frank Herbert"}, ReadStatus: []string{"READ", "READING"}}, []string{"Dune", "Dune Messiah"}},
		{"series books", alice, BookFilter{Series: []string{"Dune"}, ReadStatus: []string{"READING"}}, []string{"Dune Messiah"}},
		{"search", alice, BookFilter{Search: "dune", ReadStatus: []string{"READ"}}, []string{"Dune"}},
		{"no filter returns all", alice, BookFilter{}, []string{"Dune", "Dune Messiah", "Neuromancer"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, total := list(tc.user, tc.f)
			if !equal(got, tc.want) || total != int64(len(tc.want)) {
				t.Fatalf("got %v (total %d), want %v", got, total, tc.want)
			}
		})
	}
}

func setMatchScore(t *testing.T, pool *pgxpool.Pool, bookID int64, score int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE book_metadata SET match_score = $2 WHERE book_id = $1`, bookID, score); err != nil {
		t.Fatal(err)
	}
}

// T029 (FR-019): sort by match score puts never-enriched books last in both
// directions; the max filter excludes them and is inclusive.
func TestBooksQueryMatchScoreSortAndFilter(t *testing.T) {
	books, pool, lib := newBookFixture(t)
	ctx := context.Background()

	setMatchScore(t, pool, seedBook(t, books, lib, "Low"), 20)
	setMatchScore(t, pool, seedBook(t, books, lib, "Mid"), 60)
	setMatchScore(t, pool, seedBook(t, books, lib, "High"), 95)
	seedBook(t, books, lib, "Never")

	list := func(orderBy string, f BookFilter) ([]string, int64) {
		t.Helper()
		got, total, err := books.List(ctx, admin(), f, orderBy, 20, 0)
		if err != nil {
			t.Fatal(err)
		}
		return titles(got), total
	}
	ten := func(n int) *int { return &n }

	tests := []struct {
		name    string
		orderBy string
		f       BookFilter
		want    []string
	}{
		{"asc nulls last", BookSortFields["metadataMatchScore"] + " ASC", BookFilter{}, []string{"Low", "Mid", "High", "Never"}},
		{"desc nulls last", BookSortFields["metadataMatchScore"] + " DESC", BookFilter{}, []string{"High", "Mid", "Low", "Never"}},
		{"max is inclusive and excludes never-enriched", "lower(m.title) ASC", BookFilter{MatchScoreMax: ten(60)}, []string{"Low", "Mid"}},
		{"max 0 matches nothing here", "lower(m.title) ASC", BookFilter{MatchScoreMax: ten(0)}, []string{}},
		{"max 100 still excludes never-enriched", "lower(m.title) ASC", BookFilter{MatchScoreMax: ten(100)}, []string{"High", "Low", "Mid"}},
		{"filter and sort combine", BookSortFields["metadataMatchScore"] + " DESC", BookFilter{MatchScoreMax: ten(60)}, []string{"Mid", "Low"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, total := list(tc.orderBy, tc.f)
			if !equal(got, tc.want) || total != int64(len(tc.want)) {
				t.Fatalf("got %v (total %d), want %v", got, total, tc.want)
			}
		})
	}
}

// T029 (NFR-01): the sort and the filter are served by the partial index
// book_metadata_match_score_idx. The shared test database accumulates rows from
// other tests and the planner's choice on a small table is legitimately
// stats-dependent (merge join over the pkeys, or book_metadata_title_lower_idx
// for the title ordering), so the plan is made deterministic: both tables are
// analyzed, seqscan and the merge/hash joins are disabled, and for the
// title-ordered case the competing title index is dropped. All of it happens
// inside a transaction that is rolled back.
func TestBooksQueryMatchScoreUsesPartialIndex(t *testing.T) {
	books, pool, lib := newBookFixture(t)
	ctx := context.Background()

	for i := range 30 {
		id := seedBook(t, books, lib, fmt.Sprintf("Book %02d", i))
		if i%3 != 0 {
			setMatchScore(t, pool, id, i)
		}
	}

	max := 50
	cases := []struct {
		name         string
		f            BookFilter
		orderBy      string
		dropTitleIdx bool
	}{
		// Order by title: the title index is a valid alternative on a small
		// table, so it is removed to prove the partial index serves the filter.
		{"filter", BookFilter{MatchScoreMax: &max}, "lower(m.title) ASC", true},
		// The partial index matches both predicate and order.
		{"filter and sort", BookFilter{MatchScoreMax: &max}, BookSortFields["metadataMatchScore"] + " ASC", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, idSQL, _, args := buildListSQL(admin(), tc.f, tc.orderBy, 20, 0)

			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			setup := []string{
				`SET LOCAL enable_seqscan = off`,
				`SET LOCAL enable_mergejoin = off`,
				`SET LOCAL enable_hashjoin = off`,
			}
			if tc.dropTitleIdx {
				setup = append(setup, `DROP INDEX book_metadata_title_lower_idx`)
			}
			setup = append(setup, `ANALYZE books`, `ANALYZE book_metadata`)
			for _, q := range setup {
				if _, err := tx.Exec(ctx, q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			rows, err := tx.Query(ctx, `EXPLAIN `+idSQL, args...)
			if err != nil {
				t.Fatal(err)
			}
			var plan strings.Builder
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				plan.WriteString(line + "\n")
			}
			rows.Close()
			if !strings.Contains(plan.String(), "book_metadata_match_score_idx") {
				t.Fatalf("plan does not use the partial index:\n%s", plan.String())
			}
		})
	}
}
