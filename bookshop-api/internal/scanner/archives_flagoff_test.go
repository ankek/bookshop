package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// requireAllHidden fails unless every row is missing and its book hidden.
func requireAllHidden(t *testing.T, rows []fileRow, wantRows int) {
	t.Helper()
	if len(rows) != wantRows {
		t.Fatalf("%d rows kept, want %d (hidden, never purged): %+v", len(rows), wantRows, rows)
	}
	for _, r := range rows {
		if !r.Missing || !r.Deleted {
			t.Errorf("%s: missing=%v deleted=%v, want both true", r.key(), r.Missing, r.Deleted)
		}
	}
}

// TestScanArchivesOffZipOnlyLibraryHidesEntries (N7, FR-040): a library whose
// only content is zips must still hide every entry when scanArchives is
// turned off, instead of tripping the zero-file guard.
func TestScanArchivesOffZipOnlyLibraryHidesEntries(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	ctx := context.Background()
	fx.put(t, "shelf/books.zip", archivetest.Build(
		archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune Embedded", false, 0)},
		archivetest.Spec{Name: "Messiah.epub", Body: epubWith(t, "Messiah Embedded", true, 0)},
	))

	fx.scan(t, nil)
	if n := len(fx.bookGroups(t)); n != 2 {
		t.Fatalf("flag on: %d visible books, want 2", n)
	}
	idsBefore := map[string]int64{}
	var duneBook int64
	for _, r := range fx.fileRows(t) {
		idsBefore[r.key()] = r.BookID
		if r.Entry != nil && *r.Entry == "Dune.epub" {
			duneBook = r.BookID
		}
	}
	uid, err := postgres.NewUserStore(fx.pool).Create(ctx, postgres.CreateParams{Username: "reader", PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	rs := postgres.NewReadStatusStore(fx.pool)
	if err := rs.SetStatus(ctx, uid, duneBook, postgres.ReadStatusRead); err != nil {
		t.Fatal(err)
	}

	fx.lib.ScanArchives = false
	if _, err := fx.s.Scan(ctx, fx.lib, nil); err != nil {
		t.Fatalf("flag off scan: err = %v, want nil", err)
	}
	requireAllHidden(t, fx.fileRows(t), 2)
	if g := fx.bookGroups(t); len(g) != 0 {
		t.Errorf("flag off: visible books = %q, want none", g)
	}
	if n := len(fx.archiveRows(t)); n != 0 {
		t.Errorf("flag off: %d archive rows, want 0", n)
	}

	fx.lib.ScanArchives = true
	fx.scan(t, nil)
	if n := len(fx.bookGroups(t)); n != 2 {
		t.Fatalf("flag on again: %d visible books, want 2", n)
	}
	for _, r := range fx.fileRows(t) {
		if r.Missing || r.Deleted {
			t.Errorf("flag on again: %s still hidden", r.key())
		}
		if idsBefore[r.key()] != r.BookID {
			t.Errorf("flag on again: %s book id %d, want original %d", r.key(), r.BookID, idsBefore[r.key()])
		}
	}
	st, err := rs.StatusesFor(ctx, uid, []int64{duneBook})
	if err != nil {
		t.Fatal(err)
	}
	if st[duneBook] != postgres.ReadStatusRead {
		t.Errorf("flag on again: read status = %v, want READ kept", st[duneBook])
	}
}

// TestScanArchivesOffComicOnlyLibraryHidesComic: a comic zip is a loose CBX
// row at a .zip path; with the flag off Walk does not admit .zip, so it
// disappears like the entries do and must be hidden, not blocked by the guard.
func TestScanArchivesOffComicOnlyLibraryHidesComic(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	specs := append(comicPages(t, 3), archivetest.Spec{Name: "ComicInfo.xml", Body: []byte(comicInfoXML)})
	fx.putComicZip(t, "comics/Zine.zip", comicZipMtime, specs...)

	fx.scan(t, nil)
	if n := len(fx.bookGroups(t)); n != 1 {
		t.Fatalf("flag on: %d visible books, want 1 comic", n)
	}
	before := fx.fileRows(t)

	fx.lib.ScanArchives = false
	if _, err := fx.s.Scan(context.Background(), fx.lib, nil); err != nil {
		t.Fatalf("flag off scan: err = %v, want nil", err)
	}
	requireAllHidden(t, fx.fileRows(t), 1)
	if n := len(fx.archiveRows(t)); n != 0 {
		t.Errorf("flag off: %d archive rows, want 0", n)
	}

	fx.lib.ScanArchives = true
	fx.scan(t, nil)
	rows := fx.fileRows(t)
	if len(rows) != 1 || rows[0].Missing || rows[0].Deleted {
		t.Fatalf("flag on again: rows = %+v, want the comic visible", rows)
	}
	if rows[0].BookID != before[0].BookID {
		t.Errorf("flag on again: book id %d, want the original %d", rows[0].BookID, before[0].BookID)
	}
}

// TestScanArchivesOnZipOnlyLibraryGoneStillTripsGuard: with the flag ON, a
// zip-only library whose storage vanished (unmounted mount) is still refused.
func TestScanArchivesOnZipOnlyLibraryGoneStillTripsGuard(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	fx.put(t, "shelf/books.zip", archivetest.Build(
		archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune Embedded", false, 0)},
		archivetest.Spec{Name: "Messiah.epub", Body: epubWith(t, "Messiah Embedded", false, 0)},
	))
	fx.scan(t, nil)
	before := fx.fileRows(t)

	if err := os.RemoveAll(filepath.Join(fx.root, "shelf")); err != nil {
		t.Fatal(err)
	}
	_, err := fx.s.Scan(context.Background(), fx.lib, nil)
	if !errors.Is(err, ErrLibraryUnreachable) {
		t.Fatalf("scan: err = %v, want ErrLibraryUnreachable", err)
	}
	after := fx.fileRows(t)
	if len(after) != len(before) {
		t.Fatalf("rows %d -> %d, want untouched", len(before), len(after))
	}
	for i := range after {
		if after[i].Missing || after[i].Deleted {
			t.Errorf("%s changed after a refused scan", after[i].key())
		}
	}
	if n := len(fx.archiveRows(t)); n != 1 {
		t.Errorf("%d archive rows after a refused scan, want 1", n)
	}
}

// TestScanArchivesOffMixedLibraryLooseGoneStillTripsGuard: with the flag off,
// a mixed library whose loose files vanished still trips the guard.
func TestScanArchivesOffMixedLibraryLooseGoneStillTripsGuard(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	fx.put(t, "loose/Loose.epub", epubWith(t, "Loose", false, 0))
	fx.put(t, "shelf/books.zip", archivetest.Build(
		archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune Embedded", false, 0)},
	))
	fx.scan(t, nil)

	fx.lib.ScanArchives = false
	for _, p := range []string{"loose", "shelf"} {
		if err := os.RemoveAll(filepath.Join(fx.root, p)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fx.s.Scan(context.Background(), fx.lib, nil); !errors.Is(err, ErrLibraryUnreachable) {
		t.Fatalf("scan: err = %v, want ErrLibraryUnreachable", err)
	}
	for _, r := range fx.fileRows(t) {
		if r.Missing || r.Deleted {
			t.Errorf("%s changed after a refused scan", r.key())
		}
	}
}
