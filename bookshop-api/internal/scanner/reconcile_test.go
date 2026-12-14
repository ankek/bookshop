package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func created(p string) FileChange { return FileChange{Kind: ChangeCreated, SubPath: p} }
func deleted(p string) FileChange { return FileChange{Kind: ChangeDeleted, SubPath: p} }

func TestReconcileChangesCreatesBookAndEmitsAdd(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ev := &recEvents{}
	s.Events = ev
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeEPUB(t, root, "fiction/Other.epub", "Other") // not in the change set
	writeFile(t, root, "fiction/cover.jpg", "x")

	res, err := s.ReconcileChanges(ctx, lib, []FileChange{
		created("fiction/Dune.epub"), created("fiction/cover.jpg"), created("fiction/Dune.epub"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.BooksCreated != 1 || res.FilesFound != 1 {
		t.Fatalf("result = %+v, want 1 book from 1 file", res)
	}
	existing, _ := books.ExistingFiles(ctx, lib.ID)
	if len(existing) != 1 {
		t.Fatalf("only the changed file may be indexed, got %v", existing)
	}
	id := existing[domain.FileKey{SubPath: "fiction/Dune.epub"}].BookID
	if !slices.Equal(flat(ev.added), []int64{id}) {
		t.Fatalf("added = %v, want [%d] exactly once", ev.added, id)
	}
}

func TestReconcileChangesAttachesToExistingBook(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ev := &recEvents{}
	s.Events = ev
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	existing, _ := books.ExistingFiles(ctx, lib.ID)
	dune := existing[domain.FileKey{SubPath: "fiction/Dune.epub"}].BookID
	ev.added = nil

	writeFile(t, root, "fiction/Dune.pdf", "%PDF-1.4 fake")
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{created("fiction/Dune.pdf")})
	if err != nil {
		t.Fatal(err)
	}
	if res.BooksCreated != 0 || res.FilesAttached != 1 {
		t.Fatalf("result = %+v, want attach not create", res)
	}
	existing, _ = books.ExistingFiles(ctx, lib.ID)
	if existing[domain.FileKey{SubPath: "fiction/Dune.pdf"}].BookID != dune {
		t.Fatalf("pdf attached to book %d, want %d", existing[domain.FileKey{SubPath: "fiction/Dune.pdf"}].BookID, dune)
	}
	if !slices.Equal(flat(ev.updated), []int64{dune}) || len(ev.updated) != 1 || len(ev.added) != 0 {
		t.Fatalf("want one update for %d, got updated=%v added=%v", dune, ev.updated, ev.added)
	}
}

func TestReconcileChangesDeleteMissingHideAndRestore(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ev := &recEvents{}
	s.Events = ev
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeFile(t, root, "fiction/Dune.pdf", "%PDF-1.4 fake")
	writeEPUB(t, root, "fiction/Messiah.epub", "Messiah")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	existing, _ := books.ExistingFiles(ctx, lib.ID)
	dune, messiah := existing[domain.FileKey{SubPath: "fiction/Dune.epub"}].BookID, existing[domain.FileKey{SubPath: "fiction/Messiah.epub"}].BookID
	ev.added, ev.updated = nil, nil

	// Lose one of two Dune files: flagged missing, book stays visible.
	os.Remove(filepath.Join(root, "fiction/Dune.pdf"))
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{deleted("fiction/Dune.pdf")})
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesRemoved != 1 || res.BooksRemoved != 0 || len(ev.removed) != 0 {
		t.Fatalf("partial delete: %+v removed=%v", res, ev.removed)
	}
	existing, _ = books.ExistingFiles(ctx, lib.ID)
	if !existing[domain.FileKey{SubPath: "fiction/Dune.pdf"}].Missing || existing[domain.FileKey{SubPath: "fiction/Dune.epub"}].Deleted {
		t.Fatalf("pdf should be missing, book visible: %+v", existing)
	}

	// Lose all of Messiah: hidden, one remove event.
	os.Remove(filepath.Join(root, "fiction/Messiah.epub"))
	res, err = s.ReconcileChanges(ctx, lib, []FileChange{deleted("fiction/Messiah.epub")})
	if err != nil {
		t.Fatal(err)
	}
	if res.BooksRemoved != 1 || !slices.Equal(flat(ev.removed), []int64{messiah}) {
		t.Fatalf("hide: %+v removed=%v", res, ev.removed)
	}

	// A stale delete for a file that exists again changes nothing.
	if _, err := s.ReconcileChanges(ctx, lib, []FileChange{deleted("fiction/Dune.epub")}); err != nil {
		t.Fatal(err)
	}
	existing, _ = books.ExistingFiles(ctx, lib.ID)
	if existing[domain.FileKey{SubPath: "fiction/Dune.epub"}].Missing {
		t.Fatal("stale delete flagged a present file missing")
	}

	// It comes back: restored by id (no duplicate), one add, no update.
	writeEPUB(t, root, "fiction/Messiah.epub", "Messiah")
	res, err = s.ReconcileChanges(ctx, lib, []FileChange{created("fiction/Messiah.epub")})
	if err != nil {
		t.Fatal(err)
	}
	if res.BooksRestored != 1 || res.BooksCreated != 0 {
		t.Fatalf("restore: %+v", res)
	}
	if len(ev.added) != 1 || !slices.Equal(ev.added[0], []int64{messiah}) || len(ev.updated) != 0 {
		t.Fatalf("restore events: added=%v updated=%v", ev.added, ev.updated)
	}
	existing, _ = books.ExistingFiles(ctx, lib.ID)
	if existing[domain.FileKey{SubPath: "fiction/Messiah.epub"}].Deleted || existing[domain.FileKey{SubPath: "fiction/Messiah.epub"}].Missing || existing[domain.FileKey{SubPath: "fiction/Messiah.epub"}].BookID != messiah {
		t.Fatalf("messiah not restored: %+v", existing[domain.FileKey{SubPath: "fiction/Messiah.epub"}])
	}
	_ = dune
}

func renamed(from, to string) FileChange {
	return FileChange{Kind: ChangeRenamed, SubPath: to, OldSubPath: from}
}

// seedOne scans a single EPUB and returns its book id.
func seedOne(t *testing.T, s *Scanner, lib *domain.Library, root, sub string) int64 {
	t.Helper()
	writeEPUB(t, root, sub, "Dune")
	if _, err := s.Scan(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}
	ex, _ := s.Books.ExistingFiles(context.Background(), lib.ID)
	return ex[domain.FileKey{SubPath: sub}].BookID
}

func TestReconcileChangesRenameKeepsBookAndReadStatus(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ev := &recEvents{}
	s.Events = ev
	ctx := context.Background()

	id := seedOne(t, s, lib, root, "fiction/Dune.epub")
	exBefore, _ := books.ExistingFiles(ctx, lib.ID)
	fileID := exBefore[domain.FileKey{SubPath: "fiction/Dune.epub"}].FileID

	pool, err := postgres.Connect(ctx, postgres.Options{URL: os.Getenv("TEST_DATABASE_URL"), MaxConns: 2, MinConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := postgres.NewUserStore(pool).Create(ctx, postgres.CreateParams{Username: "reader", PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	rs := postgres.NewReadStatusStore(pool)
	if err := rs.SetStatus(ctx, uid, id, postgres.ReadStatusRead); err != nil {
		t.Fatal(err)
	}
	ev.added, ev.updated = nil, nil

	if err := os.Rename(filepath.Join(root, "fiction/Dune.epub"), filepath.Join(root, "fiction/Arrakis.epub")); err != nil {
		t.Fatal(err)
	}
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{renamed("fiction/Dune.epub", "fiction/Arrakis.epub")})
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesMoved != 1 || res.BooksCreated != 0 || res.BooksRemoved != 0 || res.FilesRemoved != 0 {
		t.Fatalf("result = %+v, want a pure move", res)
	}
	ex, _ := books.ExistingFiles(ctx, lib.ID)
	if _, old := ex[domain.FileKey{SubPath: "fiction/Dune.epub"}]; old || len(ex) != 1 {
		t.Fatalf("index = %+v", ex)
	}
	if got := ex[domain.FileKey{SubPath: "fiction/Arrakis.epub"}]; got.BookID != id || got.FileID != fileID || got.Missing || got.Deleted {
		t.Fatalf("moved row = %+v, want book %d file %d", got, id, fileID)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM user_book_status WHERE book_id=$1 AND user_id=$2 AND status='READ'`, id, uid).Scan(&n); err != nil || n != 1 {
		t.Fatalf("read status lost: n=%d err=%v", n, err)
	}
	if len(ev.updated) != 1 || !slices.Equal(ev.updated[0], []int64{id}) || len(ev.added) != 0 || len(ev.removed) != 0 {
		t.Fatalf("events: updated=%v added=%v removed=%v", ev.updated, ev.added, ev.removed)
	}
}

func TestReconcileChangesMoveToOtherDirKeepsOriginalBook(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "a/Dune.epub", "Dune")
	writeEPUB(t, root, "b/Dune.pdf.epub", "Sibling")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	ex, _ := books.ExistingFiles(ctx, lib.ID)
	id := ex[domain.FileKey{SubPath: "a/Dune.epub"}].BookID
	other := ex[domain.FileKey{SubPath: "b/Dune.pdf.epub"}].BookID

	// Land next to a sibling with the same base name: must not be regrouped.
	writeEPUB(t, root, "b/Dune.pdf.epub", "Sibling")
	if err := os.Rename(filepath.Join(root, "a/Dune.epub"), filepath.Join(root, "b/Dune.epub")); err != nil {
		t.Fatal(err)
	}
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{renamed("a/Dune.epub", "b/Dune.epub")})
	if err != nil {
		t.Fatal(err)
	}
	ex, _ = books.ExistingFiles(ctx, lib.ID)
	if res.FilesMoved != 1 || res.BooksCreated != 0 || ex[domain.FileKey{SubPath: "b/Dune.epub"}].BookID != id || id == other {
		t.Fatalf("res=%+v ex=%+v", res, ex)
	}
}

func TestReconcileChangesCaseOnlyRename(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()
	id := seedOne(t, s, lib, root, "fiction/dune.epub")
	if err := os.Rename(filepath.Join(root, "fiction/dune.epub"), filepath.Join(root, "fiction/Dune.epub")); err != nil {
		t.Fatal(err)
	}
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{renamed("fiction/dune.epub", "fiction/Dune.epub")})
	if err != nil {
		t.Fatal(err)
	}
	ex, _ := books.ExistingFiles(ctx, lib.ID)
	if res.FilesMoved != 1 || len(ex) != 1 || ex[domain.FileKey{SubPath: "fiction/Dune.epub"}].BookID != id {
		t.Fatalf("res=%+v ex=%+v", res, ex)
	}
}

func TestReconcileChangesRenameOntoKnownPathDeletesOld(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()
	writeEPUB(t, root, "x/One.epub", "One")
	writeEPUB(t, root, "x/Two.epub", "Two")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	ex, _ := books.ExistingFiles(ctx, lib.ID)
	one, two := ex[domain.FileKey{SubPath: "x/One.epub"}].BookID, ex[domain.FileKey{SubPath: "x/Two.epub"}].BookID

	// One was replaced over Two (mv One.epub Two.epub).
	if err := os.Rename(filepath.Join(root, "x/One.epub"), filepath.Join(root, "x/Two.epub")); err != nil {
		t.Fatal(err)
	}
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{renamed("x/One.epub", "x/Two.epub")})
	if err != nil {
		t.Fatal(err)
	}
	ex, _ = books.ExistingFiles(ctx, lib.ID)
	if res.FilesMoved != 0 || res.BooksCreated != 0 || res.FilesRemoved != 1 || res.BooksRemoved != 1 {
		t.Fatalf("res = %+v", res)
	}
	if !ex[domain.FileKey{SubPath: "x/One.epub"}].Missing || ex[domain.FileKey{SubPath: "x/One.epub"}].BookID != one || ex[domain.FileKey{SubPath: "x/Two.epub"}].Missing || ex[domain.FileKey{SubPath: "x/Two.epub"}].BookID != two {
		t.Fatalf("ex = %+v", ex)
	}
}

func TestReconcileChangesRenameWithUnknownOldFallsBackToCreate(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()
	writeEPUB(t, root, "x/New.epub", "New")
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{renamed("x/Never.epub", "x/New.epub")})
	if err != nil {
		t.Fatal(err)
	}
	ex, _ := books.ExistingFiles(ctx, lib.ID)
	if res.BooksCreated != 1 || res.FilesMoved != 0 || len(ex) != 1 {
		t.Fatalf("res=%+v ex=%+v", res, ex)
	}
}

func TestReconcileChangesRenameToGoneTargetIsDelete(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()
	seedOne(t, s, lib, root, "x/Old.epub")
	os.Remove(filepath.Join(root, "x/Old.epub"))
	res, err := s.ReconcileChanges(ctx, lib, []FileChange{renamed("x/Old.epub", "x/Gone.epub")})
	if err != nil {
		t.Fatal(err)
	}
	ex, _ := books.ExistingFiles(ctx, lib.ID)
	if res.BooksRemoved != 1 || !ex[domain.FileKey{SubPath: "x/Old.epub"}].Missing || len(ex) != 1 {
		t.Fatalf("res=%+v ex=%+v", res, ex)
	}
}

func TestReconcileChangesMatchesFullScan(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ctx := context.Background()

	writeEPUB(t, root, "a/One.epub", "One")
	writeEPUB(t, root, "a/Two.epub", "Two")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(root, "a/One.epub"))
	writeEPUB(t, root, "a/Three.epub", "Three")
	if _, err := s.ReconcileChanges(ctx, lib, []FileChange{deleted("a/One.epub"), created("a/Three.epub")}); err != nil {
		t.Fatal(err)
	}
	afterChanges, _ := books.ExistingFiles(ctx, lib.ID)

	// A full scan on top finds nothing left to do.
	res, err := s.Scan(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.BooksCreated+res.FilesAttached+res.BooksRestored+res.BooksRemoved+res.FilesRemoved != 0 {
		t.Fatalf("scan after ReconcileChanges still changed things: %+v", res)
	}
	afterScan, _ := books.ExistingFiles(ctx, lib.ID)
	if len(afterScan) != len(afterChanges) {
		t.Fatalf("index diverged: %v vs %v", afterChanges, afterScan)
	}
}

func TestReconcileChangesRefusesUnreachableLibrary(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	writeEPUB(t, root, "a/One.epub", "One")
	lib.Paths[0].Path = "gone-mount"
	_, err := s.ReconcileChanges(context.Background(), lib, []FileChange{created("a/One.epub")})
	if !errors.Is(err, ErrLibraryUnreachable) {
		t.Fatalf("err = %v, want ErrLibraryUnreachable", err)
	}
}
