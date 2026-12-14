package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// T015 (red until T016): store mutations behind hide, unhide, keeper change and
// dismissals. FR-002, FR-024..FR-027, NFR-002, NFR-003. Fixtures are synthetic.
// Every test is a top-level Test* with its own environment (one DB, one server).

type dupMutEnv struct {
	*dupReadEnv
	actor postgres.Actor
	uid   int64
}

func newDupMutEnv(t *testing.T) *dupMutEnv {
	t.Helper()
	e := newDupReadEnv(t, domain.FileTypeEPUB)
	uid, err := postgres.NewUserStore(e.pool).Create(e.ctx, postgres.CreateParams{
		Username: "dup-mut-admin", PasswordHash: "x", Admin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &dupMutEnv{dupReadEnv: e, actor: postgres.Actor{UserID: uid, Username: "dup-mut-admin"}, uid: uid}
}

// book adds a minimal synthetic book to the given library.
func (e *dupMutEnv) book(t *testing.T, lib int64, title string) int64 {
	t.Helper()
	return e.add(t, lib, domain.BookMetadata{Title: title}, []string{"Author " + title},
		dupLoose(title+".epub", domain.FileTypeEPUB, 10))
}

func (e *dupMutEnv) mkBooks(t *testing.T, lib int64, titles ...string) []int64 {
	t.Helper()
	ids := make([]int64, len(titles))
	for i, ti := range titles {
		ids[i] = e.book(t, lib, ti)
	}
	return ids
}

func (e *dupMutEnv) otherLibrary(t *testing.T) int64 {
	t.Helper()
	id, err := postgres.NewLibraryStore(e.pool).Create(e.ctx, postgres.CreateLibraryParams{
		Name: "dup-mut-other", Paths: []string{"/other"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// hide marks ids hidden under keeper by direct SQL (test setup only).
func (e *dupMutEnv) hideDirect(t *testing.T, keeper int64, ids ...int64) {
	t.Helper()
	e.exec(t, `UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = ANY($1)`, ids, keeper)
}

// state returns (duplicate_of, hidden) for a book; keeper is 0 when NULL.
func (e *dupMutEnv) state(t *testing.T, id int64) (keeper int64, hiddenAt *time.Time) {
	t.Helper()
	var k *int64
	if err := e.pool.QueryRow(e.ctx,
		`SELECT duplicate_of, duplicate_hidden_at FROM books WHERE id = $1`, id).Scan(&k, &hiddenAt); err != nil {
		t.Fatal(err)
	}
	if k != nil {
		keeper = *k
	}
	return keeper, hiddenAt
}

// snapshot renders every books row's mutable duplicate state, in id order.
func (e *dupMutEnv) snapshot(t *testing.T) string {
	t.Helper()
	rows, err := e.pool.Query(e.ctx,
		`SELECT id, duplicate_of, duplicate_hidden_at, deleted, updated_at FROM books ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		var id int64
		var k *int64
		var h, u *time.Time
		var del bool
		if err := rows.Scan(&id, &k, &h, &del, &u); err != nil {
			t.Fatal(err)
		}
		kv := "nil"
		if k != nil {
			kv = fmt.Sprint(*k)
		}
		fmt.Fprintf(&sb, "%d|%s|%v|%v|%v\n", id, kv, h, del, u)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

func (e *dupMutEnv) dismissalCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM book_duplicate_dismissals`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertInvariants is the post-condition after every mutation: no chain (every
// duplicate_of target has duplicate_of IS NULL), a hidden copy never crosses a
// library, and hidden_at is set exactly when duplicate_of is.
func (e *dupMutEnv) assertInvariants(t *testing.T) {
	t.Helper()
	var chains, cross, badStamp int
	if err := e.pool.QueryRow(e.ctx, `
SELECT (SELECT count(*) FROM books c JOIN books k ON k.id = c.duplicate_of WHERE k.duplicate_of IS NOT NULL),
       (SELECT count(*) FROM books c JOIN books k ON k.id = c.duplicate_of WHERE k.library_id <> c.library_id),
       (SELECT count(*) FROM books WHERE (duplicate_of IS NULL) <> (duplicate_hidden_at IS NULL))`).
		Scan(&chains, &cross, &badStamp); err != nil {
		t.Fatal(err)
	}
	if chains != 0 {
		t.Errorf("invariant: %d duplicate_of targets are themselves hidden (chain, A7)", chains)
	}
	if cross != 0 {
		t.Errorf("invariant: %d hidden copies point at a keeper in another library (FR-002)", cross)
	}
	if badStamp != 0 {
		t.Errorf("invariant: %d rows where duplicate_of and duplicate_hidden_at are not set together", badStamp)
	}
}

func sortedCopy(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// ---- Hide -------------------------------------------------------------------

func TestHideWritesDuplicateOf(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper", "copy one", "copy two", "bystander")
	keeper, c1, c2, by := ids[0], ids[1], ids[2], ids[3]
	e.exec(t, `UPDATE books SET updated_at = now() - interval '1 hour'`)
	var before time.Time
	if err := e.pool.QueryRow(e.ctx, `SELECT updated_at FROM books WHERE id = $1`, keeper).Scan(&before); err != nil {
		t.Fatal(err)
	}

	res, err := e.books.Hide(e.ctx, e.lib, []postgres.HideGroup{{KeeperID: keeper, BookIDs: []int64{c2, c1}}}, e.actor)
	if err != nil {
		t.Fatalf("Hide: %v", err)
	}
	if res.Hidden != 2 || res.Unchanged != 0 || res.Groups != 1 {
		t.Errorf("result = %+v, want Hidden 2 Unchanged 0 Groups 1", res)
	}
	if !slices.Equal(res.HiddenIDs, sortedCopy([]int64{c1, c2})) {
		t.Errorf("HiddenIDs = %v, want %v ascending", res.HiddenIDs, sortedCopy([]int64{c1, c2}))
	}
	for _, c := range []int64{c1, c2} {
		k, at := e.state(t, c)
		if k != keeper || at == nil {
			t.Errorf("copy %d: duplicate_of = %d hidden_at = %v, want %d and a timestamp", c, k, at, keeper)
		}
	}
	for _, id := range []int64{keeper, by} {
		if k, at := e.state(t, id); k != 0 || at != nil {
			t.Errorf("book %d must stay visible, got duplicate_of %d hidden_at %v", id, k, at)
		}
	}
	var after time.Time
	if err := e.pool.QueryRow(e.ctx, `SELECT updated_at FROM books WHERE id = $1`, keeper).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !after.After(before) {
		t.Errorf("keeper updated_at not bumped although its hiddenCopyCount changed (A30)")
	}
	e.assertInvariants(t)
}

func TestHideAllOrNothing500Groups(t *testing.T) {
	e := newDupMutEnv(t)
	const n = 500
	var ids []int64
	rows, err := e.pool.Query(e.ctx,
		`INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, $2) RETURNING id`, e.lib, 2*n)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	slices.Sort(ids)
	if len(ids) != 2*n {
		t.Fatalf("seeded %d books, want %d", len(ids), 2*n)
	}
	groups := make([]postgres.HideGroup, n)
	for i := range groups {
		groups[i] = postgres.HideGroup{KeeperID: ids[2*i], BookIDs: []int64{ids[2*i+1]}}
	}

	// Happy path first, with a time bound (T016: set-based, one transaction).
	start := time.Now()
	res, err := e.books.Hide(e.ctx, e.lib, groups, e.actor)
	if err != nil {
		t.Fatalf("Hide 500 groups: %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("hide of %d groups took %v, want <= 2s (NFR-003)", n, took)
	}
	if res.Hidden != n || res.Groups != n {
		t.Errorf("result = %+v, want Hidden %d Groups %d", res, n, n)
	}
	e.assertInvariants(t)

	// Reset, poison one member in the middle, and expect no row to change.
	e.exec(t, `UPDATE books SET duplicate_of = NULL, duplicate_hidden_at = NULL`)
	poisoned := groups[n/2].BookIDs[0]
	e.exec(t, `UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, poisoned)
	before := e.snapshot(t)

	_, err = e.books.Hide(e.ctx, e.lib, groups, e.actor)
	if !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("Hide with one deleted member in 500 groups: err = %v, want ErrNotFound", err)
	}
	if after := e.snapshot(t); after != before {
		t.Errorf("a failed bulk hide changed rows: not all-or-nothing (FR-024)")
	}
}

func TestHideSameKeeperIsNoOp(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper", "copy", "fresh")
	keeper, copyID, fresh := ids[0], ids[1], ids[2]
	e.hideDirect(t, keeper, copyID)
	_, atBefore := e.state(t, copyID)

	res, err := e.books.Hide(e.ctx, e.lib,
		[]postgres.HideGroup{{KeeperID: keeper, BookIDs: []int64{copyID, fresh}}}, e.actor)
	if err != nil {
		t.Fatalf("Hide: %v", err)
	}
	if res.Hidden != 1 || res.Unchanged != 1 || !slices.Equal(res.HiddenIDs, []int64{fresh}) {
		t.Errorf("result = %+v, want Hidden 1 (only %d) Unchanged 1", res, fresh)
	}
	if k, at := e.state(t, copyID); k != keeper || at == nil || !at.Equal(*atBefore) {
		t.Errorf("re-hide under the same keeper must not touch the copy: duplicate_of %d hidden_at %v (was %v)", k, at, atBefore)
	}

	// Fully repeated request: everything unchanged, nothing hidden.
	snap := e.snapshot(t)
	res, err = e.books.Hide(e.ctx, e.lib,
		[]postgres.HideGroup{{KeeperID: keeper, BookIDs: []int64{copyID, fresh}}}, e.actor)
	if err != nil {
		t.Fatalf("repeat Hide: %v", err)
	}
	if res.Hidden != 0 || res.Unchanged != 2 || len(res.HiddenIDs) != 0 {
		t.Errorf("repeat result = %+v, want Hidden 0 Unchanged 2", res)
	}
	if e.snapshot(t) != snap {
		t.Errorf("a no-op hide changed rows (including updated_at, A30)")
	}
	e.assertInvariants(t)
}

func TestHideDifferentKeeperIsStateConflict(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper one", "keeper two", "copy", "other")
	k1, k2, c, other := ids[0], ids[1], ids[2], ids[3]
	e.hideDirect(t, k1, c)
	before := e.snapshot(t)

	_, err := e.books.Hide(e.ctx, e.lib,
		[]postgres.HideGroup{{KeeperID: k2, BookIDs: []int64{other, c}}}, e.actor)
	if !errors.Is(err, postgres.ErrStateConflict) {
		t.Fatalf("hide of a copy held by another keeper: err = %v, want ErrStateConflict (A14)", err)
	}
	if e.snapshot(t) != before {
		t.Errorf("conflicting hide must change nothing, including %d", other)
	}
}

func TestHideKeeperInvalid(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "member", "good keeper", "deleted keeper", "hidden keeper", "holder")
	member, _, deletedK, hiddenK, holder := ids[0], ids[1], ids[2], ids[3], ids[4]
	foreignLib := e.otherLibrary(t)
	foreignK := e.book(t, foreignLib, "foreign keeper")
	e.exec(t, `UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, deletedK)
	e.hideDirect(t, holder, hiddenK)

	cases := []struct {
		name  string
		group postgres.HideGroup
	}{
		{"deleted keeper", postgres.HideGroup{KeeperID: deletedK, BookIDs: []int64{member}}},
		{"hidden keeper", postgres.HideGroup{KeeperID: hiddenK, BookIDs: []int64{member}}},
		{"keeper in another library", postgres.HideGroup{KeeperID: foreignK, BookIDs: []int64{member}}},
		{"keeper in its own list", postgres.HideGroup{KeeperID: member, BookIDs: []int64{member}}},
	}
	before := e.snapshot(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.books.Hide(e.ctx, e.lib, []postgres.HideGroup{tc.group}, e.actor)
			if !errors.Is(err, postgres.ErrKeeperInvalid) {
				t.Errorf("err = %v, want ErrKeeperInvalid (A19)", err)
			}
			if e.snapshot(t) != before {
				t.Errorf("an invalid keeper must change nothing")
			}
		})
	}
}

func TestHideMemberNotFound(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper", "member", "gone")
	keeper, member, gone := ids[0], ids[1], ids[2]
	foreign := e.book(t, e.otherLibrary(t), "foreign member")
	e.exec(t, `UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, gone)
	before := e.snapshot(t)

	cases := map[string][]int64{
		"missing id":   {member, 999_999_999},
		"foreign book": {member, foreign},
		"deleted book": {member, gone},
	}
	for name, members := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := e.books.Hide(e.ctx, e.lib, []postgres.HideGroup{{KeeperID: keeper, BookIDs: members}}, e.actor)
			if !errors.Is(err, postgres.ErrNotFound) {
				t.Errorf("err = %v, want ErrNotFound (A19)", err)
			}
			if e.snapshot(t) != before {
				t.Errorf("a missing member must change nothing")
			}
		})
	}

	// Validation order (data-model.md): a bad member (404) wins over a bad keeper (422).
	t.Run("member 404 before keeper 422", func(t *testing.T) {
		_, err := e.books.Hide(e.ctx, e.lib, []postgres.HideGroup{{KeeperID: gone, BookIDs: []int64{member, 999_999_999}}}, e.actor)
		if !errors.Is(err, postgres.ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound before ErrKeeperInvalid", err)
		}
	})
}

func TestHideMemberThatIsKeeperRepointsCopies(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "old keeper", "its copy one", "its copy two", "new keeper")
	oldK, c1, c2, newK := ids[0], ids[1], ids[2], ids[3]
	e.hideDirect(t, oldK, c1, c2)

	res, err := e.books.Hide(e.ctx, e.lib, []postgres.HideGroup{{KeeperID: newK, BookIDs: []int64{oldK}}}, e.actor)
	if err != nil {
		t.Fatalf("Hide: %v", err)
	}
	if res.Hidden != 1 {
		t.Errorf("Hidden = %d, want 1 (the old keeper; its copies are re-pointed, not newly hidden)", res.Hidden)
	}
	for _, id := range []int64{oldK, c1, c2} {
		if k, at := e.state(t, id); k != newK || at == nil {
			t.Errorf("book %d: duplicate_of = %d hidden_at = %v, want %d (A7)", id, k, at, newK)
		}
	}
	if k, _ := e.state(t, newK); k != 0 {
		t.Errorf("new keeper must stay visible")
	}
	e.assertInvariants(t)
}

// ---- Unhide -----------------------------------------------------------------

func TestUnhideClearsHiddenState(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper", "copy one", "copy two")
	keeper, c1, c2 := ids[0], ids[1], ids[2]
	e.hideDirect(t, keeper, c1, c2)

	res, err := e.books.Unhide(e.ctx, e.lib, []int64{c1}, e.actor)
	if err != nil {
		t.Fatalf("Unhide: %v", err)
	}
	if res.Unhidden != 1 || res.Unchanged != 0 || !slices.Equal(res.UnhiddenIDs, []int64{c1}) {
		t.Errorf("result = %+v, want Unhidden 1 (%d)", res, c1)
	}
	if k, at := e.state(t, c1); k != 0 || at != nil {
		t.Errorf("unhidden copy: duplicate_of %d hidden_at %v, want both NULL", k, at)
	}
	if k, at := e.state(t, c2); k != keeper || at == nil {
		t.Errorf("sibling copy must stay hidden, got duplicate_of %d hidden_at %v", k, at)
	}
	e.assertInvariants(t)
}

func TestUnhideNotHiddenIsUnchanged(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper", "copy", "plain")
	keeper, c, plain := ids[0], ids[1], ids[2]
	e.hideDirect(t, keeper, c)

	snapPlain := e.snapshot(t)
	res, err := e.books.Unhide(e.ctx, e.lib, []int64{plain, keeper}, e.actor)
	if err != nil {
		t.Fatalf("Unhide of visible books: %v", err)
	}
	if res.Unhidden != 0 || res.Unchanged != 2 || !slices.Equal(sortedCopy(res.UnchangedIDs), sortedCopy([]int64{plain, keeper})) {
		t.Errorf("result = %+v, want Unchanged 2 (A18)", res)
	}
	if e.snapshot(t) != snapPlain {
		t.Errorf("a no-op unhide changed rows")
	}

	foreign := e.book(t, e.otherLibrary(t), "foreign")
	before := e.snapshot(t)
	if _, err := e.books.Unhide(e.ctx, e.lib, []int64{c, foreign}, e.actor); !errors.Is(err, postgres.ErrNotFound) {
		t.Errorf("Unhide with a foreign id: err = %v, want ErrNotFound", err)
	}
	if e.snapshot(t) != before {
		t.Errorf("failed unhide must change nothing (all-or-nothing)")
	}
}

func TestUnhideLeavesReadingStatusUntouched(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper", "copy")
	keeper, c := ids[0], ids[1]
	if err := postgres.NewReadStatusStore(e.pool).SetStatus(e.ctx, e.uid, c, postgres.ReadStatusReading); err != nil {
		t.Fatal(err)
	}
	e.hideDirect(t, keeper, c)
	read := func() string {
		var s string
		if err := e.pool.QueryRow(e.ctx,
			`SELECT user_id::text || '|' || book_id::text || '|' || status || '|' || updated_at::text
			   FROM user_book_status WHERE book_id = $1`, c).Scan(&s); err != nil {
			t.Fatalf("reading status row: %v", err)
		}
		return s
	}
	before := read()

	if _, err := e.books.Unhide(e.ctx, e.lib, []int64{c}, e.actor); err != nil {
		t.Fatalf("Unhide: %v", err)
	}
	if after := read(); after != before {
		t.Errorf("reading status row changed by unhide: %q -> %q (FR-039 / principle IV)", before, after)
	}
	// ... and the hide itself must not touch it either.
	if _, err := e.books.Hide(e.ctx, e.lib, []postgres.HideGroup{{KeeperID: keeper, BookIDs: []int64{c}}}, e.actor); err != nil {
		t.Fatalf("Hide: %v", err)
	}
	if after := read(); after != before {
		t.Errorf("reading status row changed by hide: %q -> %q", before, after)
	}
}

// ---- SetKeeper --------------------------------------------------------------

func TestSetKeeperSwapsAtomically(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "old keeper", "promoted copy", "sibling", "bystander")
	oldK, promoted, sibling, by := ids[0], ids[1], ids[2], ids[3]
	e.hideDirect(t, oldK, promoted, sibling)

	res, err := e.books.SetKeeper(e.ctx, promoted, e.actor)
	if err != nil {
		t.Fatalf("SetKeeper: %v", err)
	}
	if res.OldKeeperID != oldK || !slices.Equal(res.HiddenIDs, sortedCopy([]int64{oldK, sibling})) {
		t.Errorf("result = %+v, want OldKeeperID %d HiddenIDs %v", res, oldK, sortedCopy([]int64{oldK, sibling}))
	}
	if k, at := e.state(t, promoted); k != 0 || at != nil {
		t.Errorf("new keeper: duplicate_of %d hidden_at %v, want visible", k, at)
	}
	for _, id := range []int64{oldK, sibling} {
		if k, at := e.state(t, id); k != promoted || at == nil {
			t.Errorf("book %d: duplicate_of %d hidden_at %v, want hidden under %d", id, k, at, promoted)
		}
	}
	if k, at := e.state(t, by); k != 0 || at != nil {
		t.Errorf("bystander touched: duplicate_of %d hidden_at %v", k, at)
	}
	e.assertInvariants(t)
}

func TestSetKeeperOnNonCopyIsConflict(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "keeper", "copy", "plain", "deleted")
	keeper, c, plain, gone := ids[0], ids[1], ids[2], ids[3]
	e.hideDirect(t, keeper, c)
	e.exec(t, `UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, gone)
	before := e.snapshot(t)

	for name, id := range map[string]int64{"visible plain book": plain, "a keeper itself": keeper} {
		if _, err := e.books.SetKeeper(e.ctx, id, e.actor); !errors.Is(err, postgres.ErrStateConflict) {
			t.Errorf("SetKeeper on %s: err = %v, want ErrStateConflict (A17)", name, err)
		}
	}
	for name, id := range map[string]int64{"deleted book": gone, "missing book": 999_999_999} {
		if _, err := e.books.SetKeeper(e.ctx, id, e.actor); !errors.Is(err, postgres.ErrNotFound) {
			t.Errorf("SetKeeper on %s: err = %v, want ErrNotFound (A17)", name, err)
		}
	}
	if e.snapshot(t) != before {
		t.Errorf("rejected keeper changes must change nothing")
	}
}

// ---- Dismiss / Undismiss ----------------------------------------------------

func (e *dupMutEnv) pairs(t *testing.T) [][2]int64 {
	t.Helper()
	rows, err := e.pool.Query(e.ctx, `SELECT book_a, book_b FROM book_duplicate_dismissals ORDER BY book_a, book_b`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var p [2]int64
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestDismissStoresOrderedPairsIdempotently(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "a", "b", "c")
	a, b, c := ids[0], ids[1], ids[2]

	// Deliberately unordered input: pairs must come out (min, max).
	n, err := e.books.Dismiss(e.ctx, e.lib, []int64{c, a, b}, e.uid)
	if err != nil {
		t.Fatalf("Dismiss: %v", err)
	}
	want := [][2]int64{{a, b}, {a, c}, {b, c}}
	if n != 3 {
		t.Errorf("pairs written = %d, want 3 (every pair among the ids, FR-027)", n)
	}
	if got := e.pairs(t); !slices.Equal(got, want) {
		t.Errorf("stored pairs = %v, want %v", got, want)
	}
	var createdBy *int64
	if err := e.pool.QueryRow(e.ctx, `SELECT created_by FROM book_duplicate_dismissals LIMIT 1`).Scan(&createdBy); err != nil {
		t.Fatal(err)
	}
	if createdBy == nil || *createdBy != e.uid {
		t.Errorf("created_by = %v, want %d", createdBy, e.uid)
	}

	n, err = e.books.Dismiss(e.ctx, e.lib, []int64{a, b}, e.uid)
	if err != nil {
		t.Fatalf("repeat Dismiss: %v", err)
	}
	if n != 0 || e.dismissalCount(t) != 3 {
		t.Errorf("repeat dismissal wrote %d new pairs, total %d; want 0 and 3 (idempotent)", n, e.dismissalCount(t))
	}
}

func TestDismissCrossLibraryIsNotFound(t *testing.T) {
	e := newDupMutEnv(t)
	a := e.book(t, e.lib, "a")
	foreign := e.book(t, e.otherLibrary(t), "foreign")

	if _, err := e.books.Dismiss(e.ctx, e.lib, []int64{a, foreign}, e.uid); !errors.Is(err, postgres.ErrNotFound) {
		t.Errorf("Dismiss with a foreign book: err = %v, want ErrNotFound", err)
	}
	if _, err := e.books.Dismiss(e.ctx, e.lib, []int64{a, 999_999_999}, e.uid); !errors.Is(err, postgres.ErrNotFound) {
		t.Errorf("Dismiss with a missing book: err = %v, want ErrNotFound", err)
	}
	if n := e.dismissalCount(t); n != 0 {
		t.Errorf("%d dismissals written by rejected requests", n)
	}
}

func TestUndismissRemovesPairsIdempotently(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "a", "b", "c")
	a, b, c := ids[0], ids[1], ids[2]
	e.exec(t, `INSERT INTO book_duplicate_dismissals (book_a, book_b, library_id) VALUES ($1,$2,$4), ($1,$3,$4), ($2,$3,$4)`,
		a, b, c, e.lib)

	n, err := e.books.Undismiss(e.ctx, e.lib, []int64{b, a})
	if err != nil {
		t.Fatalf("Undismiss: %v", err)
	}
	if n != 1 {
		t.Errorf("pairs removed = %d, want 1 (only a-b)", n)
	}
	if got, want := e.pairs(t), [][2]int64{{a, c}, {b, c}}; !slices.Equal(got, want) {
		t.Errorf("remaining pairs = %v, want %v", got, want)
	}
	if n, err = e.books.Undismiss(e.ctx, e.lib, []int64{a, b}); err != nil || n != 0 {
		t.Errorf("repeat Undismiss = (%d, %v), want (0, nil)", n, err)
	}

	foreign := e.book(t, e.otherLibrary(t), "foreign")
	if _, err := e.books.Undismiss(e.ctx, e.lib, []int64{a, foreign}); !errors.Is(err, postgres.ErrNotFound) {
		t.Errorf("Undismiss with a foreign book: err = %v, want ErrNotFound", err)
	}
	if e.dismissalCount(t) != 2 {
		t.Errorf("rejected Undismiss changed the table")
	}
}

// ---- NFR-002: one writer of duplicate_of ------------------------------------

var (
	dupSetClause    = regexp.MustCompile(`(?is)\bSET\b`)
	dupColumnAssign = regexp.MustCompile(`(?i)\bduplicate_of\s*=[^=]`)
	dupInsertColumn = regexp.MustCompile(`(?is)\bINSERT\s+INTO\s+books\s*\([^)]*\bduplicate_of\b`)
	dupSetEnd       = regexp.MustCompile("(?i)\\bWHERE\\b|`|;")
)

// duplicateOfWrites returns the writes to books.duplicate_of found in src: an
// assignment inside a SET clause (up to its WHERE) or a column in INSERT INTO
// books. Reads such as `WHERE duplicate_of = $1` or `c.duplicate_of = b.id` do
// not count.
func duplicateOfWrites(src string) []string {
	var out []string
	for _, loc := range dupSetClause.FindAllStringIndex(src, -1) {
		rest := src[loc[1]:]
		if end := dupSetEnd.FindStringIndex(rest); end != nil {
			rest = rest[:end[0]]
		}
		if m := dupColumnAssign.FindString(rest); m != "" {
			out = append(out, "SET ... "+strings.TrimSpace(m))
		}
	}
	for _, m := range dupInsertColumn.FindAllString(src, -1) {
		out = append(out, strings.Join(strings.Fields(m), " "))
	}
	return out
}

func TestNoOtherWriterOfDuplicateOf(t *testing.T) {
	// The detector itself: it must see writes and ignore reads, or the scan is vacuous.
	for _, src := range []string{
		"UPDATE books SET duplicate_of = $1 WHERE id = $2",
		"UPDATE books\n   SET updated_at = now(),\n       duplicate_of = NULL\n WHERE id = ANY($1)",
		"INSERT INTO books (library_id, duplicate_of) VALUES ($1, $2)",
		"INSERT INTO t VALUES (1) ON CONFLICT DO UPDATE SET duplicate_of = EXCLUDED.duplicate_of",
	} {
		if len(duplicateOfWrites(src)) == 0 {
			t.Fatalf("detector missed a write: %q", src)
		}
	}
	for _, src := range []string{
		"SELECT id FROM books WHERE duplicate_of = $1",
		"UPDATE books SET deleted = true WHERE duplicate_of = ANY($1)",
		"SELECT 1 FROM books c WHERE c.duplicate_of = b.id AND NOT c.deleted",
		"SELECT duplicate_of FROM books WHERE id = $1",
	} {
		if w := duplicateOfWrites(src); len(w) != 0 {
			t.Fatalf("detector flagged a read %q as %v", src, w)
		}
	}

	root := filepath.Join("..", "..") // bookshop-api/internal
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		scanned++
		// Only duplicates.go may write; the T015 stub file duplicates_mutations.go holds no SQL.
		if filepath.Base(path) == "duplicates.go" &&
			filepath.Base(filepath.Dir(path)) == "postgres" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if w := duplicateOfWrites(string(b)); len(w) > 0 {
			t.Errorf("%s writes duplicate_of outside store/postgres/duplicates.go (NFR-002): %v", path, w)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 50 {
		t.Errorf("scanned only %d Go files under %s; the walk root is wrong", scanned, root)
	}
}

// ---- NFR-003: concurrency ---------------------------------------------------

func TestConcurrentHideAndKeeperChange(t *testing.T) {
	e := newDupMutEnv(t)
	ids := e.mkBooks(t, e.lib, "k", "a", "b", "c", "d")
	k, a, b, c, d := ids[0], ids[1], ids[2], ids[3], ids[4]

	ctx, cancel := context.WithTimeout(e.ctx, 60*time.Second)
	defer cancel()

	allowed := func(err error) bool {
		return err == nil || errors.Is(err, postgres.ErrKeeperInvalid) ||
			errors.Is(err, postgres.ErrStateConflict) || errors.Is(err, postgres.ErrNotFound)
	}

	for round := range 25 {
		e.exec(t, `UPDATE books SET duplicate_of = NULL, duplicate_hidden_at = NULL`)
		e.hideDirect(t, k, a, b)

		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 3)
		run := func(i int, f func() error) {
			wg.Go(func() {
				<-start
				errs[i] = f()
			})
		}
		// Promote a (re-points k and b under a) while c is hidden under k, and
		// while another request hides k under d (k is a keeper with copies, A7).
		run(0, func() error { _, err := e.books.SetKeeper(ctx, a, e.actor); return err })
		run(1, func() error {
			_, err := e.books.Hide(ctx, e.lib, []postgres.HideGroup{{KeeperID: k, BookIDs: []int64{c}}}, e.actor)
			return err
		})
		run(2, func() error {
			_, err := e.books.Hide(ctx, e.lib, []postgres.HideGroup{{KeeperID: d, BookIDs: []int64{k}}}, e.actor)
			return err
		})
		close(start)
		wg.Wait()

		if ctx.Err() != nil {
			t.Fatalf("round %d: timed out, probable deadlock", round)
		}
		for i, err := range errs {
			if !allowed(err) {
				t.Fatalf("round %d: request %d failed with %v; only nil, ErrKeeperInvalid, ErrStateConflict or ErrNotFound are acceptable (no deadlock, no raw SQL error)", round, i, err)
			}
		}
		e.assertInvariants(t)
		if t.Failed() {
			t.Fatalf("round %d: invariants violated after concurrent hide and keeper change", round)
		}
		// At least one request must have won: the first SetKeeper or hide on a
		// consistent snapshot cannot fail all three.
		if errs[0] != nil && errs[1] != nil && errs[2] != nil {
			t.Fatalf("round %d: every request failed: %v", round, errs)
		}
	}
}
