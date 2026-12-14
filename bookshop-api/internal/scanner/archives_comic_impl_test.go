package scanner

// T030: comic emission, the COMIC fast-path re-emit and the ReconcileChanges
// path (FR-010, SC-001; A8, A26, NFR-008). The classification and kind-flip
// suites are in archives_comic_test.go.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// An unchanged COMIC zip: the rescan reads no index, keeps the one loose CBX
// row visible with the same ids, and emits no entry rows.
func TestArchiveComicFastPath(t *testing.T) {
	const sub = "comics/Fast.zip"
	fx := newArchiveFixture(t, archiveOpts{})
	fx.putComicZip(t, sub, comicZipMtime, comicPages(t, 3)...)
	fx.scan(t, nil)
	before := visibleRows(fx.fileRows(t))
	if len(before) != 1 || before[0].Entry != nil {
		t.Fatalf("first scan: visible rows = %+v, want one loose CBX row", before)
	}

	reads := fx.s.IndexReads()
	res := fx.scan(t, nil)
	if n := fx.s.IndexReads() - reads; n != 0 {
		t.Errorf("unchanged COMIC rescan did %d index reads, want 0 (NFR-008)", n)
	}
	if res.FilesFound != 1 {
		t.Errorf("FilesFound = %d, want 1 (the re-emitted loose row)", res.FilesFound)
	}
	after := fx.fileRows(t)
	if len(after) != 1 || after[0].Missing || after[0].Deleted || after[0].Entry != nil {
		t.Fatalf("after rescan rows = %+v, want the same single visible loose row", after)
	}
	if after[0].BookID != before[0].BookID || after[0].ModUnix != before[0].ModUnix || after[0].Size != before[0].Size {
		t.Errorf("row changed on an unchanged rescan: before %+v after %+v", before[0], after[0])
	}
	if a, ok := fx.rawArchive(t, sub); !ok || a.Kind != string(domain.ArchiveKindComic) {
		t.Errorf("archive row = %+v (present %v), want kind COMIC", a, ok)
	}
}

// ReconcileChanges on a created then modified image-only zip emits the comic
// row (the watcher path); a deleted one takes it away.
func TestReconcileChangesComicZip(t *testing.T) {
	const sub = "comics/Watch.zip"
	ctx := context.Background()
	fx := newArchiveFixture(t, archiveOpts{})
	// Something else must exist so the library is not empty.
	fx.putComicZip(t, "comics/Other.zip", comicZipMtime, comicPages(t, 2)...)
	fx.scan(t, nil)

	fx.putComicZip(t, sub, comicZipMtime, comicPages(t, 3)...)
	if _, err := fx.s.ReconcileChanges(ctx, fx.lib, []FileChange{{Kind: ChangeCreated, SubPath: sub}}); err != nil {
		t.Fatal(err)
	}
	var found *fileRow
	for _, r := range visibleRows(fx.fileRows(t)) {
		if r.Entry == nil && r.SubPath == sub {
			r := r
			found = &r
		}
	}
	if found == nil || found.Type != "CBX" {
		t.Fatalf("created image-only zip: no visible loose CBX row for %s in %+v", sub, fx.fileRows(t))
	}
	fx.requireArchiveKind(t, sub, domain.ArchiveKindComic)

	// Modified: a different page count, new mtime; stays one loose row.
	fx.putComicZip(t, sub, comicZipMtime.Add(time.Hour), comicPages(t, 4)...)
	if _, err := fx.s.ReconcileChanges(ctx, fx.lib, []FileChange{{Kind: ChangeModified, SubPath: sub}}); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range visibleRows(fx.fileRows(t)) {
		if r.SubPath == sub {
			n++
			if r.BookID != found.BookID {
				t.Errorf("modified comic got a new book %d, want %d", r.BookID, found.BookID)
			}
		}
	}
	if n != 1 {
		t.Errorf("visible rows for %s after modify = %d, want 1", sub, n)
	}

	// Deleted: the loose row goes missing.
	if err := removeUnder(fx, sub); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.s.ReconcileChanges(ctx, fx.lib, []FileChange{{Kind: ChangeDeleted, SubPath: sub}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range visibleRows(fx.fileRows(t)) {
		if r.SubPath == sub {
			t.Errorf("deleted comic zip still visible: %+v", r)
		}
	}
}

func removeUnder(fx *archiveFixture, sub string) error {
	return os.Remove(filepath.Join(fx.root, sub))
}
