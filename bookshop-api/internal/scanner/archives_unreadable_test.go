package scanner

// T013 (red until T016): an unreadable zip is not a gone zip (SC-005; FR-016;
// A9, A28, A33; risk R2). A zip that was readable and becomes unreadable
// leaves every entry row non-missing and its books visible, flips the archive
// row to UNREADABLE with the right code (keeping the last known counts),
// counts the preserved entries for the zero-file guard, and a later readable
// scan resumes normal diffing. Fixtures are synthetic zips built in memory.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

func manyEntries(n int) []byte {
	specs := make([]archivetest.Spec, n)
	for i := range specs {
		specs[i] = archivetest.Spec{Name: fmt.Sprintf("n%05d.txt", i)}
	}
	return archivetest.Build(specs...)
}

func TestArchiveUnreadableIsNotGone(t *testing.T) {
	type breakage struct {
		name string
		code string
		// apply breaks the zip (the world's zip is at identZipSub); good is
		// the original bytes.
		apply func(t *testing.T, w *identWorld, good []byte)
		skip  func() string
	}
	later := identBase.Add(72 * time.Hour)

	cases := []breakage{
		{name: "Truncated", code: "CORRUPT", apply: func(t *testing.T, w *identWorld, good []byte) {
			w.putZip(t, identZipSub, good[:len(good)-30], later) // end-of-central-directory cut off
		}},
		{name: "Garbage", code: "CORRUPT", apply: func(t *testing.T, w *identWorld, good []byte) {
			w.putZip(t, identZipSub, bytes.Repeat([]byte("not a zip at all "), 300), later)
		}},
		{name: "MidCopyPrefix", code: "CORRUPT", apply: func(t *testing.T, w *identWorld, good []byte) {
			w.putZip(t, identZipSub, good[:len(good)/3], later) // a copy still in flight
		}},
		{name: "PermissionDenied", code: "IO_ERROR",
			skip: func() string {
				if os.Geteuid() == 0 {
					return "chmod 000 does not stop root"
				}
				return ""
			},
			apply: func(t *testing.T, w *identWorld, good []byte) {
				full := w.putZip(t, identZipSub, good, later) // same bytes, new mtime: not the fast path
				if err := os.Chmod(full, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(full, 0o644) })
			}},
		{name: "IndexTimeout", code: "TIMEOUT", apply: func(t *testing.T, w *identWorld, good []byte) {
			// A just-below-the-cap zip whose index cannot be read within 1ns.
			w.fx.s.Opener.Limits.IndexTimeout = time.Nanosecond
			w.putZip(t, identZipSub, manyEntries(9_000), later)
		}},
		{name: "TooManyEntries", code: "TOO_MANY_ENTRIES", apply: func(t *testing.T, w *identWorld, good []byte) {
			w.putZip(t, identZipSub, manyEntries(10_001), later)
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.skip != nil {
				if why := c.skip(); why != "" {
					// Root cannot be denied by mode bits; run the rest of the
					// matrix and report the gap in the test name only.
					t.Logf("not exercised: %s", why)
					return
				}
			}
			w := newIdentWorld(t, archiveOpts{})
			good, err := os.ReadFile(filepath.Join(w.fx.root, identZipSub))
			if err != nil {
				t.Fatal(err)
			}

			c.apply(t, w, good)
			// The library holds only this zip's entries plus one loose book,
			// so the zero-file guard is not what saves the books; the preserved
			// entries must still be counted as found for it (A9).
			res, err := w.fx.s.Scan(t.Context(), w.fx.lib, nil)
			if err != nil {
				t.Fatalf("scan of a library with an unreadable zip: %v", err)
			}
			_ = res

			got := w.fx.entryStates(t)
			w.assertSameRows(t, got, identZipSub, "Alpha.epub", "Bravo.epub", "Charlie.epub")
			w.assertHistory(t, w.state("Alpha.epub").BookID, w.state("Bravo.epub").BookID)

			post, ok := w.fx.rawArchive(t, identZipSub)
			switch {
			case !ok:
				t.Errorf("archive row is gone, want an UNREADABLE row")
			case post.Status != "UNREADABLE":
				t.Errorf("archive status = %q, want UNREADABLE", post.Status)
			case post.Code == nil || *post.Code != c.code:
				t.Errorf("archive error_code = %v, want %s", post.Code, c.code)
			}
			if ok && (post.Entries != w.pre.Entries || post.Skipped != w.pre.Skipped || post.Encrypted != w.pre.Encrypted) {
				t.Errorf("unreadable row counts entries/skipped/encrypted = %d/%d/%d, want the last known %d/%d/%d (A28)",
					post.Entries, post.Skipped, post.Encrypted, w.pre.Entries, w.pre.Skipped, w.pre.Encrypted)
			}
			if ok && post.Kind != w.pre.Kind {
				t.Errorf("unreadable row kind = %q, want the last known %q", post.Kind, w.pre.Kind)
			}

			// Health counts it (NFR-014).
			h, err := w.fx.libs.ArchiveHealth(t.Context(), w.fx.lib.ID)
			if err != nil {
				t.Fatal(err)
			}
			if h.Unreadable != 1 {
				t.Errorf("health unreadable = %d, want 1", h.Unreadable)
			}

			// A later readable scan resumes normal diffing: the restored zip
			// lacks Charlie, so exactly Charlie goes missing now.
			w.fx.s.Opener.Limits.IndexTimeout = 30 * time.Second
			if err := os.Chmod(filepath.Join(w.fx.root, identZipSub), 0o644); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			slim := archivetest.Build(identSpecs(w.a, w.b, nil, identBase)[:2]...)
			w.putZip(t, identZipSub, slim, later.Add(24*time.Hour))
			w.scanOK(t)

			after := w.fx.entryStates(t)
			w.assertSameRows(t, after, identZipSub, "Alpha.epub", "Bravo.epub")
			if ch := after[identZipSub+"!Charlie.epub"]; !ch.Missing || !ch.Deleted {
				t.Errorf("Charlie.epub after a readable scan without it: %+v, want missing and hidden", ch)
			}
			if a, ok := w.fx.rawArchive(t, identZipSub); !ok || a.Status != "OK" || a.Code != nil || a.Entries != 2 {
				t.Errorf("archive row after recovery = %+v (present %v), want OK, no error code, 2 entries", a, ok)
			}
		})
	}

	t.Run("NeverReadableZipHasRowAndNoBooks", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{})
		fx.put(t, "Loose.epub", epubWith(t, "Loose", false, 0))
		fx.put(t, "broken/never.zip", bytes.Repeat([]byte("garbage"), 100))
		fx.scan(t, nil)

		a, ok := fx.rawArchive(t, "broken/never.zip")
		switch {
		case !ok:
			t.Fatalf("no archive row for a never-readable zip, want an UNREADABLE row (A33)")
		case a.Status != "UNREADABLE" || a.Code == nil || *a.Code != "CORRUPT":
			t.Errorf("archive row = status %q code %v, want UNREADABLE / CORRUPT", a.Status, a.Code)
		}
		if n := len(fx.entryStates(t)); n != 0 {
			t.Errorf("entry rows = %d, want 0 for a never-readable zip", n)
		}
		if groups := fx.bookGroups(t); !sameStrings(groups, []string{"Loose.epub"}) {
			t.Errorf("books = %q, want only the loose book", groups)
		}
	})

	t.Run("OnlyUnreadableZipsIsNotUnreachable", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		// Drop the loose book's file too, so nothing but the zip is on disk.
		if err := os.RemoveAll(filepath.Join(w.fx.root, "loose")); err != nil {
			t.Fatal(err)
		}
		good, err := os.ReadFile(filepath.Join(w.fx.root, identZipSub))
		if err != nil {
			t.Fatal(err)
		}
		w.putZip(t, identZipSub, good[:len(good)/2], later)

		if _, err := w.fx.s.Scan(t.Context(), w.fx.lib, nil); errors.Is(err, ErrLibraryUnreachable) {
			t.Fatalf("a library whose only zip is unreadable returned ErrLibraryUnreachable; its %d preserved entries must count as found (A9)", 3)
		} else if err != nil {
			t.Fatalf("scan: %v", err)
		}
		w.assertSameRows(t, w.fx.entryStates(t), identZipSub, "Alpha.epub", "Bravo.epub", "Charlie.epub")
	})

	t.Run("UnmountedNASStillTripsTheGuard", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		// 0 files found and 0 preserved on an existing, empty root: the
		// unmounted-share signature.
		for _, p := range []string{"loose", "shelf"} {
			if err := os.RemoveAll(filepath.Join(w.fx.root, p)); err != nil {
				t.Fatal(err)
			}
		}
		_, err := w.fx.s.Scan(t.Context(), w.fx.lib, nil)
		if !errors.Is(err, ErrLibraryUnreachable) {
			t.Fatalf("scan of an emptied library: err = %v, want ErrLibraryUnreachable", err)
		}
		// Nothing changed: the guard fires before any write.
		w.assertSameRows(t, w.fx.entryStates(t), identZipSub, "Alpha.epub", "Bravo.epub", "Charlie.epub")
		if a, ok := w.fx.rawArchive(t, identZipSub); !ok || a.Status != "OK" {
			t.Errorf("archive row after a refused scan = %+v (present %v), want untouched OK", a, ok)
		}
	})
}
