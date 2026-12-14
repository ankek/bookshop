package scanner

// T013 (red until T023): the identity and rescan matrix for entries inside
// zips (SC-004; FR-012..FR-015, FR-035; NFR-008; risk R1). Every subtest
// builds its own world: a library with one zip of three EPUBs (plus a nested
// zip and an encrypted entry, so the archive row carries skipped and
// encrypted counts) and one loose EPUB, scanned once, with read status on one
// book and a MANUAL title lock on another. Zips are synthetic and built in
// memory; archive rows are read with raw SQL.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
)

const identZipSub = "shelf/pack.zip"

var identBase = time.Date(2022, 1, 2, 3, 4, 6, 0, time.UTC)

// rawArchive is one library_archives row read with plain SQL.
type rawArchive struct {
	Size      int64
	Status    string
	Code      *string
	Sig       string
	Kind      string
	Entries   int
	Skipped   int
	Encrypted int
	Last      time.Time
}

func (fx *archiveFixture) rawArchive(t *testing.T, sub string) (rawArchive, bool) {
	t.Helper()
	var a rawArchive
	err := fx.pool.QueryRow(context.Background(),
		`SELECT size_bytes, status, error_code, index_signature, kind,
		        entry_count, skipped_count, encrypted_count, last_scanned_at
		   FROM library_archives WHERE library_id = $1 AND sub_path = $2`, fx.lib.ID, sub).
		Scan(&a.Size, &a.Status, &a.Code, &a.Sig, &a.Kind, &a.Entries, &a.Skipped, &a.Encrypted, &a.Last)
	if errors.Is(err, pgx.ErrNoRows) {
		return rawArchive{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return a, true
}

// entState is the identity-relevant state of one entry row.
type entState struct {
	FileID  int64
	BookID  int64
	Missing bool
	Deleted bool
	Hash    string
	ModUnix int64
}

// entryStates maps "zipSub!entry" to the state of every archive entry row.
func (fx *archiveFixture) entryStates(t *testing.T) map[string]entState {
	t.Helper()
	rows, err := fx.pool.Query(context.Background(),
		`SELECT bf.id, bf.book_id, bf.file_sub_path, bf.archive_entry, bf.missing, b.deleted, bf.file_hash,
		        floor(extract(epoch FROM bf.modified_at))::bigint
		   FROM book_files bf JOIN books b ON b.id = bf.book_id
		  WHERE bf.archive_entry IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]entState{}
	for rows.Next() {
		var (
			st         entState
			sub, entry string
		)
		if err := rows.Scan(&st.FileID, &st.BookID, &sub, &entry, &st.Missing, &st.Deleted, &st.Hash, &st.ModUnix); err != nil {
			t.Fatal(err)
		}
		out[sub+"!"+entry] = st
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// identWorld is a scanned library with history attached to two books.
type identWorld struct {
	fx     *archiveFixture
	a, b   []byte // EPUB bodies of Alpha and Bravo
	c      []byte
	userID int64
	before map[string]entState // entry states right after the first scan
	pre    rawArchive          // archive row right after the first scan
}

func identSpecs(a, b, c []byte, mod time.Time, extra ...archivetest.Spec) []archivetest.Spec {
	specs := []archivetest.Spec{
		{Name: "Alpha.epub", Body: a, Method: archivetest.Deflate, Modified: mod},
		{Name: "Bravo.epub", Body: b, Method: archivetest.Store, Modified: mod},
		{Name: "Charlie.epub", Body: c, Method: archivetest.Deflate, Modified: mod},
		{Name: "nested.zip", Body: []byte("PK-not-descended")},
		{Name: "Secret.epub", Body: []byte("ciphertext"), Encrypted: true},
	}
	return append(specs, extra...)
}

// putZip writes the zip under the library root with a fixed mtime so that
// "changed" and "unchanged" are decided by the test, not by the clock.
func (w *identWorld) putZip(t *testing.T, sub string, b []byte, mtime time.Time) string {
	t.Helper()
	full := w.fx.put(t, sub, b)
	if err := os.Chtimes(full, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return full
}

func newIdentWorld(t *testing.T, o archiveOpts, extra ...archivetest.Spec) *identWorld {
	t.Helper()
	w := &identWorld{
		fx: newArchiveFixture(t, o),
		a:  epubWith(t, "Alpha Embedded", false, 0),
		b:  epubWith(t, "Bravo Embedded", false, 0),
		c:  epubWith(t, "Charlie Embedded", false, 0),
	}
	w.fx.put(t, "loose/Solo.epub", epubWith(t, "Solo Embedded", false, 0))
	w.putZip(t, identZipSub, archivetest.Build(identSpecs(w.a, w.b, w.c, identBase, extra...)...), identBase)
	w.fx.scan(t, nil)

	w.before = w.fx.entryStates(t)
	if len(w.before) != 3 {
		t.Fatalf("setup: first scan produced %d entry rows, want 3 (Alpha, Bravo, Charlie): %+v", len(w.before), w.before)
	}
	pre, ok := w.fx.rawArchive(t, identZipSub)
	if !ok || pre.Status != "OK" || pre.Entries != 3 {
		t.Fatalf("setup: archive row = %+v (present %v), want status OK with 3 entries", pre, ok)
	}
	w.pre = pre

	ctx := context.Background()
	if err := w.fx.pool.QueryRow(ctx,
		`INSERT INTO users (username, password_hash) VALUES ('reader', 'hash') RETURNING id`).Scan(&w.userID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.fx.pool.Exec(ctx,
		`INSERT INTO user_book_status (user_id, book_id, status) VALUES ($1, $2, 'READ')`,
		w.userID, w.state("Alpha.epub").BookID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.fx.pool.Exec(ctx,
		`UPDATE book_metadata SET title = 'Manual Bravo', title_locked = true,
		        field_sources = field_sources || '{"title":"MANUAL"}'::jsonb WHERE book_id = $1`,
		w.state("Bravo.epub").BookID); err != nil {
		t.Fatal(err)
	}
	return w
}

// state is the first-scan state of the entry in the original zip.
func (w *identWorld) state(entry string) entState { return w.before[identZipSub+"!"+entry] }

// assertHistory checks read status and the MANUAL title lock on the books the
// world attached them to (DEC-064).
func (w *identWorld) assertHistory(t *testing.T, alphaBook, bravoBook int64) {
	t.Helper()
	ctx := context.Background()
	var status string
	if err := w.fx.pool.QueryRow(ctx,
		`SELECT status FROM user_book_status WHERE user_id = $1 AND book_id = $2`, w.userID, alphaBook).Scan(&status); err != nil || status != "READ" {
		t.Errorf("read status of book %d = %q (err %v), want READ", alphaBook, status, err)
	}
	var (
		title  string
		locked bool
		src    *string
	)
	if err := w.fx.pool.QueryRow(ctx,
		`SELECT title, title_locked, field_sources->>'title' FROM book_metadata WHERE book_id = $1`, bravoBook).
		Scan(&title, &locked, &src); err != nil {
		t.Fatal(err)
	}
	if title != "Manual Bravo" || !locked || src == nil || *src != "MANUAL" {
		t.Errorf("book %d title = %q locked=%v source=%v, want the MANUAL locked title kept", bravoBook, title, locked, src)
	}
}

// assertSameRows fails unless every named entry kept its file id and book id
// and is neither missing nor hidden.
func (w *identWorld) assertSameRows(t *testing.T, got map[string]entState, sub string, entries ...string) {
	t.Helper()
	for _, e := range entries {
		g, ok := got[sub+"!"+e]
		if !ok {
			t.Errorf("%s!%s: entry row is gone", sub, e)
			continue
		}
		old := w.state(e)
		if g.FileID != old.FileID || g.BookID != old.BookID {
			t.Errorf("%s!%s: identity changed, file %d book %d -> file %d book %d", sub, e, old.FileID, old.BookID, g.FileID, g.BookID)
		}
		if g.Missing || g.Deleted {
			t.Errorf("%s!%s: missing=%v hidden=%v, want present and visible", sub, e, g.Missing, g.Deleted)
		}
	}
}

func (w *identWorld) scanOK(t *testing.T) {
	t.Helper()
	if _, err := w.fx.s.Scan(context.Background(), w.fx.lib, nil); err != nil {
		t.Fatalf("scan: %v", err)
	}
}

// TestArchiveIdentityMatrix pins what must survive each way a zip can change.
func TestArchiveIdentityMatrix(t *testing.T) {
	all := []string{"Alpha.epub", "Bravo.epub", "Charlie.epub"}

	t.Run("Unchanged", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		openedBefore := w.fx.s.Opener.Opened()
		readsBefore := w.fx.s.IndexReads()
		time.Sleep(10 * time.Millisecond) // a rewritten row would show a later last_scanned_at
		w.scanOK(t)

		if n := w.fx.s.Opener.Opened() - openedBefore; n != 0 {
			t.Errorf("unchanged rescan opened %d archives, want 0 (NFR-008)", n)
		}
		if n := w.fx.s.IndexReads() - readsBefore; n != 0 {
			t.Errorf("unchanged rescan read %d zip indexes, want 0 (NFR-008)", n)
		}
		post, ok := w.fx.rawArchive(t, identZipSub)
		if !ok || !post.Last.Equal(w.pre.Last) {
			t.Errorf("archive row rewritten on the fast path: last_scanned_at %v -> %v (present %v), want unchanged (A29)", w.pre.Last, post.Last, ok)
		}
		got := w.fx.entryStates(t)
		w.assertSameRows(t, got, identZipSub, all...)
		w.assertHistory(t, w.state("Alpha.epub").BookID, w.state("Bravo.epub").BookID)
	})

	t.Run("ReplacedInPlaceOneOfThreeChanged", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		newBravo := epubWith(t, "Bravo Embedded v2", false, 64)
		// Every entry gets a new mtime; only Bravo's bytes change (A14).
		later := identBase.Add(48 * time.Hour)
		w.putZip(t, identZipSub, archivetest.Build(identSpecs(w.a, newBravo, w.c, later)...), later)
		time.Sleep(10 * time.Millisecond)
		w.scanOK(t)

		got := w.fx.entryStates(t)
		w.assertSameRows(t, got, identZipSub, all...)
		w.assertHistory(t, w.state("Alpha.epub").BookID, w.state("Bravo.epub").BookID)

		for _, e := range []string{"Alpha.epub", "Charlie.epub"} {
			if g := got[identZipSub+"!"+e]; g.ModUnix != w.state(e).ModUnix || g.Hash != w.state(e).Hash {
				t.Errorf("%s: row refreshed (mod %d hash %s) though its (size, CRC32) did not change; entry mtimes must be ignored (A14)",
					e, g.ModUnix, g.Hash)
			}
		}
		if g := got[identZipSub+"!Bravo.epub"]; g.Hash != crcHash(newBravo) {
			t.Errorf("Bravo.epub: file_hash = %q, want the new CRC %q", g.Hash, crcHash(newBravo))
		}
		post, ok := w.fx.rawArchive(t, identZipSub)
		if !ok || post.Status != "OK" || !post.Last.After(w.pre.Last) {
			t.Errorf("archive row after replace = %+v (present %v), want OK with a later last_scanned_at", post, ok)
		}
	})

	t.Run("WatchedRename", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		const newSub = "shelf/renamed.zip"
		if err := os.Rename(filepath.Join(w.fx.root, identZipSub), filepath.Join(w.fx.root, newSub)); err != nil {
			t.Fatal(err)
		}
		_, err := w.fx.s.ReconcileChanges(context.Background(), w.fx.lib, []FileChange{
			{Kind: ChangeRenamed, SubPath: newSub, OldSubPath: identZipSub},
		})
		if err != nil {
			t.Fatalf("ReconcileChanges: %v", err)
		}

		got := w.fx.entryStates(t)
		w.assertSameRows(t, got, newSub, all...)
		for k := range got {
			if k[:len(identZipSub)] == identZipSub {
				t.Errorf("row %q still keyed by the old zip path after a watched rename", k)
			}
		}
		if _, ok := w.fx.rawArchive(t, identZipSub); ok {
			t.Errorf("archive row still exists under the old path")
		}
		if a, ok := w.fx.rawArchive(t, newSub); !ok || a.Status != "OK" || a.Entries != 3 {
			t.Errorf("archive row under the new path = %+v (present %v), want OK with 3 entries", a, ok)
		}
		w.assertHistory(t, w.state("Alpha.epub").BookID, w.state("Bravo.epub").BookID)
	})

	t.Run("UnwatchedRenameIsHideOldCreateNew", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		const newSub = "shelf/renamed.zip"
		if err := os.Rename(filepath.Join(w.fx.root, identZipSub), filepath.Join(w.fx.root, newSub)); err != nil {
			t.Fatal(err)
		}
		w.scanOK(t)

		got := w.fx.entryStates(t)
		for _, e := range all {
			old, ok := got[identZipSub+"!"+e]
			if !ok || !old.Missing || !old.Deleted || old.FileID != w.state(e).FileID {
				t.Errorf("old %s: %+v (present %v), want the same row missing and its book hidden", e, old, ok)
			}
			nu, ok := got[newSub+"!"+e]
			if !ok || nu.Missing || nu.Deleted {
				t.Errorf("new %s: %+v (present %v), want a fresh visible row", e, nu, ok)
			} else if nu.BookID == w.state(e).BookID || nu.FileID == w.state(e).FileID {
				t.Errorf("new %s reused the old identity (file %d book %d); a full-scan rename is hide + create", e, nu.FileID, nu.BookID)
			}
		}
		if _, ok := w.fx.rawArchive(t, identZipSub); ok {
			t.Errorf("old archive row still exists after the zip left that path")
		}
		if a, ok := w.fx.rawArchive(t, newSub); !ok || a.Status != "OK" {
			t.Errorf("new archive row = %+v (present %v), want OK", a, ok)
		}
		// History stays on the hidden old books (retained, restorable).
		w.assertHistory(t, w.state("Alpha.epub").BookID, w.state("Bravo.epub").BookID)
	})

	t.Run("EntryRemovedThenRestored", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		later := identBase.Add(24 * time.Hour)
		slim := archivetest.Build(
			archivetest.Spec{Name: "Alpha.epub", Body: w.a, Method: archivetest.Deflate, Modified: identBase},
			archivetest.Spec{Name: "Bravo.epub", Body: w.b, Method: archivetest.Store, Modified: identBase},
		)
		w.putZip(t, identZipSub, slim, later)
		w.scanOK(t)

		got := w.fx.entryStates(t)
		w.assertSameRows(t, got, identZipSub, "Alpha.epub", "Bravo.epub")
		if c := got[identZipSub+"!Charlie.epub"]; !c.Missing || !c.Deleted || c.FileID != w.state("Charlie.epub").FileID {
			t.Errorf("Charlie.epub after removal: %+v, want the row kept, missing, its book hidden (FR-014)", c)
		}
		if a, ok := w.fx.rawArchive(t, identZipSub); !ok || a.Status != "OK" || a.Entries != 2 {
			t.Errorf("archive row = %+v (present %v), want OK with 2 entries", a, ok)
		}
		w.assertHistory(t, w.state("Alpha.epub").BookID, w.state("Bravo.epub").BookID)

		// The entry returns: same row, same book, visible again.
		w.putZip(t, identZipSub, archivetest.Build(identSpecs(w.a, w.b, w.c, identBase)...), later.Add(24*time.Hour))
		w.scanOK(t)
		w.assertSameRows(t, w.fx.entryStates(t), identZipSub, all...)
	})

	t.Run("ZipRemovedThenRestored", func(t *testing.T) {
		w := newIdentWorld(t, archiveOpts{})
		if err := os.Remove(filepath.Join(w.fx.root, identZipSub)); err != nil {
			t.Fatal(err)
		}
		w.scanOK(t)

		got := w.fx.entryStates(t)
		for _, e := range all {
			if g, ok := got[identZipSub+"!"+e]; !ok || !g.Missing || !g.Deleted || g.FileID != w.state(e).FileID {
				t.Errorf("%s after the zip was removed: %+v (present %v), want the row kept, missing, book hidden (FR-015)", e, g, ok)
			}
		}
		if _, ok := w.fx.rawArchive(t, identZipSub); ok {
			t.Errorf("archive row still exists after the zip was removed from disk")
		}
		for _, r := range w.fx.fileRows(t) {
			if r.Entry == nil && (r.Missing || r.Deleted) {
				t.Errorf("loose file %s was touched by the zip removal: %+v", r.SubPath, r)
			}
		}

		w.putZip(t, identZipSub, archivetest.Build(identSpecs(w.a, w.b, w.c, identBase)...), identBase)
		w.scanOK(t)
		w.assertSameRows(t, w.fx.entryStates(t), identZipSub, all...)
		w.assertHistory(t, w.state("Alpha.epub").BookID, w.state("Bravo.epub").BookID)
	})

	t.Run("IndexSignatureChangeRereadsUnchangedZip", func(t *testing.T) {
		// Only EPUB is allowed at first, so the PDF inside the zip is ignored.
		w := newIdentWorld(t,
			archiveOpts{
				allowed:  []domain.FileType{domain.FileTypeEPUB},
				priority: []domain.FileType{domain.FileTypeEPUB},
			},
			archivetest.Spec{Name: "Other.pdf", Body: pdfBytes(), Method: archivetest.Store, Modified: identBase})

		// The library now allows PDF; the zip itself is untouched.
		w.fx.lib.AllowedFormats = append(w.fx.lib.AllowedFormats, domain.FileTypePDF)
		openedBefore := w.fx.s.Opener.Opened()
		readsBefore := w.fx.s.IndexReads()
		w.scanOK(t)

		if n := w.fx.s.IndexReads() - readsBefore; n != 1 {
			t.Errorf("rescan after allowing PDF read %d zip indexes, want 1 (only the signature-changed zip)", n)
		}
		if n := w.fx.s.Opener.Opened() - openedBefore; n != 1 {
			t.Errorf("rescan after allowing PDF opened %d archives, want 1 (index_signature changed, A2)", n)
		}
		got := w.fx.entryStates(t)
		w.assertSameRows(t, got, identZipSub, all...)
		if _, ok := got[identZipSub+"!Other.pdf"]; !ok {
			t.Errorf("Other.pdf has no entry row after PDF became allowed; keys = %v", len(got))
		}
		post, ok := w.fx.rawArchive(t, identZipSub)
		if !ok || post.Sig == w.pre.Sig {
			t.Errorf("index_signature = %q (present %v), want it to change from %q", post.Sig, ok, w.pre.Sig)
		}
	})
}
