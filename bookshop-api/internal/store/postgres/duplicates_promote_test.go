package postgres_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// T022 (red until T023): PromoteOnKeeperLoss (FR-028, FR-029; SC-004; critical
// R3; research R-6; A24). The function runs in the caller's transaction after
// the soft-delete UPDATE (or before the hard DELETE), so each test plays the
// caller: it opens a transaction, applies the loss, calls PromoteOnKeeperLoss,
// commits, and then reads the rows back. Testing the function directly keeps
// these tests independent of the return shape T023 gives SoftDeleteBooks,
// SoftDeleteBook and the purge. Every top-level test owns one environment.
// Fixtures are synthetic.

// lose applies the keeper loss in one transaction the way the hooks will:
// soft-delete softDelete (or hard-delete hardDelete) first, then promote for
// lost. It returns the promotions.
func (e *dupMutEnv) lose(t *testing.T, lost []int64, softDelete, hardDelete []int64) []postgres.Promotion {
	t.Helper()
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.ctx) }()
	if len(softDelete) > 0 {
		if _, err := tx.Exec(e.ctx,
			`UPDATE books SET deleted = true, deleted_at = now(), updated_at = now()
			  WHERE id = ANY($1) AND NOT deleted`, softDelete); err != nil {
			t.Fatal(err)
		}
	}
	promos, err := postgres.PromoteOnKeeperLoss(e.ctx, tx, lost)
	if err != nil {
		t.Fatalf("PromoteOnKeeperLoss(%v): %v", lost, err)
	}
	if len(hardDelete) > 0 {
		if _, err := tx.Exec(e.ctx, `DELETE FROM books WHERE id = ANY($1)`, hardDelete); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	return promos
}

// described adds a book whose metadata has a description (completeness +1), so
// it outranks a bare book of the same format under FR-015.
func (e *dupMutEnv) described(t *testing.T, title string, ft domain.FileType, size int64) int64 {
	t.Helper()
	d := "A description"
	return e.add(t, e.lib, domain.BookMetadata{Title: title, Description: &d}, []string{"Author"},
		dupLoose(title+"."+string(ft), ft, size))
}

// bare adds a book with no optional metadata.
func (e *dupMutEnv) bare(t *testing.T, title string, ft domain.FileType, size int64) int64 {
	t.Helper()
	return e.add(t, e.lib, domain.BookMetadata{Title: title}, []string{"Author"},
		dupLoose(title+"."+string(ft), ft, size))
}

func (e *dupMutEnv) markDeleted(t *testing.T, ids ...int64) {
	t.Helper()
	e.exec(t, `UPDATE books SET deleted = true, deleted_at = now() WHERE id = ANY($1)`, ids)
}

func (e *dupMutEnv) wantVisible(t *testing.T, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if k, h := e.state(t, id); k != 0 || h != nil {
			t.Errorf("book %d: duplicate_of=%d hidden_at=%v, want visible (NULL, NULL)", id, k, h)
		}
	}
}

func (e *dupMutEnv) wantHiddenUnder(t *testing.T, keeper int64, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if k, h := e.state(t, id); k != keeper || h == nil {
			t.Errorf("book %d: duplicate_of=%d hidden_at=%v, want hidden under %d", id, k, h, keeper)
		}
	}
}

// TestPromoteOnKeeperLossBestCopyPromoted: the best non-deleted copy by the
// FR-015 order becomes the keeper (visible, NULL pointer), the other live copies
// are re-pointed to it and the promotion is reported for audit and push.
func TestPromoteOnKeeperLossBestCopyPromoted(t *testing.T) {
	e := newDupMutEnv(t)
	keeper := e.bare(t, "Keeper", domain.FileTypeEPUB, 10)
	plain := e.bare(t, "Plain Copy", domain.FileTypeEPUB, 10)
	best := e.described(t, "Best Copy", domain.FileTypeEPUB, 10) // same format, more complete
	pdf := e.described(t, "Pdf Copy", domain.FileTypePDF, 999)   // better metadata and size, worse format
	e.hideDirect(t, keeper, plain, best, pdf)

	promos := e.lose(t, []int64{keeper}, []int64{keeper}, nil)

	if len(promos) != 1 {
		t.Fatalf("promotions = %+v, want exactly one", promos)
	}
	p := promos[0]
	if p.OldKeeper != keeper || p.NewKeeper != best {
		t.Errorf("promotion = %d -> %d, want %d -> %d (format rank, then completeness, FR-015)",
			p.OldKeeper, p.NewKeeper, keeper, best)
	}
	for _, id := range []int64{plain, pdf} {
		if !slices.Contains(p.Repointed, id) {
			t.Errorf("Repointed = %v, want it to include copy %d", p.Repointed, id)
		}
	}
	if slices.Contains(p.Repointed, best) {
		t.Errorf("Repointed = %v must not include the promoted book %d", p.Repointed, best)
	}

	e.wantVisible(t, best)
	e.wantHiddenUnder(t, best, plain, pdf)
	if k, _ := e.state(t, keeper); k != 0 {
		t.Errorf("lost keeper %d points at %d, want no pointer", keeper, k)
	}
	counts, err := e.books.HiddenCopyCounts(e.ctx, []int64{best, keeper})
	if err != nil {
		t.Fatal(err)
	}
	if counts[best] != 2 || counts[keeper] != 0 {
		t.Errorf("hidden copy counts = %v, want %d:2 and %d:0", counts, best, keeper)
	}
}

