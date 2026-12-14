package watcher

// T021 (red): the guard weight of a deleted zip (FR-036, A43).
//
// The Guard counts one per Change and expandDeletes collapses repeated paths,
// so a deleted 60-entry zip (or a folder holding it) weighs 1 and slips under
// the mass-disappearance rule. The carrier is Change.Weight (0 means 1): the
// tests drive the Manager's expandDeletes and Guard.Evaluate together. The
// fake index returns one row per present book_files row, exactly like
// KnownUnder and KnownAmong do (a zip appears once per present entry).

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// zipIndex is a fake index: one element per present book_files row.
type zipIndex struct{ rows []string }

// zipLibraryRows builds the rows of a library with `loose` loose files under
// Shelf/ and one zip holding `entries` present entries.
func zipLibraryRows(loose int, zipPath string, entries int) zipIndex {
	var rows []string
	for i := range loose {
		rows = append(rows, fmt.Sprintf("Shelf/loose%03d.epub", i))
	}
	for range entries {
		rows = append(rows, zipPath)
	}
	return zipIndex{rows: rows}
}

// under mirrors LibraryStore.KnownUnder (strictly under a "/" boundary,
// multiplicity preserved).
func (x zipIndex) under(_ context.Context, _ int64, prefix string) ([]string, error) {
	var out []string
	for _, r := range x.rows {
		if len(r) > len(prefix)+1 && r[:len(prefix)+1] == prefix+"/" {
			out = append(out, r)
		}
	}
	return out, nil
}

// among mirrors LibraryStore.KnownAmong (one element per matching row).
func (x zipIndex) among(_ context.Context, _ int64, paths []string) ([]string, error) {
	want := map[string]bool{}
	for _, p := range paths {
		want[p] = true
	}
	var out []string
	for _, r := range x.rows {
		if want[r] {
			out = append(out, r)
		}
	}
	return out, nil
}

func weightOf(c Change) int {
	if c.Weight <= 0 {
		return 1
	}
	return c.Weight
}

func totalWeight(cs []Change) int {
	n := 0
	for _, c := range cs {
		if c.Kind == ChangeDeleted && !c.Unindexed {
			n += weightOf(c)
		}
	}
	return n
}

func zipGuardEnv(t *testing.T, x zipIndex) *mgrEnv {
	t.Helper()
	e := newMgrEnv(t, lib(1, true, domain.WatchModeAuto, "a"))
	e.known = len(x.rows)
	e.m.cfg.KnownUnder = x.under
	e.m.cfg.KnownAmong = x.among
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e
}

func requireLatched(t *testing.T, e *mgrEnv) {
	t.Helper()
	e.noApply()
	eventually(t, "MASS_DISAPPEARANCE latch", func() bool {
		h := e.m.Health(1)
		return !h.Reachable && h.FallbackReason == ReasonMassDisappearance
	})
}

