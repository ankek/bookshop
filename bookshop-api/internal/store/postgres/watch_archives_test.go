package postgres

// T021 (red): the watcher's view of a library that holds zips (FR-034, FR-036;
// A7, A26, R-11). The snapshot and LoadKnown emit exactly ONE row per zip path:
// a CONTAINER zip emits its library_archives row (never its entry rows), a
// COMIC zip emits its loose CBX row (never its archive row), an UNREADABLE zip
// is emitted too (so a poll does not see it as created on every pass). Rows are
// ordered by sub-path COLLATE "C". KnownAmong and KnownUnder keep one element
// per present book_files row, so the Manager can weigh a deleted zip by its
// present entries (A43).

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

type watchRow struct {
	sub  string
	size int64
	mod  int64
}

func (r watchRow) String() string { return fmt.Sprintf("%s:%d@%d", r.sub, r.size, r.mod) }

// watchArchiveFixture seeds one library with loose files and four zips:
//
//	a-b.epub, a.epub, a/x.epub, z.epub        loose EPUBs
//	box.zip        CONTAINER, 3 present entries, archive row size 4444
//	z/deep.zip     CONTAINER, 2 present entries, archive row size 5555
//	comic.zip      COMIC: one loose CBX row (size 777), archive row size 555
//	bad.zip        CONTAINER, UNREADABLE, no book rows, archive row size 333
func watchArchiveFixture(t *testing.T) (libs *LibraryStore, lib int64, want []watchRow) {
	t.Helper()
	pool := TestPool(t)
	ctx := context.Background()
	libs = NewLibraryStore(pool)
	books := NewBookStore(pool)
	lib = archLib(t, libs, "wsa")

	at := func(sec int64) time.Time { return time.Unix(1_700_000_000+sec, 0).UTC() }
	loose := func(sub string, ft domain.FileType, size, sec int64) {
		t.Helper()
		if _, err := books.InsertBook(ctx, NewBook{LibraryID: lib, Metadata: domain.BookMetadata{Title: sub},
			Files: []NewFile{{SubPath: sub, FileName: sub, FileType: ft, SizeBytes: size, ModifiedAt: at(sec)}}}); err != nil {
			t.Fatal(err)
		}
	}
	entries := func(zip string, size int64, sec int64, names ...string) {
		t.Helper()
		var files []NewFile
		for i, n := range names {
			e := n
			files = append(files, NewFile{SubPath: zip, FileName: n, FileType: domain.FileTypeEPUB,
				SizeBytes: 10 + int64(i), ModifiedAt: at(sec + 100), ArchiveEntry: &e, FileHash: "crc32:0000000" + fmt.Sprint(i)})
		}
		if _, err := books.InsertBook(ctx, NewBook{LibraryID: lib, Metadata: domain.BookMetadata{Title: zip}, Files: files}); err != nil {
			t.Fatal(err)
		}
		a := archRow(lib, zip)
		a.SizeBytes, a.ModifiedAt, a.EntryCount = size, at(sec), len(names)
		if err := libs.UpsertArchive(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	loose("a-b.epub", domain.FileTypeEPUB, 1, 1)
	loose("a.epub", domain.FileTypeEPUB, 2, 2)
	loose("a/x.epub", domain.FileTypeEPUB, 3, 3)
	loose("z.epub", domain.FileTypeEPUB, 4, 4)
	entries("box.zip", 4444, 10, "A.epub", "B.epub", "C.epub")
	entries("z/deep.zip", 5555, 20, "D.epub", "E.epub")

	loose("comic.zip", domain.FileTypeCBX, 777, 30)
	ca := archRow(lib, "comic.zip")
	ca.Kind, ca.SizeBytes, ca.ModifiedAt, ca.EntryCount = domain.ArchiveKindComic, 555, at(31), 0
	if err := libs.UpsertArchive(ctx, ca); err != nil {
		t.Fatal(err)
	}

	code := domain.ArchiveErrCorrupt
	bad := archRow(lib, "bad.zip")
	bad.Status, bad.ErrorCode, bad.SizeBytes, bad.ModifiedAt, bad.EntryCount = domain.ArchiveStatusUnreadable, &code, 333, at(40), 0
	if err := libs.UpsertArchive(ctx, bad); err != nil {
		t.Fatal(err)
	}

	// Byte order ('-' 45 < '.' 46 < '/' 47), not a locale order.
	want = []watchRow{
		{"a-b.epub", 1, at(1).Unix()},
		{"a.epub", 2, at(2).Unix()},
		{"a/x.epub", 3, at(3).Unix()},
		{"bad.zip", 333, at(40).Unix()},
		{"box.zip", 4444, at(10).Unix()},
		{"comic.zip", 777, at(30).Unix()},
		{"z.epub", 4, at(4).Unix()},
		{"z/deep.zip", 5555, at(20).Unix()},
	}
	return libs, lib, want
}

func TestWatchSnapshotArchives(t *testing.T) {
	libs, lib, want := watchArchiveFixture(t)
	ctx := context.Background()

	t.Run("snapshot emits one row per zip path in byte order", func(t *testing.T) {
		cur, err := libs.OpenWatchSnapshot(ctx, lib)
		if err != nil {
			t.Fatal(err)
		}
		defer cur.Close()
		var got []watchRow
		for cur.Next() {
			if cur.Missing() {
				t.Errorf("row %s flagged missing", cur.SubPath())
			}
			got = append(got, watchRow{cur.SubPath(), cur.Size(), cur.ModUnix()})
		}
		if err := cur.Err(); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("snapshot rows =\n  %v\nwant\n  %v", got, want)
		}
	})

	t.Run("a CONTAINER zip emits its archive row, a COMIC zip its loose CBX row", func(t *testing.T) {
		cur, err := libs.OpenWatchSnapshot(ctx, lib)
		if err != nil {
			t.Fatal(err)
		}
		defer cur.Close()
		count := map[string]int{}
		size := map[string]int64{}
		for cur.Next() {
			count[cur.SubPath()]++
			size[cur.SubPath()] = cur.Size()
		}
		for _, p := range []string{"box.zip", "z/deep.zip", "comic.zip", "bad.zip"} {
			if count[p] != 1 {
				t.Errorf("%s emitted %d times, want exactly 1", p, count[p])
			}
		}
		if size["box.zip"] != 4444 {
			t.Errorf("box.zip size = %d, want the archive row's 4444", size["box.zip"])
		}
		if size["comic.zip"] != 777 {
			t.Errorf("comic.zip size = %d, want the loose CBX row's 777, not the archive row's 555", size["comic.zip"])
		}
	})

	t.Run("an UNREADABLE zip is emitted", func(t *testing.T) {
		cur, err := libs.OpenWatchSnapshot(ctx, lib)
		if err != nil {
			t.Fatal(err)
		}
		defer cur.Close()
		for cur.Next() {
			if cur.SubPath() == "bad.zip" {
				if cur.Size() != 333 || cur.Missing() {
					t.Fatalf("bad.zip row = size %d missing %v, want 333, present", cur.Size(), cur.Missing())
				}
				return
			}
		}
		t.Fatal("the UNREADABLE zip bad.zip is not in the snapshot")
	})

	t.Run("LoadKnown carries the same rows", func(t *testing.T) {
		var got []watchRow
		counts := map[string]int{}
		if err := libs.StreamKnownFiles(ctx, lib, func(sub string, size int64, mtime time.Time) {
			got = append(got, watchRow{sub, size, mtime.Unix()})
			counts[sub]++
		}); err != nil {
			t.Fatal(err)
		}
		sort.Slice(got, func(i, j int) bool { return got[i].sub < got[j].sub })
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("LoadKnown rows =\n  %v\nwant\n  %v", got, want)
		}
		for sub, n := range counts {
			if n != 1 {
				t.Errorf("%s remembered %d times, want 1", sub, n)
			}
		}
	})

	t.Run("KnownAmong keeps one element per present entry", func(t *testing.T) {
		got, err := libs.KnownAmong(ctx, lib, []string{"box.zip", "a.epub", "bad.zip", "nope.epub"})
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(got)
		wantAmong := []string{"a.epub", "box.zip", "box.zip", "box.zip"}
		if fmt.Sprint(got) != fmt.Sprint(wantAmong) {
			t.Fatalf("KnownAmong = %v, want %v (a zip once per present entry, a loose file once, an unreadable zip none)", got, wantAmong)
		}
	})

	t.Run("KnownUnder keeps one element per present entry", func(t *testing.T) {
		got, err := libs.KnownUnder(ctx, lib, "z")
		if err != nil {
			t.Fatal(err)
		}
		wantUnder := []string{"z/deep.zip", "z/deep.zip"}
		if fmt.Sprint(got) != fmt.Sprint(wantUnder) {
			t.Fatalf("KnownUnder(z) = %v, want %v", got, wantUnder)
		}
	})

	t.Run("KnownFileCount counts entries and loose files, not archive rows", func(t *testing.T) {
		n, err := libs.KnownFileCount(ctx, lib)
		if err != nil {
			t.Fatal(err)
		}
		// 4 loose EPUBs + 1 CBX + 3 + 2 entries; the unreadable zip holds none.
		if n != 10 {
			t.Fatalf("KnownFileCount = %d, want 10", n)
		}
	})
}
