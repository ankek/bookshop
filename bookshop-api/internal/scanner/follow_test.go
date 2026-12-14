package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/fswalk"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// followFx is a multi-root scan fixture: base/library (primary, logical "."),
// base/library2 (extra root "library2") and base/outside (in no root).
type followFx struct {
	s                          *Scanner
	lib                        *domain.Library
	base, root, root2, outside string
	health                     *fswalk.HealthStore
	rows                       func(t *testing.T) []followRow
}

type followRow struct {
	SubPath          string
	Size, ModUnix    int64
	Missing, Deleted bool
}

func newFollowFx(t *testing.T, paths ...string) *followFx {
	t.Helper()
	pool := postgres.TestPool(t)
	if len(paths) == 0 {
		paths = []string{"."}
	}

	base := t.TempDir()
	fx := &followFx{
		base: base, root: filepath.Join(base, "library"),
		root2: filepath.Join(base, "library2"), outside: filepath.Join(base, "outside"),
		health: &fswalk.HealthStore{},
	}
	imp := filepath.Join(base, "import")
	for _, d := range []string{fx.root, fx.root2, fx.outside, imp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	set := pathx.RootSet{
		Primary: pathx.ContentRoot{Path: fx.root, Primary: true},
		Extras:  []pathx.ContentRoot{{Name: "library2", Path: fx.root2, Explicit: true, Source: pathx.SourceExplicit}},
	}
	resolver, err := pathx.NewMulti(set, imp, false)
	if err != nil {
		t.Fatal(err)
	}

	libs := postgres.NewLibraryStore(pool)
	id, err := libs.Create(context.Background(), postgres.CreateLibraryParams{
		Name:             "Linked",
		Paths:            paths,
		OrganizationMode: domain.ModeAutoDetect,
		AllowedFormats:   []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF, domain.FileTypeCBX},
		FormatPriority:   []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF},
	})
	if err != nil {
		t.Fatal(err)
	}
	fx.lib, err = libs.ByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	fx.s = &Scanner{
		Paths:      resolver,
		Books:      postgres.NewBookStore(pool),
		Extractors: format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}),
		LinkHealth: fx.health,
	}
	fx.rows = func(t *testing.T) []followRow {
		t.Helper()
		rs, err := pool.Query(context.Background(),
			`SELECT bf.file_sub_path, bf.size_bytes, floor(extract(epoch FROM bf.modified_at))::bigint, bf.missing, b.deleted
			   FROM book_files bf JOIN books b ON b.id = bf.book_id ORDER BY bf.file_sub_path`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var out []followRow
		for rs.Next() {
			var r followRow
			if err := rs.Scan(&r.SubPath, &r.Size, &r.ModUnix, &r.Missing, &r.Deleted); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		if err := rs.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return fx
}

func (fx *followFx) scan(t *testing.T) Result {
	t.Helper()
	res, err := fx.s.Scan(context.Background(), fx.lib, nil)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return res
}

func link(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

// live returns the present, non-deleted sub-paths.
func live(rows []followRow) []string {
	var out []string
	for _, r := range rows {
		if !r.Missing && !r.Deleted {
			out = append(out, r.SubPath)
		}
	}
	return out
}

func wantPaths(t *testing.T, rows []followRow, want ...string) {
	t.Helper()
	if got := live(rows); !sameStrings(got, want) {
		t.Fatalf("live sub-paths = %v, want %v (rows %+v)", got, want, rows)
	}
}

// US1 scenario 4: one library spanning the primary root and library2.
func TestFollowScanSpansLibraryAndLibrary2(t *testing.T) {
	fx := newFollowFx(t, ".", "library2")
	writeEPUB(t, fx.root, "a.epub", "A")
	writeEPUB(t, fx.root2, "sub/b.epub", "B")

	res := fx.scan(t)
	if res.FilesFound != 2 || res.BooksCreated != 2 {
		t.Errorf("found=%d created=%d, want 2/2", res.FilesFound, res.BooksCreated)
	}
	wantPaths(t, fx.rows(t), "a.epub", "library2/sub/b.epub")

	again := fx.scan(t)
	if again.BooksCreated+again.FilesAttached+again.BooksRemoved+again.FilesRemoved+again.BooksRestored != 0 {
		t.Errorf("second scan changed something: %+v", again)
	}
}

// FR-016: a directory link into a sibling root is indexed under the link's
// logical path.
func TestFollowDirLinkIndexedUnderLogicalPath(t *testing.T) {
	fx := newFollowFx(t)
	writeEPUB(t, fx.root2, "sub/b.epub", "B")
	link(t, filepath.Join(fx.root2, "sub"), filepath.Join(fx.root, "shelf"))

	res := fx.scan(t)
	wantPaths(t, fx.rows(t), "shelf/b.epub")
	if res.Stats.Followed != 1 {
		t.Errorf("Stats.Followed = %d, want 1", res.Stats.Followed)
	}
}

// FR-016, the known bug: a file link's size and mtime are the target's.
func TestFollowFileLinkTakesTargetSizeAndMtime(t *testing.T) {
	fx := newFollowFx(t)
	writeEPUB(t, fx.root2, "real.epub", "Real title that makes the file larger")
	mt := time.Unix(1_600_000_000, 0)
	target := filepath.Join(fx.root2, "real.epub")
	if err := os.Chtimes(target, mt, mt); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	link(t, target, filepath.Join(fx.root, "l.epub"))

	fx.scan(t)
	rows := fx.rows(t)
	if len(rows) != 1 || rows[0].SubPath != "l.epub" {
		t.Fatalf("rows = %+v, want one l.epub", rows)
	}
	if rows[0].Size != st.Size() {
		t.Errorf("size = %d, want target size %d (Lstat would give the link length)", rows[0].Size, st.Size())
	}
	if rows[0].ModUnix != mt.Unix() {
		t.Errorf("mtime = %d, want target mtime %d", rows[0].ModUnix, mt.Unix())
	}
}

// FR-021: two links to one file are indexed once, under the byte-order-first path.
func TestFollowDuplicateLinksIndexedOnce(t *testing.T) {
	fx := newFollowFx(t)
	writeEPUB(t, fx.root2, "x.epub", "X")
	target := filepath.Join(fx.root2, "x.epub")
	link(t, target, filepath.Join(fx.root, "z.epub"))
	link(t, target, filepath.Join(fx.root, "a.epub"))

	res := fx.scan(t)
	wantPaths(t, fx.rows(t), "a.epub")
	if res.BooksCreated != 1 {
		t.Errorf("BooksCreated = %d, want 1", res.BooksCreated)
	}
}

// FR-020: escape, loop and dangling links are skipped and counted.
func TestFollowEscapeLoopDanglingCounted(t *testing.T) {
	fx := newFollowFx(t)
	writeEPUB(t, fx.root, "ok.epub", "OK")
	writeEPUB(t, fx.outside, "o.epub", "Out")
	link(t, fx.outside, filepath.Join(fx.root, "esc"))                             // escaped dir link
	link(t, filepath.Join(fx.outside, "o.epub"), filepath.Join(fx.root, "e.epub")) // escaped file link
	link(t, filepath.Join(fx.root, "d", ".."), filepath.Join(fx.root, "d", "up"))  // loop
	link(t, filepath.Join(fx.root, "missing"), filepath.Join(fx.root, "dang"))     // dangling

	res := fx.scan(t)
	wantPaths(t, fx.rows(t), "ok.epub")
	if res.Stats.Escaped != 2 {
		t.Errorf("Escaped = %d, want 2", res.Stats.Escaped)
	}
	if res.Stats.Loops != 1 {
		t.Errorf("Loops = %d, want 1", res.Stats.Loops)
	}
	if res.Stats.Dangling != 1 {
		t.Errorf("Dangling = %d, want 1", res.Stats.Dangling)
	}
}

// FR-020 / A35: books under a directory link that turned dangling are kept.
func TestFollowDanglingDirLinkDoesNotSoftDeleteKnownFiles(t *testing.T) {
	fx := newFollowFx(t)
	writeEPUB(t, fx.root, "keep.epub", "Keep")
	writeEPUB(t, fx.root2, "sub/b.epub", "B")
	link(t, filepath.Join(fx.root2, "sub"), filepath.Join(fx.root, "shelf"))
	fx.scan(t)
	wantPaths(t, fx.rows(t), "keep.epub", "shelf/b.epub")

	if err := os.RemoveAll(filepath.Join(fx.root2, "sub")); err != nil {
		t.Fatal(err)
	}
	res := fx.scan(t)
	wantPaths(t, fx.rows(t), "keep.epub", "shelf/b.epub")
	if res.BooksRemoved != 0 || res.FilesRemoved != 0 {
		t.Errorf("removed books=%d files=%d, want 0", res.BooksRemoved, res.FilesRemoved)
	}
	if res.Stats.Dangling != 1 {
		t.Errorf("Dangling = %d, want 1", res.Stats.Dangling)
	}
	if !sameStrings(res.Unreachable, []string{"shelf"}) {
		t.Errorf("Unreachable = %v, want [shelf]", res.Unreachable)
	}
}

// A35: the same for a directory link that now escapes the roots.
func TestFollowEscapedDirLinkDoesNotSoftDeleteKnownFiles(t *testing.T) {
	fx := newFollowFx(t)
	writeEPUB(t, fx.root, "keep.epub", "Keep")
	writeEPUB(t, fx.root2, "sub/b.epub", "B")
	l := filepath.Join(fx.root, "shelf")
	link(t, filepath.Join(fx.root2, "sub"), l)
	fx.scan(t)

	if err := os.Remove(l); err != nil {
		t.Fatal(err)
	}
	link(t, fx.outside, l)
	res := fx.scan(t)
	wantPaths(t, fx.rows(t), "keep.epub", "shelf/b.epub")
	if res.Stats.Escaped != 1 {
		t.Errorf("Escaped = %d, want 1", res.Stats.Escaped)
	}
}

// FR-020: known files under an unreachable link count for the zero-file
// guard, so a library whose only books sit behind a broken link is not
// refused as unreachable (and nothing is deleted).
func TestFollowKnownFilesUnderDanglingLinkCountForZeroFileGuard(t *testing.T) {
	fx := newFollowFx(t)
	writeEPUB(t, fx.root2, "sub/b.epub", "B")
	link(t, filepath.Join(fx.root2, "sub"), filepath.Join(fx.root, "shelf"))
	fx.scan(t)

	if err := os.RemoveAll(filepath.Join(fx.root2, "sub")); err != nil {
		t.Fatal(err)
	}
	_, err := fx.s.Scan(context.Background(), fx.lib, nil)
	if err != nil {
		t.Fatalf("scan = %v, want nil (preserved files count as found)", err)
	}
	wantPaths(t, fx.rows(t), "shelf/b.epub")
}

// A whole library path that is gone is still ErrLibraryUnreachable, and the
// books are untouched.
func TestFollowWholeLibraryPathUnreachableRefused(t *testing.T) {
	fx := newFollowFx(t, ".", "library2")
	writeEPUB(t, fx.root, "a.epub", "A")
	writeEPUB(t, fx.root2, "b.epub", "B")
	fx.scan(t)

	if err := os.RemoveAll(fx.root2); err != nil {
		t.Fatal(err)
	}
	_, err := fx.s.Scan(context.Background(), fx.lib, nil)
	if !errors.Is(err, ErrLibraryUnreachable) {
		t.Fatalf("err = %v, want ErrLibraryUnreachable", err)
	}
	wantPaths(t, fx.rows(t), "a.epub", "library2/b.epub")
}

// A34: health is stored only after a successful full scan.
func TestFollowHealthSetOnlyAfterSuccessfulScan(t *testing.T) {
	fx := newFollowFx(t, ".", "library2")
	writeEPUB(t, fx.root, "a.epub", "A")
	writeEPUB(t, fx.root2, "sub/b.epub", "B")
	link(t, filepath.Join(fx.root2, "sub"), filepath.Join(fx.root, "shelf"))

	fx.health.Set(fx.lib.ID, fswalk.Stats{Followed: 99})
	fx.scan(t)
	if got := fx.health.Get(fx.lib.ID); got.Followed != 1 {
		t.Fatalf("after successful scan Followed = %d, want 1 (stats stored)", got.Followed)
	}

	fx.health.Set(fx.lib.ID, fswalk.Stats{Followed: 77})
	if err := os.RemoveAll(fx.root2); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.s.Scan(context.Background(), fx.lib, nil); !errors.Is(err, ErrLibraryUnreachable) {
		t.Fatalf("err = %v, want ErrLibraryUnreachable", err)
	}
	if got := fx.health.Get(fx.lib.ID); got.Followed != 77 {
		t.Errorf("refused scan changed health: Followed = %d, want 77 untouched", got.Followed)
	}
}

// A second full scan with no change yields a zero diff, links included.
func TestFollowSecondScanZeroDiff(t *testing.T) {
	fx := newFollowFx(t, ".", "library2")
	writeEPUB(t, fx.root, "a.epub", "A")
	writeEPUB(t, fx.root2, "sub/b.epub", "B")
	writeEPUB(t, fx.root2, "c.epub", "C")
	link(t, filepath.Join(fx.root2, "sub"), filepath.Join(fx.root, "shelf"))
	link(t, filepath.Join(fx.root2, "c.epub"), filepath.Join(fx.root, "c-link.epub"))

	first := fx.scan(t)
	if first.BooksCreated == 0 {
		t.Fatal("first scan created nothing")
	}
	wantPaths(t, fx.rows(t), "a.epub", "c-link.epub", "library2/c.epub", "library2/sub/b.epub", "shelf/b.epub")
	before := fx.rows(t)
	second := fx.scan(t)
	if second.BooksCreated+second.FilesAttached+second.BooksRemoved+second.FilesRemoved+second.BooksRestored+second.FilesMoved != 0 {
		t.Errorf("second scan diff = %+v, want zero", second)
	}
	after := fx.rows(t)
	if len(before) != len(after) {
		t.Fatalf("rows %d -> %d", len(before), len(after))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("row %d changed: %+v -> %+v", i, before[i], after[i])
		}
	}
}