func TestWatcherGuardWeightDeletedZip(t *testing.T) {
	// 100 known files: 40 loose plus a zip with 60 present entries.
	const bigZip = "Inbox/big.zip"

	t.Run("deleting a 60-entry zip latches MASS_DISAPPEARANCE", func(t *testing.T) {
		e := zipGuardEnv(t, zipLibraryRows(40, bigZip, 60))
		e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: bigZip}
		requireLatched(t, e)
	})

	t.Run("deleting a folder holding the 60-entry zip latches", func(t *testing.T) {
		e := zipGuardEnv(t, zipLibraryRows(40, bigZip, 60))
		e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Inbox"}
		requireLatched(t, e)
	})

	t.Run("deleting a 3-entry zip does not latch and is applied", func(t *testing.T) {
		e := zipGuardEnv(t, zipLibraryRows(40, "Inbox/small.zip", 3))
		e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Inbox/small.zip"}
		a := e.waitApply()
		if len(a.changes) != 1 || a.changes[0].Kind != ChangeDeleted || a.changes[0].Path != "Inbox/small.zip" || a.changes[0].Unindexed {
			t.Fatalf("applied = %+v, want one indexed Deleted for the zip", a.changes)
		}
		if h := e.m.Health(1); !h.Reachable {
			t.Fatalf("health = %+v, want reachable", h)
		}
	})

	t.Run("the deleted 3-entry zip carries weight 3", func(t *testing.T) {
		e := zipGuardEnv(t, zipLibraryRows(40, "Inbox/small.zip", 3))
		e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Inbox/small.zip"}
		a := e.waitApply()
		if len(a.changes) != 1 || a.changes[0].Weight != 3 {
			t.Fatalf("applied = %+v, want one change with Weight 3 (A43)", a.changes)
		}
	})

	t.Run("a deleted loose file still weighs 1", func(t *testing.T) {
		e := zipGuardEnv(t, zipLibraryRows(40, bigZip, 60))
		e.inot(1, 0).ch <- Change{Kind: ChangeDeleted, Path: "Shelf/loose007.epub"}
		a := e.waitApply()
		if len(a.changes) != 1 || weightOf(a.changes[0]) != 1 || a.changes[0].Weight > 1 {
			t.Fatalf("applied = %+v, want one change of weight 1", a.changes)
		}
	})

	t.Run("expandDeletes keeps the multiplicity of a deleted zip", func(t *testing.T) {
		e := zipGuardEnv(t, zipLibraryRows(40, bigZip, 60))
		w := &libWatch{m: e.m, lib: e.libs[0], ctx: context.Background()}
		got, err := w.expandDeletes([]Change{{Kind: ChangeDeleted, Path: bigZip}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Path != bigZip || got[0].Unindexed || got[0].Weight != 60 {
			t.Fatalf("expandDeletes(zip) = %+v, want one Deleted with Weight 60", got)
		}
	})

	t.Run("expandDeletes of a folder sums its files and its zip", func(t *testing.T) {
		rows := zipLibraryRows(0, "Inbox/big.zip", 60)
		rows.rows = append(rows.rows, "Inbox/a.epub", "Inbox/b.epub")
		e := zipGuardEnv(t, rows)
		w := &libWatch{m: e.m, lib: e.libs[0], ctx: context.Background()}
		got, err := w.expandDeletes([]Change{{Kind: ChangeDeleted, Path: "Inbox"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("expandDeletes(folder) = %d changes, want 3 (two loose files and one zip): %+v", len(got), got)
		}
		if tw := totalWeight(got); tw != 62 {
			t.Fatalf("total weight = %d, want 62 (60 entries + 2 loose): %+v", tw, got)
		}
	})

	t.Run("Guard.Evaluate sums weights for both rules", func(t *testing.T) {
		cases := []struct {
			name    string
			known   int
			changes []Change
			latch   bool
		}{
			{"one change of weight 60 in 100 (rule 1)", 100, []Change{{Kind: ChangeDeleted, Path: "z.zip", Weight: 60}}, true},
			{"weight 50 in 100 is exactly the threshold", 100, []Change{{Kind: ChangeDeleted, Path: "z.zip", Weight: 50}}, true},
			{"weight 49 in 100 is below the minimum", 100, []Change{{Kind: ChangeDeleted, Path: "z.zip", Weight: 49}}, false},
			{"weight 0 means 1", 100, []Change{{Kind: ChangeDeleted, Path: "z.zip"}}, false},
			{"two zips of weight 30 sum to 60", 100, []Change{
				{Kind: ChangeDeleted, Path: "a.zip", Weight: 30}, {Kind: ChangeDeleted, Path: "b.zip", Weight: 30}}, true},
			{"weight 5 in 5 empties the library (rule 2)", 5, []Change{{Kind: ChangeDeleted, Path: "z.zip", Weight: 5}}, true},
			{"weight 4 in 5 leaves a file", 5, []Change{{Kind: ChangeDeleted, Path: "z.zip", Weight: 4}}, false},
			{"an unindexed change is never counted whatever its weight", 100, []Change{
				{Kind: ChangeDeleted, Path: "z.zip", Weight: 60, Unindexed: true}}, false},
			{"a rename is not a removal whatever its weight", 100, []Change{
				{Kind: ChangeRenamed, Path: "n.zip", OldPath: "o.zip", Weight: 60}}, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				d, err := NewGuard(nil).Evaluate(Window{LibraryID: 1, Roots: []string{t.TempDir()},
					KnownFiles: tc.known, Changes: tc.changes, Start: time.Now(), End: time.Now()})
				if err != nil {
					t.Fatal(err)
				}
				if d.Apply == tc.latch {
					t.Fatalf("Apply = %v, want %v (decision %+v)", d.Apply, !tc.latch, d)
				}
				if tc.latch && d.Reason != ReasonMassDisappearance {
					t.Fatalf("reason = %q", d.Reason)
				}
			})
		}
	})
}

// A zip is renamed as one file: the debouncer pairs the deleted old path with
// the created new path on a unique (size, mtime), exactly as for a loose file.
// The known size and mtime of a zip come from its library_archives row (A7).
func TestWatcherZipLifecycleRenamePairing(t *testing.T) {
	f := newFakeFS()
	d := newTestDeb(f)
	d.RememberFile("Inbox/shelf.zip", 4242, t0)
	d.Add(Change{Kind: ChangeDeleted, Path: "Inbox/shelf.zip"}, at(0))
	f.set("Moved/renamed-box.zip", 4242, t0.Add(300*time.Millisecond)) // same second
	d.Add(Change{Kind: ChangeCreated, Path: "Moved/renamed-box.zip"}, at(0))
	want := []Change{{Kind: ChangeRenamed, Path: "Moved/renamed-box.zip", OldPath: "Inbox/shelf.zip"}}
	if got := runTicks(d, 1, 6); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if d.Pending() != 0 {
		t.Fatalf("pending = %d", d.Pending())
	}
}
