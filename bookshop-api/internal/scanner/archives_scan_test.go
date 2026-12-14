package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// TestArchiveScanIntegration is the SC-001 acceptance scan: one zip holding
// 3 EPUBs (1 stored, 2 deflated), a PDF sharing a base name with one EPUB, a
// nested zip, an encrypted entry and a __MACOSX folder. Red until the scanner
// expands archives (T016).
func TestArchiveScanIntegration(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	ctx := context.Background()

	t1 := time.Date(2021, 3, 4, 5, 6, 8, 0, time.UTC)
	t2 := time.Date(2020, 11, 12, 13, 14, 16, 0, time.UTC)
	zipMtime := time.Date(2022, 1, 2, 3, 4, 5, 0, time.UTC)

	dune := epubWith(t, "Dune Embedded", true, 0)
	messiah := epubWith(t, "Messiah Embedded", true, 0)
	children := epubWith(t, "Children Embedded", false, 0)
	pdf := pdfBytes()

	zipBytes := archivetest.Build(
		archivetest.Spec{Name: "Dune.epub", Body: dune, Method: archivetest.Store, Modified: t1},
		archivetest.Spec{Name: "Messiah.epub", Body: messiah, Method: archivetest.Deflate, Modified: t2},
		archivetest.Spec{Name: "Children.epub", Body: children, Method: archivetest.Deflate},
		archivetest.Spec{Name: "Dune.pdf", Body: pdf, Method: archivetest.Store, Modified: t1},
		archivetest.Spec{Name: "nested.zip", Body: []byte("PK-not-descended"), Method: archivetest.Store},
		archivetest.Spec{Name: "Secret.epub", Body: []byte("ciphertext"), Encrypted: true},
		archivetest.Spec{Name: "__MACOSX/._Dune.epub", Body: []byte("resource fork")},
	)
	zipPath := fx.put(t, "fiction/books.zip", zipBytes)
	if err := os.Chtimes(zipPath, zipMtime, zipMtime); err != nil {
		t.Fatal(err)
	}

	libBefore := treeSnapshot(t, fx.root)

	res := fx.scan(t, nil)

	if res.FilesFound != 4 {
		t.Errorf("filesFound = %d, want 4 entries (nested, encrypted and __MACOSX are not files)", res.FilesFound)
	}
	if res.BooksCreated != 3 {
		t.Errorf("booksCreated = %d, want 3", res.BooksCreated)
	}
	if res.CoversStored != 2 {
		t.Errorf("coversStored = %d, want 2 (Dune and Messiah carry covers)", res.CoversStored)
	}

	rows := fx.fileRows(t)
	entries := entryRows(rows)
	want := map[string]struct {
		body   []byte
		typ    domain.FileType
		modAt  int64
		hasPDF bool
	}{
		"Dune.epub":     {dune, domain.FileTypeEPUB, t1.Unix(), false},
		"Messiah.epub":  {messiah, domain.FileTypeEPUB, t2.Unix(), false},
		"Children.epub": {children, domain.FileTypeEPUB, zipMtime.Unix(), false}, // no entry mtime: zip mtime
		"Dune.pdf":      {pdf, domain.FileTypePDF, t1.Unix(), true},
	}
	if len(entries) != len(want) {
		t.Fatalf("entry rows = %d, want %d: %+v", len(entries), len(want), entries)
	}
	for _, r := range entries {
		w, ok := want[*r.Entry]
		if !ok {
			t.Errorf("unexpected entry row %q", *r.Entry)
			continue
		}
		if r.SubPath != "fiction/books.zip" {
			t.Errorf("%s: file_sub_path = %q, want the zip path", *r.Entry, r.SubPath)
		}
		if r.Size != int64(len(w.body)) {
			t.Errorf("%s: size_bytes = %d, want uncompressed %d", *r.Entry, r.Size, len(w.body))
		}
		if r.Hash != crcHash(w.body) {
			t.Errorf("%s: file_hash = %q, want %q", *r.Entry, r.Hash, crcHash(w.body))
		}
		if r.Name != *r.Entry {
			t.Errorf("%s: file_name = %q, want the base name", *r.Entry, r.Name)
		}
		if r.Type != string(w.typ) {
			t.Errorf("%s: file_type = %q, want %q", *r.Entry, r.Type, w.typ)
		}
		if r.ModUnix != w.modAt {
			t.Errorf("%s: modified_at = %d, want %d", *r.Entry, r.ModUnix, w.modAt)
		}
		if r.Missing {
			t.Errorf("%s: missing = true on a fresh scan", *r.Entry)
		}
	}

	// 3 books, one with 2 files (Dune.epub + Dune.pdf).
	groups := fx.bookGroups(t)
	wantGroups := []string{
		"fiction/books.zip!Children.epub",
		"fiction/books.zip!Dune.epub|fiction/books.zip!Dune.pdf",
		"fiction/books.zip!Messiah.epub",
	}
	if !sameStrings(groups, wantGroups) {
		t.Errorf("book groups = %q, want %q", groups, wantGroups)
	}

	// Provenance: extracted fields are EMBEDDED (an absent key also means EMBEDDED).
	titles := fx.titlesByFile(t)
	if titles["Dune.epub"] != "Dune Embedded" || titles["Messiah.epub"] != "Messiah Embedded" || titles["Children.epub"] != "Children Embedded" {
		t.Errorf("titles = %v, want the embedded EPUB titles", titles)
	}
	if n := fx.count(t, `SELECT count(*) FROM book_metadata
	                      WHERE title = 'Dune Embedded'
	                        AND COALESCE(field_sources->>'title', 'EMBEDDED') = 'EMBEDDED'`); n != 1 {
		t.Errorf("Dune Embedded book with EMBEDDED title provenance: %d rows, want 1", n)
	}

	// Covers: rows in book_covers and JPEG files under DATA_DIR/covers.
	if n := fx.count(t, `SELECT count(*) FROM book_covers`); n != 2 {
		t.Errorf("book_covers rows = %d, want 2", n)
	}
	coverFiles, _ := filepath.Glob(filepath.Join(fx.dataDir, "covers", "*.img"))
	if len(coverFiles) != 2 {
		t.Errorf("cover files = %d, want 2", len(coverFiles))
	}
	for _, f := range coverFiles {
		b, err := os.ReadFile(f)
		if err != nil || len(b) < 3 || b[0] != 0xFF || b[1] != 0xD8 || b[2] != 0xFF {
			t.Errorf("%s is not a JPEG (err=%v)", f, err)
		}
	}

	// The archive row.
	a, ok := fx.archiveRows(t)["fiction/books.zip"]
	if !ok {
		t.Fatalf("no library_archives row for fiction/books.zip: %+v", fx.archiveRows(t))
	}
	if a.Kind != domain.ArchiveKindContainer || a.Status != domain.ArchiveStatusOK || a.ErrorCode != nil {
		t.Errorf("archive row = kind %s status %s code %v, want CONTAINER OK nil", a.Kind, a.Status, a.ErrorCode)
	}
	if a.EntryCount != 4 || a.SkippedCount != 1 || a.EncryptedCount != 1 {
		t.Errorf("archive counts = entries %d skipped %d encrypted %d, want 4 1 1", a.EntryCount, a.SkippedCount, a.EncryptedCount)
	}
	if a.SizeBytes != int64(len(zipBytes)) {
		t.Errorf("archive size_bytes = %d, want %d", a.SizeBytes, len(zipBytes))
	}
	health, err := fx.libs.ArchiveHealth(ctx, fx.lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if health.Count != 1 || health.Skipped != 1 || health.Encrypted != 1 || health.Unreadable != 0 {
		t.Errorf("archive health = %+v, want count 1 skipped 1 encrypted 1 unreadable 0", health)
	}

	// Nothing new under the library root; under DATA_DIR only cover images.
	if got := treeSnapshot(t, fx.root); !sameSnapshot(got, libBefore) {
		t.Errorf("library root changed by the scan:\n before %v\n after  %v", libBefore, got)
	}
	for rel := range treeSnapshot(t, fx.dataDir) {
		if rel == "." || rel == "covers/" || rel == "tmp/" || rel == "./" {
			continue
		}
		if !strings.HasPrefix(rel, "covers"+string(filepath.Separator)) || !strings.HasSuffix(rel, ".img") {
			t.Errorf("unexpected persisted file under DATA_DIR: %s", rel)
		}
	}
}

func sameSnapshot(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestArchiveOverCapEntry: an entry above MaxExtractSize is listed with a
// filename-derived title and no extraction (FR-018).
func TestArchiveOverCapEntry(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	small := epubWith(t, "Small Embedded", false, 0)
	big := epubWith(t, "Big Embedded", false, 8192)
	fx.s.MaxExtractSize = int64(len(small)) + 1
	if int64(len(big)) <= fx.s.MaxExtractSize {
		t.Fatalf("fixture: big (%d) must exceed the cap (%d)", len(big), fx.s.MaxExtractSize)
	}

	fx.put(t, "books.zip", archivetest.Build(
		archivetest.Spec{Name: "Small.epub", Body: small, Method: archivetest.Deflate},
		archivetest.Spec{Name: "Big.epub", Body: big, Method: archivetest.Deflate},
	))
	fx.scan(t, nil)

	titles := fx.titlesByFile(t)
	if titles["Small.epub"] != "Small Embedded" {
		t.Errorf("under-cap entry title = %q, want the embedded title", titles["Small.epub"])
	}
	if got, ok := titles["Big.epub"]; !ok || got != "Big" {
		t.Errorf("over-cap entry title = %q (listed=%v), want the filename-derived %q", got, ok, "Big")
	}
	for _, r := range entryRows(fx.fileRows(t)) {
		if r.Missing || r.Deleted {
			t.Errorf("%s must stay listed and present", *r.Entry)
		}
		if *r.Entry == "Big.epub" && r.Size != int64(len(big)) {
			t.Errorf("over-cap size_bytes = %d, want the uncompressed %d", r.Size, len(big))
		}
	}
}

// TestArchiveDRMEntry: DRM inside an entry is detected and marked, never
// stripped (FR-020, DEC-028): the stored bytes' CRC is the original's.
func TestArchiveDRMEntry(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	locked := drmFixture(t, "epub-content-encrypted.epub")
	fonts := drmFixture(t, "epub-font-obfuscation-only.epub")
	plain := epubWith(t, "Plain Embedded", false, 0)

	fx.put(t, "books.zip", archivetest.Build(
		archivetest.Spec{Name: "Locked.epub", Body: locked, Method: archivetest.Deflate},
		archivetest.Spec{Name: "Fonts.epub", Body: fonts, Method: archivetest.Store},
		archivetest.Spec{Name: "Plain.epub", Body: plain, Method: archivetest.Store},
	))
	fx.scan(t, nil)

	bodies := map[string][]byte{"Locked.epub": locked, "Fonts.epub": fonts, "Plain.epub": plain}
	wantDRM := map[string]bool{"Locked.epub": true, "Fonts.epub": false, "Plain.epub": false}
	entries := entryRows(fx.fileRows(t))
	if len(entries) != 3 {
		t.Fatalf("entry rows = %d, want 3", len(entries))
	}
	for _, r := range entries {
		if r.DRM != wantDRM[*r.Entry] {
			t.Errorf("%s: drm_protected = %v, want %v", *r.Entry, r.DRM, wantDRM[*r.Entry])
		}
		if r.Hash != crcHash(bodies[*r.Entry]) || r.Size != int64(len(bodies[*r.Entry])) {
			t.Errorf("%s: stored identity (%d, %s) differs from the untouched bytes", *r.Entry, r.Size, r.Hash)
		}
	}
}

// TestArchiveProgress: entries count as files and currentFile reads
// "<zip> U+203A <entry>" (FR-017).
func TestArchiveProgress(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	fx.put(t, "fiction/books.zip", archivetest.Build(
		archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune", false, 0)},
		archivetest.Spec{Name: "Messiah.epub", Body: epubWith(t, "Messiah", false, 0)},
	))

	type call struct {
		processed, total int64
		current          string
	}
	var calls []call
	fx.scan(t, func(processed, total int64, current string) {
		calls = append(calls, call{processed, total, current})
	})

	if len(calls) == 0 {
		t.Fatal("no progress calls: the zip's entries were not scanned")
	}
	sawDune, sawMessiah := false, false
	for _, c := range calls {
		if c.total != 2 {
			t.Errorf("progress total = %d, want 2 (entries count as files)", c.total)
		}
		switch c.current {
		case "fiction/books.zip › Dune.epub":
			sawDune = true
		case "fiction/books.zip › Messiah.epub":
			sawMessiah = true
		}
	}
	if !sawDune || !sawMessiah {
		t.Errorf("currentFile values = %v, want both \"fiction/books.zip › <entry>\"", calls)
	}
	if last := calls[len(calls)-1]; last.processed != 2 || last.total != 2 {
		t.Errorf("final progress = %+v, want processed 2 of 2", last)
	}
}

// TestArchiveHealthCounts: library fileCount, filesByFormat and bookCount
// include entries (FR-017).
func TestArchiveHealthCounts(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{})
	ctx := context.Background()
	fx.put(t, "books.zip", archivetest.Build(
		archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune", false, 0)},
		archivetest.Spec{Name: "Dune.pdf", Body: pdfBytes()},
		archivetest.Spec{Name: "Other.epub", Body: epubWith(t, "Other", false, 0), Method: archivetest.Deflate},
	))
	fx.put(t, "Loose.epub", epubWith(t, "Loose", false, 0))
	fx.scan(t, nil)

	total, byFormat, err := fx.libs.FileStats(ctx, fx.lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || byFormat[domain.FileTypeEPUB] != 3 || byFormat[domain.FileTypePDF] != 1 {
		t.Errorf("fileCount = %d byFormat = %v, want 4 with EPUB 3 and PDF 1", total, byFormat)
	}
	books, err := fx.libs.BookCount(ctx, fx.lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if books != 3 {
		t.Errorf("bookCount = %d, want 3 (Dune{epub,pdf}, Other, Loose)", books)
	}
}

// TestScanArchivesOffUnchanged: with the flag off zips are ignored and no
// archive rows exist; an on -> off -> on cycle hides entries without purging
// and restores them with their read status (FR-040, SC-009).
func TestScanArchivesOffUnchanged(t *testing.T) {
	fx := newArchiveFixture(t, archiveOpts{off: true})
	ctx := context.Background()

	fx.put(t, "Loose.epub", epubWith(t, "Loose", false, 0))
	fx.put(t, "fiction/books.zip", archivetest.Build(
		archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune Embedded", false, 0)},
		archivetest.Spec{Name: "Messiah.epub", Body: epubWith(t, "Messiah Embedded", true, 0)},
	))

	// Off: zips ignored exactly as before.
	fx.scan(t, nil)
	if g := fx.bookGroups(t); !sameStrings(g, []string{"Loose.epub"}) {
		t.Fatalf("flag off: books = %q, want only the loose file", g)
	}
	if n := len(fx.archiveRows(t)); n != 0 {
		t.Fatalf("flag off: %d archive rows, want 0", n)
	}

	// On: entries appear.
	fx.lib.ScanArchives = true
	fx.scan(t, nil)
	wantAll := []string{"Loose.epub", "fiction/books.zip!Dune.epub", "fiction/books.zip!Messiah.epub"}
	if g := fx.bookGroups(t); !sameStrings(g, wantAll) {
		t.Fatalf("flag on: books = %q, want %q", g, wantAll)
	}
	if n := len(fx.archiveRows(t)); n != 1 {
		t.Fatalf("flag on: %d archive rows, want 1", n)
	}

	var duneBook int64
	idsBefore := map[string]int64{}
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

	// Off again: entries hidden, never purged; archive rows dropped.
	fx.lib.ScanArchives = false
	fx.scan(t, nil)
	if g := fx.bookGroups(t); !sameStrings(g, []string{"Loose.epub"}) {
		t.Errorf("on->off: visible books = %q, want only the loose file", g)
	}
	entries := entryRows(fx.fileRows(t))
	if len(entries) != 2 {
		t.Fatalf("on->off: %d entry rows kept, want 2 (hidden, not purged)", len(entries))
	}
	for _, r := range entries {
		if !r.Missing && !r.Deleted {
			t.Errorf("on->off: %s is still visible", r.key())
		}
	}
	if n := len(fx.archiveRows(t)); n != 0 {
		t.Errorf("on->off: %d archive rows, want 0 (FR-040)", n)
	}

	// On once more: the same books and files return with their history.
	fx.lib.ScanArchives = true
	fx.scan(t, nil)
	if g := fx.bookGroups(t); !sameStrings(g, wantAll) {
		t.Errorf("off->on: books = %q, want %q", g, wantAll)
	}
	for _, r := range fx.fileRows(t) {
		if r.Missing || r.Deleted {
			t.Errorf("off->on: %s still hidden", r.key())
		}
		if idsBefore[r.key()] != r.BookID {
			t.Errorf("off->on: %s book id %d, want the original %d (no duplicate)", r.key(), r.BookID, idsBefore[r.key()])
		}
	}
	st, err := rs.StatusesFor(ctx, uid, []int64{duneBook})
	if err != nil {
		t.Fatal(err)
	}
	if st[duneBook] != postgres.ReadStatusRead {
		t.Errorf("off->on: read status = %v, want READ kept", st[duneBook])
	}
}