// TestPromoteOnKeeperLossRepointsDeletedCopies: a soft-deleted copy is never
// promoted, even when it would rank first, and is re-pointed to the live keeper
// so a restored copy is hidden under the live book and not under the old keeper.
func TestPromoteOnKeeperLossRepointsDeletedCopies(t *testing.T) {
	e := newDupMutEnv(t)
	keeper := e.bare(t, "Keeper", domain.FileTypeEPUB, 10)
	live := e.bare(t, "Live Copy", domain.FileTypeEPUB, 10)
	deletedBest := e.described(t, "Deleted Best", domain.FileTypeEPUB, 5000)
	e.hideDirect(t, keeper, live, deletedBest)
	e.markDeleted(t, deletedBest)

	promos := e.lose(t, []int64{keeper}, []int64{keeper}, nil)

	if len(promos) != 1 || promos[0].NewKeeper != live {
		t.Fatalf("promotions = %+v, want one promoting the live copy %d (a deleted copy is not a candidate)", promos, live)
	}
	e.wantVisible(t, live)
	if k, _ := e.state(t, deletedBest); k != live {
		t.Errorf("deleted copy %d points at %d, want %d (re-pointed to the live keeper)", deletedBest, k, live)
	}
	var deleted bool
	if err := e.pool.QueryRow(e.ctx, `SELECT deleted FROM books WHERE id = $1`, deletedBest).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if !deleted {
		t.Errorf("deleted copy %d lost its deleted flag; promotion must not restore books", deletedBest)
	}
}

