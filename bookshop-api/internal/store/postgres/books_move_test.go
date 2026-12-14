package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func TestMoveFileKeepsIdentityAndClearsMissing(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libID, err := NewLibraryStore(pool).Create(ctx, CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := NewBookStore(pool)
	now := time.Now().UTC()
	nf := func(sub, name string) NewFile {
		return NewFile{SubPath: sub, FileName: name, FileType: domain.FileTypeEPUB, SizeBytes: 5, ModifiedAt: now}
	}
	id, err := s.InsertBook(ctx, NewBook{LibraryID: libID, Metadata: domain.BookMetadata{Title: "t"},
		Files: []NewFile{nf("a/one.epub", "one.epub"), nf("a/two.epub", "two.epub")}})
	if err != nil {
		t.Fatal(err)
	}
	ex, _ := s.ExistingFiles(ctx, libID)
	one := ex[domain.FileKey{SubPath: "a/one.epub"}]
	if err := s.MarkFilesMissing(ctx, []int64{one.FileID}); err != nil {
		t.Fatal(err)
	}

	moved := nf("b/uno.epub", "uno.epub")
	moved.SizeBytes = 9
	if err := s.MoveFile(ctx, one.FileID, moved); err != nil {
		t.Fatal(err)
	}
	ex, _ = s.ExistingFiles(ctx, libID)
	if _, still := ex[domain.FileKey{SubPath: "a/one.epub"}]; still {
		t.Fatal("old path still present")
	}
	got := ex[domain.FileKey{SubPath: "b/uno.epub"}]
	if got.FileID != one.FileID || got.BookID != id || got.Missing || got.Size != 9 {
		t.Fatalf("moved row = %+v, want same file/book ids, not missing, size 9", got)
	}

	// Unique-path semantics: moving onto another row's path is rejected and
	// changes nothing.
	if err := s.MoveFile(ctx, one.FileID, nf("a/two.epub", "two.epub")); err == nil {
		t.Fatal("move onto an existing path must fail")
	}
	ex, _ = s.ExistingFiles(ctx, libID)
	if ex[domain.FileKey{SubPath: "b/uno.epub"}].FileID != one.FileID {
		t.Fatal("failed move altered the row")
	}

	if err := s.MoveFile(ctx, 999999, nf("c.epub", "c.epub")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown file: err = %v, want ErrNotFound", err)
	}
}
