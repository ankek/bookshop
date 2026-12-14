package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func drmFiles(t *testing.T, s *BookStore, bookID int64) map[string]domain.BookFile {
	t.Helper()
	b, err := s.ByID(context.Background(), admin(), bookID)
	if err != nil {
		t.Fatalf("load book: %v", err)
	}
	out := map[string]domain.BookFile{}
	for _, f := range b.Files {
		out[f.FileSubPath] = f
	}
	return out
}

func TestBookFileDRMPersistence(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libID, err := NewLibraryStore(pool).Create(ctx, CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := NewBookStore(pool)
	now := time.Now()
	id, err := s.InsertBook(ctx, NewBook{
		LibraryID: libID,
		Metadata:  domain.BookMetadata{Title: "drm"},
		Files: []NewFile{
			{SubPath: "locked.epub", FileName: "locked.epub", FileType: domain.FileTypeEPUB, SizeBytes: 1, ModifiedAt: now, DRMProtected: true},
			{SubPath: "open.pdf", FileName: "open.pdf", FileType: domain.FileTypePDF, SizeBytes: 1, ModifiedAt: now},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := drmFiles(t, s, id)
	if !files["locked.epub"].DRMProtected {
		t.Error("locked.epub: DRMProtected = false, want true")
	}
	if files["open.pdf"].DRMProtected {
		t.Error("open.pdf: DRMProtected = true, want false (default)")
	}
}

// Rows written before the migration keep their format and read as not DRM.
func TestMigrationDRMKeepsExistingFormats(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libID, err := NewLibraryStore(pool).Create(ctx, CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}

	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	// Leave the shared database at the latest version for later tests.
	t.Cleanup(func() { _ = goose.UpContext(context.Background(), db, "migrations") })

	if err := goose.DownToContext(ctx, db, "migrations", 7); err != nil {
		t.Fatalf("down to 7: %v", err)
	}

	var bookID int64
	if err := pool.QueryRow(ctx, `INSERT INTO books (library_id) VALUES ($1) RETURNING id`, libID).Scan(&bookID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO book_metadata (book_id, title) VALUES ($1, 'old')`, bookID); err != nil {
		t.Fatal(err)
	}
	want := map[string]domain.FileType{"a.epub": domain.FileTypeEPUB, "b.pdf": domain.FileTypePDF}
	for sub, ft := range want {
		if _, err := pool.Exec(ctx,
			`INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, size_bytes, modified_at)
			 VALUES ($1, $2, $2, $3, 1, now())`, bookID, sub, string(ft)); err != nil {
			t.Fatalf("insert at v7: %v", err)
		}
	}

	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		t.Fatalf("up to latest: %v", err)
	}

	got := drmFiles(t, NewBookStore(pool), bookID)
	if len(got) != len(want) {
		t.Fatalf("got %d files, want %d", len(got), len(want))
	}
	for sub, ft := range want {
		if got[sub].FileType != ft {
			t.Errorf("%s: file_type = %q, want %q", sub, got[sub].FileType, ft)
		}
		if got[sub].DRMProtected {
			t.Errorf("%s: DRMProtected = true, want false", sub)
		}
	}
}
