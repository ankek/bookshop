package fswalk

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The 14-row matrix of contracts/follow-walker.md (NFR-002). Each test asserts
// entries, exact counters, sorted Items, Unreachable and (through
// fixture.walk) termination within 2 s.

// Row 1: a/b -> .. is a loop back to the library root.
func TestMatrix01LinkToParentIsLoop(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "top.epub"), "t")
	mustWrite(t, filepath.Join(f.lib, "a", "book.epub"), "b")
	mustLink(t, "..", filepath.Join(f.lib, "a", "b"))

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "a/book.epub", "top.epub")
	assertCounts(t, res.Stats, 1, 0, 1, 0)
	assertItems(t, res.Stats, Item{Path: "a/b", Reason: ReasonLoop})
	assertUnreachable(t, res)
}

// Row 2: self link and mutual links resolve to ELOOP; counted as dangling.
func TestMatrix02SelfAndMutualLinksAreDangling(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "ok.epub"), "ok")
	mustLink(t, "l", filepath.Join(f.lib, "l"))
	mustLink(t, "y", filepath.Join(f.lib, "x"))
	mustLink(t, "x", filepath.Join(f.lib, "y"))

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "ok.epub")
	assertCounts(t, res.Stats, 0, 0, 0, 3)
	assertItems(t, res.Stats,
		Item{Path: "l", Reason: ReasonDangling},
		Item{Path: "x", Reason: ReasonDangling},
		Item{Path: "y", Reason: ReasonDangling})
}

// Row 3: 70 nested real directories hit the depth cap exactly once.
func TestMatrix03DepthLimit(t *testing.T) {
	f := newFixture(t)
	parts := make([]string, 70)
	for i := range parts {
		parts[i] = fmt.Sprintf("d%d", i)
	}
	at := func(n int) string { return filepath.Join(append([]string{f.lib}, parts[:n]...)...) }
	mustWrite(t, filepath.Join(at(1), "b.epub"), "1")
	mustWrite(t, filepath.Join(at(60), "b.epub"), "60")
	mustWrite(t, filepath.Join(at(70), "b.epub"), "70")

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries,
		"d0/b.epub",
		strings.Join(parts[:60], "/")+"/b.epub")
	assertCounts(t, res.Stats, 0, 0, 1, 0)
	if len(res.Stats.Items) != 1 || res.Stats.Items[0].Reason != ReasonDepthLimit {
		t.Errorf("Items = %v, want one SYMLINK_DEPTH_LIMIT", res.Stats.Items)
	}
}

// Row 4: dangling file link and dangling directory link.
func TestMatrix04DanglingLinks(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "ok.epub"), "ok")
	mustLink(t, "missing.epub", filepath.Join(f.lib, "gone.epub"))
	mustLink(t, "missing-dir", filepath.Join(f.lib, "gonedir"))
	want := []Item{{Path: "gone.epub", Reason: ReasonDangling}, {Path: "gonedir", Reason: ReasonDangling}}

	t.Run("no known children", func(t *testing.T) {
		entries, res, err := f.walk(t, ".", Options{})
		if err != nil {
			t.Fatal(err)
		}
		assertLogicals(t, entries, "ok.epub")
		assertCounts(t, res.Stats, 0, 0, 0, 2)
		assertItems(t, res.Stats, want...)
		assertUnreachable(t, res)
	})
	t.Run("known children are unreachable", func(t *testing.T) {
		_, res, err := f.walk(t, ".", Options{KnownDirs: func(l string) bool { return l == "gonedir" }})
		if err != nil {
			t.Fatal(err)
		}
		assertCounts(t, res.Stats, 0, 0, 0, 2)
		assertUnreachable(t, res, "gonedir")
	})
}

