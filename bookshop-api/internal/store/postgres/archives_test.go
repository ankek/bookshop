package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func archLib(t *testing.T, libs *LibraryStore, name string) int64 {
	t.Helper()
	id, err := libs.Create(context.Background(), CreateLibraryParams{
		Name: name, Paths: []string{"/" + name}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func archRow(lib int64, sub string) domain.Archive {
	return domain.Archive{
		LibraryID: lib, SubPath: sub, SizeBytes: 100, ModifiedAt: time.Unix(1_700_000_000, 0).UTC(),
		IndexSignature: "0123456789abcdef", Kind: domain.ArchiveKindContainer, Status: domain.ArchiveStatusOK,
		EntryCount: 2, LastScannedAt: time.Unix(1_700_000_100, 0).UTC(),
	}
}

func TestArchiveUpsertReadDelete(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	lib, other := archLib(t, libs, "a"), archLib(t, libs, "b")

	a := archRow(lib, "z/one.zip")
	if err := libs.UpsertArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	code := domain.ArchiveErrCorrupt
	bad := archRow(lib, "z/two.zip")
	bad.Status, bad.ErrorCode, bad.Kind = domain.ArchiveStatusUnreadable, &code, domain.ArchiveKindComic
	if err := libs.UpsertArchive(ctx, bad); err != nil {
		t.Fatal(err)
	}
	if err := libs.UpsertArchive(ctx, archRow(other, "z/one.zip")); err != nil {
		t.Fatal(err)
	}

	got, err := libs.ArchivesFor(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("ArchivesFor = %d rows, want 2 (other library excluded)", len(got))
	}
	g := got["z/one.zip"]
	if g.ErrorCode != nil || g.EntryCount != 2 || g.IndexSignature != a.IndexSignature || !g.ModifiedAt.Equal(a.ModifiedAt) || g.Kind != domain.ArchiveKindContainer {
		t.Errorf("one.zip round trip = %+v", g)
	}
	if b := got["z/two.zip"]; b.ErrorCode == nil || *b.ErrorCode != code || b.Status != domain.ArchiveStatusUnreadable || b.Kind != domain.ArchiveKindComic {
		t.Errorf("two.zip round trip = %+v", b)
	}

	// Upsert rewrites in place.
	a.SizeBytes, a.EntryCount = 999, 7
	if err := libs.UpsertArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, _ = libs.ArchivesFor(ctx, lib)
	if len(got) != 2 || got["z/one.zip"].SizeBytes != 999 || got["z/one.zip"].EntryCount != 7 {
		t.Errorf("upsert did not rewrite: %+v", got["z/one.zip"])
	}

	if err := libs.DeleteArchives(ctx, lib, []string{"z/one.zip", "nope.zip"}); err != nil {
		t.Fatal(err)
	}
	if got, _ = libs.ArchivesFor(ctx, lib); len(got) != 1 {
		t.Errorf("after DeleteArchives: %d rows, want 1", len(got))
	}
	if err := libs.DeleteAllArchives(ctx, lib); err != nil {
		t.Fatal(err)
	}
	if got, _ = libs.ArchivesFor(ctx, lib); len(got) != 0 {
		t.Errorf("after DeleteAllArchives: %d rows, want 0", len(got))
	}
	if got, _ = libs.ArchivesFor(ctx, other); len(got) != 1 {
		t.Errorf("other library lost rows: %d", len(got))
	}
}

func TestArchiveCascadeOnLibraryDelete(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	lib := archLib(t, libs, "a")
	if err := libs.UpsertArchive(ctx, archRow(lib, "x.zip")); err != nil {
		t.Fatal(err)
	}
	if err := libs.Delete(ctx, lib); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM library_archives`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d archive rows survive the library delete", n)
	}
}

func TestArchiveHealthCountsA28(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	lib := archLib(t, libs, "a")

	empty, err := libs.ArchiveHealth(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}
	if empty.Count != 0 || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("empty health = %+v, want zeros and a non-nil empty list", empty)
	}

	code := domain.ArchiveErrCorrupt
	clean := archRow(lib, "a-clean.zip")
	comic := archRow(lib, "b-comic.zip")
	comic.Kind = domain.ArchiveKindComic
	emptyZip := archRow(lib, "c-empty.zip")
	emptyZip.EntryCount = 0
	unreadable := archRow(lib, "d-bad.zip")
	unreadable.Status, unreadable.ErrorCode = domain.ArchiveStatusUnreadable, &code
	skipped := archRow(lib, "e-skip.zip")
	skipped.SkippedCount, skipped.EncryptedCount = 3, 1
	enc := archRow(lib, "f-enc.zip")
	enc.EncryptedCount = 2
	for _, a := range []domain.Archive{clean, comic, emptyZip, unreadable, skipped, enc} {
		if err := libs.UpsertArchive(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	h, err := libs.ArchiveHealth(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}
	if h.Count != 6 || h.Unreadable != 1 || h.Skipped != 3 || h.Encrypted != 3 {
		t.Errorf("counts = %+v, want count 6 unreadable 1 skipped 3 encrypted 3", h)
	}
	var subs []string
	for _, it := range h.Items {
		subs = append(subs, it.SubPath)
	}
	if strings.Join(subs, ",") != "d-bad.zip,e-skip.zip,f-enc.zip" {
		t.Errorf("items = %v, want only problem rows ordered by sub_path", subs)
	}
	if h.Items[0].ErrorCode == nil || *h.Items[0].ErrorCode != code || h.Items[1].ErrorCode != nil {
		t.Errorf("errorCode mapping wrong: %+v", h.Items)
	}
}

func TestArchiveHealthItemsCappedAndOrdered(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	lib := archLib(t, libs, "a")
	code := domain.ArchiveErrIO
	for i := 59; i >= 0; i-- { // inserted in reverse to prove the ORDER BY
		a := archRow(lib, fmt.Sprintf("p/%02d.zip", i))
		a.Status, a.ErrorCode = domain.ArchiveStatusUnreadable, &code
		if err := libs.UpsertArchive(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	h, err := libs.ArchiveHealth(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}
	if h.Count != 60 || h.Unreadable != 60 {
		t.Errorf("counts cover all rows: %+v", h)
	}
	if len(h.Items) != ArchiveHealthItemLimit {
		t.Fatalf("items = %d, want %d", len(h.Items), ArchiveHealthItemLimit)
	}
	for i, it := range h.Items {
		if want := fmt.Sprintf("p/%02d.zip", i); it.SubPath != want {
			t.Fatalf("item %d = %s, want %s", i, it.SubPath, want)
		}
	}
}

func TestArchiveProblemListUsesPartialIndex(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	lib := archLib(t, libs, "a")
	if err := libs.UpsertArchive(ctx, archRow(lib, "x.zip")); err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `EXPLAIN `+archiveProblemSQL, lib, ArchiveHealthItemLimit)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if !strings.Contains(plan.String(), "library_archives_problem_idx") {
		t.Errorf("problem list does not use the partial index:\n%s", plan.String())
	}
}

func TestMoveArchiveKeepsIDsAndRefusesCollision(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libs := NewLibraryStore(pool)
	books := NewBookStore(pool)
	lib := archLib(t, libs, "a")
	mod := time.Unix(1_700_000_000, 0)

	entry := func(e string) *string { return &e }
	var bookIDs []int64
	for _, e := range []string{"in/a.epub", "in/b.epub"} {
		id, err := books.InsertBook(ctx, NewBook{
			LibraryID: lib, Metadata: domain.BookMetadata{Title: e},
			Files: []NewFile{{SubPath: "old/z.zip", FileName: e, FileType: domain.FileTypeEPUB,
				SizeBytes: 1, ModifiedAt: mod, ArchiveEntry: entry(e), FileHash: "crc32:00000001"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		bookIDs = append(bookIDs, id)
	}
	// A loose file at the same path as the zip must not move.
	if _, err := books.InsertBook(ctx, NewBook{
		LibraryID: lib, Metadata: domain.BookMetadata{Title: "loose"},
		Files: []NewFile{{SubPath: "old/z.zip", FileName: "z.zip", FileType: domain.FileTypeCBX, SizeBytes: 1, ModifiedAt: mod}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := libs.UpsertArchive(ctx, archRow(lib, "old/z.zip")); err != nil {
		t.Fatal(err)
	}

	fileIDs := func() map[string]int64 {
		rows, err := pool.Query(ctx, `SELECT archive_entry, id FROM book_files WHERE archive_entry IS NOT NULL`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		m := map[string]int64{}
		for rows.Next() {
			var e string
			var id int64
			if err := rows.Scan(&e, &id); err != nil {
				t.Fatal(err)
			}
			m[e] = id
		}
		return m
	}
	before := fileIDs()

	if err := libs.MoveArchive(ctx, lib, "old/z.zip", "new/z.zip"); err != nil {
		t.Fatal(err)
	}
	if after := fileIDs(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("file ids changed: %v -> %v", before, after)
	}
	var moved, looseStay int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM book_files WHERE file_sub_path = 'new/z.zip' AND archive_entry IS NOT NULL`).Scan(&moved); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM book_files WHERE file_sub_path = 'old/z.zip' AND archive_entry IS NULL`).Scan(&looseStay); err != nil {
		t.Fatal(err)
	}
	if moved != 2 || looseStay != 1 {
		t.Errorf("moved = %d (want 2), loose left = %d (want 1)", moved, looseStay)
	}
	var bid int64
	if err := pool.QueryRow(ctx, `SELECT book_id FROM book_files WHERE archive_entry = 'in/a.epub'`).Scan(&bid); err != nil || bid != bookIDs[0] {
		t.Errorf("book id changed: %d, %v", bid, err)
	}
	arch, _ := libs.ArchivesFor(ctx, lib)
	if _, ok := arch["new/z.zip"]; !ok || len(arch) != 1 {
		t.Errorf("archive row not re-keyed: %v", arch)
	}

	// Collision: the target archive row exists; nothing changes.
	if err := libs.UpsertArchive(ctx, archRow(lib, "third.zip")); err != nil {
		t.Fatal(err)
	}
	if err := libs.MoveArchive(ctx, lib, "new/z.zip", "third.zip"); err != ErrArchiveExists {
		t.Fatalf("collision err = %v, want ErrArchiveExists", err)
	}
	if after := fileIDs(); len(after) != 2 {
		t.Errorf("entries changed on refusal")
	}
	if arch, _ = libs.ArchivesFor(ctx, lib); len(arch) != 2 {
		t.Errorf("rows changed on refusal: %v", arch)
	}
}
