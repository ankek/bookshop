package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// opdsFixture is two users and two libraries. U1 is assigned L1 only.
//
// L1: "A" (epub), "B" (epub+pdf), "C" (fb2, file missing), "Gone" (epub, soft-deleted).
// L2: "D" (epub), "E" (cbx), "F" (pdf).
type opdsFixture struct {
	pool    *pgxpool.Pool
	books   *BookStore
	catalog *CatalogStore
	l1, l2  int64
	u1      *domain.User
	adm     *domain.User
	l1Books map[string]int64
	l2Books map[string]int64
}

func newOPDSFixture(t *testing.T) *opdsFixture {
	t.Helper()
	pool := TestPool(t)
	ctx := context.Background()
	books := NewBookStore(pool)

	f := &opdsFixture{
		pool: pool, books: books, catalog: NewCatalogStore(pool),
		l1: insertLibrary(t, pool, "L1"), l2: insertLibrary(t, pool, "L2"),
		l1Books: map[string]int64{}, l2Books: map[string]int64{},
	}

	uid := opdsTestUser(t, pool, "u1")
	if _, err := pool.Exec(ctx,
		`INSERT INTO user_libraries (user_id, library_id) VALUES ($1, $2)`, uid, f.l1); err != nil {
		t.Fatal(err)
	}
	f.u1 = &domain.User{ID: uid, Username: "u1", LibraryIDs: []int64{f.l1}}
	f.adm = &domain.User{ID: opdsTestUser(t, pool, "root"), Username: "root", Admin: true}

	f.l1Books["A"] = seedBook(t, books, f.l1, "A")
	f.l1Books["B"] = seedBook(t, books, f.l1, "B", withFile("B.pdf", domain.FileTypePDF))
	f.l1Books["C"] = seedBook(t, books, f.l1, "C", func(b *NewBook) {
		b.Files[0].SubPath, b.Files[0].FileName, b.Files[0].FileType = "C.fb2", "C.fb2", domain.FileTypeFB2
	})
	f.l1Books["Gone"] = seedBook(t, books, f.l1, "Gone")
	f.l2Books["D"] = seedBook(t, books, f.l2, "D")
	f.l2Books["E"] = seedBook(t, books, f.l2, "E", func(b *NewBook) {
		b.Files[0].SubPath, b.Files[0].FileName, b.Files[0].FileType = "E.cbz", "E.cbz", domain.FileTypeCBX
	})
	f.l2Books["F"] = seedBook(t, books, f.l2, "F", func(b *NewBook) {
		b.Files[0].SubPath, b.Files[0].FileName, b.Files[0].FileType = "F.pdf", "F.pdf", domain.FileTypePDF
	})

	if _, err := pool.Exec(ctx, `UPDATE book_files SET missing = true WHERE book_id = $1`, f.l1Books["C"]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, f.l1Books["Gone"]); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *opdsFixture) setUpdatedAt(t *testing.T, id int64, at time.Time) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE books SET updated_at = $2 WHERE id = $1`, id, at); err != nil {
		t.Fatal(err)
	}
}

func TestOPDSReadsRandomStaysInVisibleLibraries(t *testing.T) {
	f := newOPDSFixture(t)
	ctx := context.Background()
	hidden := map[int64]bool{f.l1Books["Gone"]: true}
	for _, id := range f.l2Books {
		hidden[id] = true
	}

	for i := range 100 {
		got, err := f.books.Random(ctx, f.u1, 2)
		if err != nil {
			t.Fatalf("draw %d: %v", i, err)
		}
		if len(got) == 0 || len(got) > 2 {
			t.Fatalf("draw %d returned %d books, want 1..2", i, len(got))
		}
		for _, b := range got {
			if b.LibraryID != f.l1 || hidden[b.ID] {
				t.Fatalf("draw %d leaked book %d (library %d, deleted or L2)", i, b.ID, b.LibraryID)
			}
		}
	}
}

func TestOPDSReadsRandomRespectsLimitAndAdminSeesBoth(t *testing.T) {
	f := newOPDSFixture(t)
	ctx := context.Background()

	seen := map[int64]bool{}
	for i := range 100 {
		got, err := f.books.Random(ctx, f.adm, 3)
		if err != nil {
			t.Fatalf("draw %d: %v", i, err)
		}
		if len(got) > 3 {
			t.Fatalf("draw %d returned %d books, limit 3", i, len(got))
		}
		for _, b := range got {
			if b.ID == f.l1Books["Gone"] {
				t.Fatalf("draw %d returned the deleted book", i)
			}
			seen[b.LibraryID] = true
		}
	}
	if !seen[f.l1] || !seen[f.l2] {
		t.Errorf("administrator draws covered libraries %v, want both", seen)
	}

	all, err := f.books.Random(ctx, f.adm, 50)
	if err != nil {
		t.Fatal(err)
	}
	// Visible to the administrator: A, B, C (only a missing file) and D, E, F; Gone is deleted.
	if len(all) != 6 {
		t.Errorf("limit above the visible total returned %d books, want 6", len(all))
	}
}

func TestOPDSReadsLibrariesListsAssignedOnly(t *testing.T) {
	f := newOPDSFixture(t)
	ctx := context.Background()

	got, err := f.catalog.Libraries(ctx, f.u1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != f.l1 || got[0].Name != "L1" {
		t.Fatalf("U1 libraries = %+v, want only L1", got)
	}
	if got[0].BookCount != 3 {
		t.Errorf("L1 count for U1 = %d, want 3 (deleted book excluded)", got[0].BookCount)
	}

	all, err := f.catalog.Libraries(ctx, f.adm)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[int64]int64{}
	for _, l := range all {
		counts[l.ID] = l.BookCount
	}
	if len(all) != 2 || counts[f.l1] != 3 || counts[f.l2] != 3 {
		t.Errorf("administrator libraries = %+v, want L1=3 and L2=3", all)
	}
}

func TestOPDSReadsFormatsIgnoreMissingFilesAndInvisibleBooks(t *testing.T) {
	f := newOPDSFixture(t)
	ctx := context.Background()

	toMap := func(in []FormatCount) map[domain.FileType]int64 {
		m := map[domain.FileType]int64{}
		for _, c := range in {
			m[c.Format] = c.BookCount
		}
		return m
	}

	got, err := f.catalog.Formats(ctx, f.u1)
	if err != nil {
		t.Fatal(err)
	}
	// A, B epub; B pdf. C's fb2 file is missing, Gone is deleted, L2 is unassigned.
	want := map[domain.FileType]int64{domain.FileTypeEPUB: 2, domain.FileTypePDF: 1}
	if m := toMap(got); len(m) != len(want) || m[domain.FileTypeEPUB] != 2 || m[domain.FileTypePDF] != 1 {
		t.Errorf("U1 formats = %+v, want %v", got, want)
	}

	all, err := f.catalog.Formats(ctx, f.adm)
	if err != nil {
		t.Fatal(err)
	}
	m := toMap(all)
	if len(m) != 3 || m[domain.FileTypeEPUB] != 3 || m[domain.FileTypePDF] != 2 || m[domain.FileTypeCBX] != 1 {
		t.Errorf("administrator formats = %+v, want EPUB=3 PDF=2 CBX=1", all)
	}
}

func TestOPDSReadsLatestUpdateIsMaxVisibleUpdatedAt(t *testing.T) {
	f := newOPDSFixture(t)
	ctx := context.Background()
	base := time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

	f.setUpdatedAt(t, f.l1Books["A"], base)
	f.setUpdatedAt(t, f.l1Books["B"], base.Add(1*time.Hour))
	f.setUpdatedAt(t, f.l1Books["C"], base.Add(2*time.Hour))
	f.setUpdatedAt(t, f.l1Books["Gone"], base.Add(5*time.Hour))
	f.setUpdatedAt(t, f.l2Books["D"], base.Add(3*time.Hour))
	f.setUpdatedAt(t, f.l2Books["E"], base.Add(4*time.Hour))
	f.setUpdatedAt(t, f.l2Books["F"], base.Add(-time.Hour))

	got, err := f.catalog.LatestUpdate(ctx, f.u1)
	if err != nil {
		t.Fatal(err)
	}
	if want := base.Add(2 * time.Hour); !got.Equal(want) {
		t.Errorf("U1 latest update = %v, want %v (no L2, no deleted)", got, want)
	}

	got, err = f.catalog.LatestUpdate(ctx, f.adm)
	if err != nil {
		t.Fatal(err)
	}
	if want := base.Add(4 * time.Hour); !got.Equal(want) {
		t.Errorf("administrator latest update = %v, want %v (deleted excluded)", got, want)
	}
}

func TestOPDSReadsLatestUpdateIsEpochWithoutBooks(t *testing.T) {
	pool := TestPool(t)
	catalog := NewCatalogStore(pool)

	got, err := catalog.LatestUpdate(context.Background(), &domain.User{ID: 9, Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(time.Unix(0, 0)) {
		t.Errorf("latest update with no books = %v, want the Unix epoch", got)
	}
}

// opdsTestUser inserts a bare account for the OPDS read fixtures.
func opdsTestUser(t *testing.T, pool *pgxpool.Pool, username string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO users (username, password_hash) VALUES ($1, 'hash') RETURNING id`,
		username).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