// Row 5: links that leave the root set are never entries.
func TestMatrix05EscapingLinks(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "ok.epub"), "ok")
	mustWrite(t, filepath.Join(f.outside, "f.epub"), "outside")
	mustLink(t, filepath.Join(f.outside, "f.epub"), filepath.Join(f.lib, "esc.epub"))
	mustLink(t, f.outside, filepath.Join(f.lib, "escdir"))
	want := []Item{{Path: "esc.epub", Reason: ReasonEscape}, {Path: "escdir", Reason: ReasonEscape}}

	t.Run("plain", func(t *testing.T) {
		entries, res, err := f.walk(t, ".", Options{})
		if err != nil {
			t.Fatal(err)
		}
		assertLogicals(t, entries, "ok.epub")
		assertCounts(t, res.Stats, 0, 2, 0, 0)
		assertItems(t, res.Stats, want...)
		assertUnreachable(t, res)
	})
	t.Run("known children are unreachable", func(t *testing.T) {
		_, res, err := f.walk(t, ".", Options{KnownDirs: func(l string) bool { return l == "escdir" }})
		if err != nil {
			t.Fatal(err)
		}
		assertCounts(t, res.Stats, 0, 2, 0, 0)
		assertUnreachable(t, res, "escdir")
	})
}

// Row 6: two links to one file inside one library give one entry, the
// byte-order-first logical path. followed counts each link path once (A21).
func TestMatrix06TwoLinksToOneFileDedupe(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "real", "book.epub"), "book")
	mustLink(t, filepath.Join("real", "book.epub"), filepath.Join(f.lib, "alink.epub"))
	mustLink(t, filepath.Join("real", "book.epub"), filepath.Join(f.lib, "zlink.epub"))

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "alink.epub")
	if len(entries) == 1 && !entries[0].IsLink {
		t.Error("entry reached through a link must have IsLink set")
	}
	assertCounts(t, res.Stats, 2, 0, 0, 0)
	assertItems(t, res.Stats)
}

// Row 7: the same real file in two libraries is indexed by each (two walks).
func TestMatrix07SameFileInTwoLibraries(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "shared", "book.epub"), "book")
	for _, shelf := range []string{"shelfA", "shelfB"} {
		mustLink(t, filepath.Join(f.lib, "shared", "book.epub"), filepath.Join(f.lib, shelf, "book.epub"))
	}

	a, _, err := f.walk(t, "shelfA", Options{})
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := f.walk(t, "shelfB", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, a, "shelfA/book.epub")
	assertLogicals(t, b, "shelfB/book.epub")
}

// Row 8: a directory link into a sibling root indexes under the link's logical path.
func TestMatrix08DirLinkIntoSiblingRoot(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib2, "ok", "b.epub"), "extra")
	mustLink(t, f.lib2, filepath.Join(f.lib, "linked"))

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "linked/ok/b.epub")
	if len(entries) == 1 && entries[0].Real != filepath.Join(f.lib2, "ok", "b.epub") {
		t.Errorf("Real = %q, want the sibling root path", entries[0].Real)
	}
	assertCounts(t, res.Stats, 1, 0, 0, 0)
	assertItems(t, res.Stats)
}

// Row 9: Entry.Info is the target's, not the link's (FR-016).
func TestMatrix09FileLinkInfoIsTarget(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(f.lib2, "store", "target-file-with-long-name.epub")
	mustWrite(t, target, "0123456789")
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(target, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.lib, "l.epub")
	mustLink(t, target, link)
	li, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}

	entries, _, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Info == nil {
		t.Fatal("Info is nil")
	}
	if e.Info.Size() != 10 || e.Info.Size() == li.Size() {
		t.Errorf("Info.Size = %d, want target size 10 (Lstat size %d)", e.Info.Size(), li.Size())
	}
	if !e.Info.ModTime().Equal(mtime) {
		t.Errorf("Info.ModTime = %v, want %v", e.Info.ModTime(), mtime)
	}
	if !e.Info.Mode().IsRegular() {
		t.Errorf("Info.Mode = %v, want a regular file", e.Info.Mode())
	}
	if !e.IsLink || e.Logical != "l.epub" || e.Real != target || e.Name != "l.epub" {
		t.Errorf("entry = %+v", e)
	}
}