// TestPromoteOnKeeperLossNoLiveCopyLeavesRowsUntouched: when no non-deleted
// copy exists, when the lost book has no copies, and when the lost book is
// itself a hidden copy, promotion changes nothing (FR-028 last sentence).
func TestPromoteOnKeeperLossNoLiveCopyLeavesRowsUntouched(t *testing.T) {
	e := newDupMutEnv(t)
	orphaned := e.bare(t, "All Copies Gone", domain.FileTypeEPUB, 10)
	gone1 := e.bare(t, "Gone One", domain.FileTypeEPUB, 10)
	gone2 := e.bare(t, "Gone Two", domain.FileTypeEPUB, 10)
	e.hideDirect(t, orphaned, gone1, gone2)
	e.markDeleted(t, gone1, gone2)

	loner := e.bare(t, "No Copies", domain.FileTypeEPUB, 10)

	boss := e.bare(t, "Boss", domain.FileTypeEPUB, 10)
	copyOfBoss := e.bare(t, "Copy Of Boss", domain.FileTypeEPUB, 10)
	e.hideDirect(t, boss, copyOfBoss)

	// The caller's own UPDATE is part of the "before" picture.
	e.markDeleted(t, orphaned, loner, copyOfBoss)
	before := e.snapshot(t)

	promos := e.lose(t, []int64{orphaned, loner, copyOfBoss}, nil, nil)

	if len(promos) != 0 {
		t.Errorf("promotions = %+v, want none", promos)
	}
	if after := e.snapshot(t); after != before {
		t.Errorf("rows changed although nothing could be promoted:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	e.wantHiddenUnder(t, orphaned, gone1, gone2)
	e.wantHiddenUnder(t, boss, copyOfBoss)
}

// TestPromoteOnKeeperLossBatchKeeperAndCopiesTogether (A24): the scanner
// soft-deletes a vanished zip's keeper and copies in one batch. Promotion runs
// after that UPDATE, sees the new deleted flags, and promotes nobody for that
// group; the copies stay hidden under the soft-deleted keeper. A second keeper
// in the same call whose copies survive is still promoted.
func TestPromoteOnKeeperLossBatchKeeperAndCopiesTogether(t *testing.T) {
	e := newDupMutEnv(t)
	zipKeeper := e.bare(t, "Zip Keeper", domain.FileTypeEPUB, 10)
	z1 := e.bare(t, "Zip Copy One", domain.FileTypeEPUB, 10)
	z2 := e.bare(t, "Zip Copy Two", domain.FileTypeEPUB, 10)
	e.hideDirect(t, zipKeeper, z1, z2)

	k2 := e.bare(t, "Other Keeper", domain.FileTypeEPUB, 10)
	s1 := e.described(t, "Survivor", domain.FileTypeEPUB, 10)
	s2 := e.bare(t, "Survivor Two", domain.FileTypeEPUB, 10)
	e.hideDirect(t, k2, s1, s2)

	promos := e.lose(t, []int64{zipKeeper, k2}, []int64{zipKeeper, z1, z2, k2}, nil)

	if len(promos) != 1 || promos[0].OldKeeper != k2 || promos[0].NewKeeper != s1 {
		t.Fatalf("promotions = %+v, want only %d -> %d (nobody is promoted in the all-deleted batch)", promos, k2, s1)
	}
	e.wantHiddenUnder(t, zipKeeper, z1, z2)
	e.wantVisible(t, s1)
	e.wantHiddenUnder(t, s1, s2)
}

// TestPromoteOnKeeperLossHardDeleteSafetyNet (FR-028, FR-029): before a hard
// delete the best live copy is promoted, so the FK's SET NULL never reaches a
// live copy. Only when every copy is already deleted does the FK null the
// pointer, as the last resort, and nothing dangles.
func TestPromoteOnKeeperLossHardDeleteSafetyNet(t *testing.T) {
	e := newDupMutEnv(t)

	// A: a live copy exists: promoted before the DELETE, nobody becomes visible by accident.
	keeperA := e.bare(t, "Hard Keeper A", domain.FileTypeEPUB, 10)
	bestA := e.described(t, "Hard Best A", domain.FileTypeEPUB, 10)
	otherA := e.bare(t, "Hard Other A", domain.FileTypeEPUB, 10)
	deletedA := e.bare(t, "Hard Deleted A", domain.FileTypeEPUB, 10)
	e.hideDirect(t, keeperA, bestA, otherA, deletedA)
	e.markDeleted(t, deletedA)

	// B: every copy is deleted: nothing to promote, the FK is the last resort.
	keeperB := e.bare(t, "Hard Keeper B", domain.FileTypeEPUB, 10)
	deletedB := e.bare(t, "Hard Deleted B", domain.FileTypeEPUB, 10)
	e.hideDirect(t, keeperB, deletedB)
	e.markDeleted(t, deletedB)

	promos := e.lose(t, []int64{keeperA, keeperB}, nil, []int64{keeperA, keeperB})

	if len(promos) != 1 || promos[0].OldKeeper != keeperA || promos[0].NewKeeper != bestA {
		t.Fatalf("promotions = %+v, want only %d -> %d", promos, keeperA, bestA)
	}
	e.wantVisible(t, bestA)
	e.wantHiddenUnder(t, bestA, otherA)
	if k, _ := e.state(t, deletedA); k != bestA {
		t.Errorf("deleted copy %d points at %d, want %d", deletedA, k, bestA)
	}
	if k, _ := e.state(t, deletedB); k != 0 {
		t.Errorf("deleted copy %d points at %d after its keeper was purged, want NULL (FK SET NULL, last resort)", deletedB, k)
	}
	var dangling int
	if err := e.pool.QueryRow(e.ctx,
		`SELECT count(*) FROM books c WHERE c.duplicate_of IS NOT NULL
		    AND NOT EXISTS (SELECT 1 FROM books k WHERE k.id = c.duplicate_of)`).Scan(&dangling); err != nil {
		t.Fatal(err)
	}
	if dangling != 0 {
		t.Errorf("%d rows point at a keeper that no longer exists", dangling)
	}
}

// TestPromoteOnKeeperLossRollsBackWithCaller: promotion lives in the caller's
// transaction (NFR-003, R-6): a caller that rolls back leaves keeper, copies
// and pointers exactly as they were.
func TestPromoteOnKeeperLossRollsBackWithCaller(t *testing.T) {
	e := newDupMutEnv(t)
	keeper := e.bare(t, "Rollback Keeper", domain.FileTypeEPUB, 10)
	c1 := e.described(t, "Rollback Copy", domain.FileTypeEPUB, 10)
	c2 := e.bare(t, "Rollback Other", domain.FileTypeEPUB, 10)
	e.hideDirect(t, keeper, c1, c2)
	before := e.snapshot(t)

	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(e.ctx, `UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, keeper); err != nil {
		t.Fatal(err)
	}
	promos, err := postgres.PromoteOnKeeperLoss(e.ctx, tx, []int64{keeper})
	if err != nil {
		_ = tx.Rollback(e.ctx)
		t.Fatalf("PromoteOnKeeperLoss: %v", err)
	}
	if len(promos) != 1 || promos[0].NewKeeper != c1 {
		t.Errorf("promotions = %+v, want one promoting %d", promos, c1)
	}
	if err := tx.Rollback(e.ctx); err != nil && err != pgx.ErrTxClosed {
		t.Fatal(err)
	}

	if after := e.snapshot(t); after != before {
		t.Errorf("a rolled-back loss changed rows:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
