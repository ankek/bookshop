package scanner

// T023: the fast path, the per-entry diff and zip handling in ReconcileChanges
// (FR-012..FR-015, FR-035; A14, A29, A42; NFR-008). The identity matrix in
// archives_identity_test.go covers the headline cases; these pin the edges.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// A zip whose size and mtime match but whose stored index signature differs
// is re-read; one that matches on all three is not, and an UNREADABLE row
// never takes the fast path even when size and mtime match.
func TestArchiveFastPathEdges(t *testing.T) {
	t.Run("UnreadableRowNeverFastPaths", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		if _, err := w.fx.pool.Exec(context.Background(),
			`UPDATE library_archives SET status = 'UNREADABLE', error_code = 'IO_ERROR' WHERE library_id = $1`, w.fx.lib.ID); err != nil {
			t.Fatal(err)
		}
		w.scanOK(t)
		// Only a re-read can turn the row back to OK and rewrite it.
		if a, ok := w.fx.rawArchive(t, identZipSub); !ok || a.Status != "OK" || !a.Last.After(w.pre.Last) {
			t.Errorf("archive row = %+v (present %v), want OK and rewritten after the re-read (A42)", a, ok)
		}
	})

	t.Run("ContainerRowKeepsExactStat", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		st, err := os.Stat(filepath.Join(w.fx.root, identZipSub))
		if err != nil {
			t.Fatal(err)
		}
		a := w.fx.archiveRows(t)[identZipSub]
		if a.SizeBytes != st.Size() || a.ModifiedAt.Unix() != st.ModTime().Unix() || a.ModifiedAt.Nanosecond() != 0 {
			t.Errorf("row size/mtime = %d/%v, want the zip's stat %d/%d whole seconds", a.SizeBytes, a.ModifiedAt, st.Size(), st.ModTime().Unix())
		}
		if a.IndexSignature == "" {
			t.Errorf("index_signature is empty, want it stored")
		}
	})
}

// A changed zip: a new entry attaches, an absent one goes missing, the others
// keep identity (new -> create, absent -> missing, unchanged untouched).
func TestArchiveDiffNewAndAbsent(t *testing.T) {
	w := newIdentWorld(t, archiveOpts{})
	delta := epubWith(t, "Delta Embedded", false, 0)
	later := identBase.Add(time.Hour)
	specs := []archivetest.Spec{
		{Name: "Alpha.epub", Body: w.a, Method: archivetest.Deflate, Modified: later},
		{Name: "Charlie.epub", Body: w.c, Method: archivetest.Deflate, Modified: later},
		{Name: "Delta.epub", Body: delta, Method: archivetest.Deflate, Modified: later},
	}
	w.putZip(t, identZipSub, archivetest.Build(specs...), later)
	w.scanOK(t)

	got := w.fx.entryStates(t)
	w.assertSameRows(t, got, identZipSub, "Alpha.epub", "Charlie.epub")
	if b := got[identZipSub+"!Bravo.epub"]; !b.Missing || b.FileID != w.state("Bravo.epub").FileID {
		t.Errorf("Bravo.epub = %+v, want the same row flagged missing", b)
	}
	if d, ok := got[identZipSub+"!Delta.epub"]; !ok || d.Missing || d.Deleted {
		t.Errorf("Delta.epub = %+v (present %v), want a new visible row", d, ok)
	}
}

// ReconcileChanges on a deleted zip flags every present entry missing and
// removes the archive row; other zips are untouched.
func TestReconcileChangesDeletedZip(t *testing.T) {
	w := newIdentWorld(t, archiveOpts{})
	other := "shelf/other.zip"
	w.putZip(t, other, archivetest.Build(archivetest.Spec{Name: "Omega.epub", Body: epubWith(t, "Omega Embedded", false, 0), Method: archivetest.Deflate}), identBase)
	w.scanOK(t)

	if err := os.Remove(filepath.Join(w.fx.root, identZipSub)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.fx.s.ReconcileChanges(context.Background(), w.fx.lib, []FileChange{{Kind: ChangeDeleted, SubPath: identZipSub}}); err != nil {
		t.Fatal(err)
	}
	got := w.fx.entryStates(t)
	for _, e := range []string{"Alpha.epub", "Bravo.epub", "Charlie.epub"} {
		if g := got[identZipSub+"!"+e]; !g.Missing {
			t.Errorf("%s = %+v, want missing", e, g)
		}
	}
	if g := got[other+"!Omega.epub"]; g.Missing || g.Deleted {
		t.Errorf("Omega.epub = %+v, want untouched", g)
	}
	if _, ok := w.fx.rawArchive(t, identZipSub); ok {
		t.Errorf("archive row of the deleted zip still exists")
	}
	if _, ok := w.fx.rawArchive(t, other); !ok {
		t.Errorf("archive row of the other zip was removed")
	}
}

// A truncated new zip is recorded UNREADABLE with no entries and changes
// nothing else; the completed copy then indexes normally.
func TestReconcileChangesTruncatedThenComplete(t *testing.T) {
	w := newIdentWorld(t, archiveOpts{})
	full := archivetest.Build(archivetest.Spec{Name: "Omega.epub", Body: epubWith(t, "Omega Embedded", false, 0), Method: archivetest.Deflate})
	const sub = "shelf/new.zip"
	w.putZip(t, sub, full[:len(full)/2], identBase)
	ch := []FileChange{{Kind: ChangeCreated, SubPath: sub}}
	if _, err := w.fx.s.ReconcileChanges(context.Background(), w.fx.lib, ch); err != nil {
		t.Fatal(err)
	}
	if a, ok := w.fx.rawArchive(t, sub); !ok || a.Status != "UNREADABLE" || a.Entries != 0 {
		t.Fatalf("truncated zip row = %+v (present %v), want UNREADABLE with 0 entries", a, ok)
	}
	w.assertSameRows(t, w.fx.entryStates(t), identZipSub, "Alpha.epub", "Bravo.epub", "Charlie.epub")

	w.putZip(t, sub, full, identBase.Add(time.Minute))
	ch[0].Kind = ChangeModified
	if _, err := w.fx.s.ReconcileChanges(context.Background(), w.fx.lib, ch); err != nil {
		t.Fatal(err)
	}
	if a, ok := w.fx.rawArchive(t, sub); !ok || a.Status != "OK" || a.Entries != 1 {
		t.Errorf("completed zip row = %+v (present %v), want OK with 1 entry", a, ok)
	}
}