// Row 10: a link to a .zip is an archive candidate; zip internals are untouched.
func TestMatrix10LinkToZipIsArchiveCandidate(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(f.lib2, "pack.zip")
	mustWrite(t, target, "this is not a zip and must never be opened as one")
	mustLink(t, target, filepath.Join(f.lib, "alias.zip"))

	entries, res, err := f.walk(t, ".", Options{ScanArchives: true})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "alias.zip")
	if len(entries) == 1 && (entries[0].Real != target || !entries[0].IsLink) {
		t.Errorf("entry = %+v", entries[0])
	}
	assertCounts(t, res.Stats, 1, 0, 0, 0)

	off, _, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, off)
}

// Row 11: hidden names are skipped before link evaluation (A27).
func TestMatrix11HiddenNamesSkipped(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "real.epub"), "real")
	mustWrite(t, filepath.Join(f.lib, ".hidden.epub"), "h")
	mustWrite(t, filepath.Join(f.lib, ".hid", "inner.epub"), "i")
	mustLink(t, "real.epub", filepath.Join(f.lib, ".alias.epub"))
	mustLink(t, filepath.Join(".hid"), filepath.Join(f.lib, ".dirlink"))
	mustLink(t, "missing.epub", filepath.Join(f.lib, ".broken.epub"))

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "real.epub")
	assertCounts(t, res.Stats, 0, 0, 0, 0)
	assertItems(t, res.Stats)
}

// Row 12: 60 broken links are counted exactly; the sample is capped at 50 and sorted (A22).
func TestMatrix12CountersExactItemsCapped(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "ok.epub"), "ok")
	for i := range 60 {
		mustLink(t, "nowhere.epub", filepath.Join(f.lib, fmt.Sprintf("broken%02d.epub", i)))
	}

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "ok.epub")
	assertCounts(t, res.Stats, 0, 0, 0, 60)
	if len(res.Stats.Items) != MaxItems {
		t.Fatalf("len(Items) = %d, want %d", len(res.Stats.Items), MaxItems)
	}
	assertItems(t, res.Stats, wantBroken(MaxItems)...)
}

func wantBroken(n int) []Item {
	out := make([]Item, n)
	for i := range out {
		out[i] = Item{Path: fmt.Sprintf("broken%02d.epub", i), Reason: ReasonDangling}
	}
	return out
}

// Row 13: chained links are followed when they end inside the set and counted
// as escaped when they end outside. Each link path counts once.
func TestMatrix13ChainedLinks(t *testing.T) {
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "store", "book.epub"), "inside")
	mustWrite(t, filepath.Join(f.outside, "f.epub"), "outside")
	mustLink(t, "a2.epub", filepath.Join(f.lib, "a1.epub"))
	mustLink(t, filepath.Join("store", "book.epub"), filepath.Join(f.lib, "a2.epub"))
	mustLink(t, "b2.epub", filepath.Join(f.lib, "b1.epub"))
	mustLink(t, filepath.Join(f.outside, "f.epub"), filepath.Join(f.lib, "b2.epub"))

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertLogicals(t, entries, "a1.epub")
	assertCounts(t, res.Stats, 2, 2, 0, 0)
	assertItems(t, res.Stats,
		Item{Path: "b1.epub", Reason: ReasonEscape},
		Item{Path: "b2.epub", Reason: ReasonEscape})
}

// Row 14: an unreadable directory is Unreachable and the walk continues.
func TestMatrix14UnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 000 does not restrict root")
	}
	f := newFixture(t)
	mustWrite(t, filepath.Join(f.lib, "ok.epub"), "ok")
	mustWrite(t, filepath.Join(f.lib, "locked", "hidden.epub"), "h")
	mustWrite(t, filepath.Join(f.lib, "zlast", "z.epub"), "z")
	locked := filepath.Join(f.lib, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	entries, res, err := f.walk(t, ".", Options{})
	if err != nil {
		t.Fatalf("an unreadable nested directory must not fail the walk: %v", err)
	}
	assertLogicals(t, entries, "ok.epub", "zlast/z.epub")
	assertUnreachable(t, res, "locked")
	assertCounts(t, res.Stats, 0, 0, 0, 0)
}
