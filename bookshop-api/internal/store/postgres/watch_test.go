package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func TestWatchSnapshotOrderedAndScoped(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	books := NewBookStore(pool)

	mk := func(name string) int64 {
		id, err := libs.Create(ctx, CreateLibraryParams{
			Name: name, Paths: []string{"/" + name}, OrganizationMode: domain.ModeAutoDetect,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	libA, libB := mk("a"), mk("b")
	mod := time.Unix(1_700_000_000, 0)

	add := func(lib int64, sub string, size int64) {
		t.Helper()
		_, err := books.InsertBook(ctx, NewBook{
			LibraryID: lib,
			Metadata:  domain.BookMetadata{Title: sub},
			Files: []NewFile{{SubPath: sub, FileName: sub, FileType: domain.FileTypeEPUB,
				SizeBytes: size, ModifiedAt: mod}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Byte order: "a-b.epub" < "a.epub" < "a/x.epub" ('-' 45, '.' 46, '/' 47);
	// a locale collation would order these differently.
	add(libA, "a/x.epub", 3)
	add(libA, "a.epub", 2)
	add(libA, "a-b.epub", 1)
	add(libB, "other.epub", 9)

	cur, err := libs.OpenWatchSnapshot(ctx, libA)
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()

	var got []string
	for cur.Next() {
		if cur.ModUnix() != mod.Unix() || cur.Missing() {
			t.Fatalf("row %s: mod=%d missing=%v", cur.SubPath(), cur.ModUnix(), cur.Missing())
		}
		got = append(got, fmt.Sprintf("%s:%d", cur.SubPath(), cur.Size()))
	}
	if err := cur.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"a-b.epub:1", "a.epub:2", "a/x.epub:3"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	if cur.Next() {
		t.Fatal("Next after end returned true")
	}
	if err := cur.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cur.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestWatchSnapshotEmptyLibrary(t *testing.T) {
	pool := TestPool(t)
	cur, err := NewLibraryStore(pool).OpenWatchSnapshot(context.Background(), 424242)
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	if cur.Next() || cur.Err() != nil {
		t.Fatalf("empty: next/err = %v", cur.Err())
	}
}

func TestKnownUnderCountAndStream(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	books := NewBookStore(pool)

	mk := func(name string) int64 {
		id, err := libs.Create(ctx, CreateLibraryParams{
			Name: name, Paths: []string{"/" + name}, OrganizationMode: domain.ModeAutoDetect,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	libA, libB := mk("ka"), mk("kb")
	mod := time.Unix(1_700_000_000, 0)
	add := func(lib int64, sub string, size int64) {
		t.Helper()
		if _, err := books.InsertBook(ctx, NewBook{
			LibraryID: lib, Metadata: domain.BookMetadata{Title: sub},
			Files: []NewFile{{SubPath: sub, FileName: sub, FileType: domain.FileTypeEPUB, SizeBytes: size, ModifiedAt: mod}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(libA, "Inbox/Sub/a.epub", 1)
	add(libA, "Inbox/Sub/deep/b.epub", 2)
	add(libA, "Inbox/Subway/c.epub", 3)
	add(libA, "Inbox/Sub.epub", 4)
	add(libA, "Inbox/Sub-x/d.epub", 5)
	add(libA, "Inbox/100%_done/e.epub", 6)
	add(libA, "Inbox/100xxdone/f.epub", 7)
	add(libB, "Inbox/Sub/other-lib.epub", 8)

	got, err := libs.KnownUnder(ctx, libA, "Inbox/Sub")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Inbox/Sub/a.epub", "Inbox/Sub/deep/b.epub"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("KnownUnder(Inbox/Sub) = %v, want %v", got, want)
	}
	// Trailing slash and LIKE metacharacters in the directory name are literal.
	if got, _ = libs.KnownUnder(ctx, libA, "Inbox/Sub/"); len(got) != 2 {
		t.Errorf("trailing slash: %v", got)
	}
	if got, _ = libs.KnownUnder(ctx, libA, "Inbox/100%_done"); fmt.Sprint(got) != "[Inbox/100%_done/e.epub]" {
		t.Errorf("metacharacters: %v", got)
	}
	if got, _ = libs.KnownUnder(ctx, libA, "Inbox/Sub.epub"); len(got) != 0 {
		t.Errorf("a file has nothing under it: %v", got)
	}
	if got, _ = libs.KnownUnder(ctx, libA, ""); len(got) != 0 {
		t.Errorf("empty prefix: %v", got)
	}

	// Missing files are not "known present".
	var fileID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM book_files WHERE file_sub_path = 'Inbox/Sub/a.epub'`).Scan(&fileID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE book_files SET missing = true WHERE id = $1`, fileID); err != nil {
		t.Fatal(err)
	}
	if got, _ = libs.KnownUnder(ctx, libA, "Inbox/Sub"); fmt.Sprint(got) != "[Inbox/Sub/deep/b.epub]" {
		t.Errorf("missing file listed: %v", got)
	}

	// KnownAmong keeps only indexed, present files of this library.
	got, err = libs.KnownAmong(ctx, libA, []string{
		"Inbox/Sub.epub", "Inbox/Sub/a.epub", "Inbox/Sub/other-lib.epub", ".bookshop-write-check-1", "Inbox/Sub"})
	if err != nil || fmt.Sprint(got) != "[Inbox/Sub.epub]" {
		t.Errorf("KnownAmong = %v, %v; want only Inbox/Sub.epub", got, err)
	}
	if got, err = libs.KnownAmong(ctx, libA, nil); err != nil || len(got) != 0 {
		t.Errorf("KnownAmong(nil) = %v, %v", got, err)
	}

	n, err := libs.KnownFileCount(ctx, libA)
	if err != nil || n != 6 {
		t.Errorf("KnownFileCount = %d, %v; want 6", n, err)
	}

	sizes := map[string]int64{}
	if err := libs.StreamKnownFiles(ctx, libA, func(p string, sz int64, _ time.Time) { sizes[p] = sz }); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 6 || sizes["Inbox/Sub/deep/b.epub"] != 2 {
		t.Errorf("StreamKnownFiles = %v", sizes)
	}

	all, err := libs.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, l := range all {
		if l.ID == libA || l.ID == libB {
			seen++
			if len(l.Paths) != 1 {
				t.Errorf("library %d paths = %v", l.ID, l.Paths)
			}
		}
	}
	if seen != 2 {
		t.Errorf("All missed libraries: %d", seen)
	}
}
