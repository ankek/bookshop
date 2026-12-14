package duplicates

import (
	"context"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/dedup"
)

type fakeSource struct {
	rows      []dedup.Row
	priority  []string
	dismissed map[[2]int64]struct{}
}

func (f fakeSource) DuplicateRows(context.Context, int64) ([]dedup.Row, []string, error) {
	return slices.Clone(f.rows), f.priority, nil
}

func (f fakeSource) Dismissals(context.Context, int64) (map[[2]int64]struct{}, error) {
	return f.dismissed, nil
}

var t0 = time.Unix(1_700_000_000, 0).UTC()

func row(id int64, title, ft string, size int64) dedup.Row {
	return dedup.Row{ID: id, Title: title, Authors: []string{"A"}, FileType: ft, PrimarySize: size, AddedAt: t0}
}

func ids(g Group) []int64 {
	var out []int64
	for _, m := range g.Members {
		out = append(out, m.ID)
	}
	return out
}

func list(t *testing.T, src Source, v View, c ConfidenceFilter, page, size int) Page {
	t.Helper()
	p, err := List(context.Background(), src, 1, v, c, page, size)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A33: dedup.Group ranks with a nil priority; List must use the library's.
func TestListUsesFormatPriorityForSuggestedKeeper(t *testing.T) {
	fb2 := row(1, "Delta", "FB2", 900)
	fb2.Completeness = 5
	epub := row(2, "Delta", "EPUB", 10)
	p := list(t, fakeSource{rows: []dedup.Row{fb2, epub}, priority: []string{"EPUB", "PDF"}}, ViewCandidates, ConfidenceAll, 0, 25)
	if p.Total != 1 || p.Items[0].SuggestedKeeperID != 2 || p.Items[0].KeeperID != nil {
		t.Fatalf("got %+v, want suggested keeper 2 (EPUB by priority), no existing keeper", p)
	}
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(p.Items[0].ID) {
		t.Errorf("id = %q", p.Items[0].ID)
	}
}

func TestListExistingKeeperWinsAndGroupIDIsStable(t *testing.T) {
	k := row(1, "Book", "EPUB", 1)
	h := row(2, "Book", "EPUB", 1)
	kid := int64(1)
	h.KeeperID = &kid
	fresh := row(3, "Book", "EPUB", 9999)
	fresh.Completeness = 8
	src := fakeSource{rows: []dedup.Row{fresh, h, k}, priority: []string{"EPUB"}}
	a := list(t, src, ViewCandidates, ConfidenceAll, 0, 25)
	if a.Total != 1 {
		t.Fatalf("total = %d, want 1", a.Total)
	}
	g := a.Items[0]
	if g.KeeperID == nil || *g.KeeperID != 1 || g.SuggestedKeeperID != 1 || g.HiddenCount != 1 {
		t.Errorf("group = keeper %v suggested %d hidden %d, want 1/1/1", g.KeeperID, g.SuggestedKeeperID, g.HiddenCount)
	}
	src.rows = []dedup.Row{k, fresh, h}
	if b := list(t, src, ViewCandidates, ConfidenceAll, 0, 25); b.Items[0].ID != g.ID {
		t.Errorf("id changed with row order: %s vs %s", b.Items[0].ID, g.ID)
	}
}

func TestListFullyHiddenGroupIsNotACandidateButIsInHidden(t *testing.T) {
	k, h := row(1, "Book", "EPUB", 1), row(2, "Book", "EPUB", 1)
	kid := int64(1)
	h.KeeperID = &kid
	src := fakeSource{rows: []dedup.Row{k, h}}
	if p := list(t, src, ViewCandidates, ConfidenceAll, 0, 25); p.Total != 0 || len(p.Items) != 0 {
		t.Errorf("candidates = %+v, want none (A4)", p)
	}
	p := list(t, src, ViewHidden, ConfidenceAll, 0, 25)
	if p.Total != 1 || !slices.Equal(ids(p.Items[0]), []int64{1, 2}) || p.Items[0].KeeperDeleted {
		t.Fatalf("hidden = %+v", p)
	}
}

func TestListHiddenSoftDeletedKeeperAndDeletedCopy(t *testing.T) {
	gone := row(1, "Gone", "EPUB", 1)
	gone.Deleted = true
	kid := int64(1)
	orphan := row(2, "Gone", "EPUB", 1)
	orphan.KeeperID = &kid
	p := list(t, fakeSource{rows: []dedup.Row{gone, orphan}}, ViewHidden, ConfidenceAll, 0, 25)
	if p.Total != 1 || !p.Items[0].KeeperDeleted || *p.Items[0].KeeperID != 1 || p.Items[0].HiddenCount != 1 {
		t.Fatalf("hidden = %+v, want one group with a deleted keeper", p)
	}
	// A soft-deleted copy is not in the rows at all (store excludes it): no group.
	live := row(3, "Live", "EPUB", 1)
	if p := list(t, fakeSource{rows: []dedup.Row{live}}, ViewHidden, ConfidenceAll, 0, 25); p.Total != 0 {
		t.Errorf("hidden = %+v, want none", p)
	}
}

func TestListDismissedIsOneGroupPerComponent(t *testing.T) {
	rows := []dedup.Row{row(1, "X", "EPUB", 1), row(2, "X", "EPUB", 1), row(3, "X", "EPUB", 1), row(4, "Y", "EPUB", 1), row(5, "Y", "EPUB", 1)}
	src := fakeSource{rows: rows, dismissed: map[[2]int64]struct{}{{1, 2}: {}, {2, 3}: {}}}
	p := list(t, src, ViewDismissed, ConfidenceAll, 0, 25)
	if p.Total != 1 || !slices.Equal(ids(p.Items[0]), []int64{1, 2, 3}) {
		t.Fatalf("dismissed = %+v, want one component 1,2,3", p)
	}
	c := list(t, src, ViewCandidates, ConfidenceAll, 0, 25)
	// 1-3 was never dismissed, so it stays a candidate pair next to 4-5.
	if c.Total != 2 || !slices.Equal(ids(c.Items[0]), []int64{1, 3}) || !slices.Equal(ids(c.Items[1]), []int64{4, 5}) {
		t.Errorf("candidates = %+v, want pairs 1,3 and 4,5", c)
	}
}

func TestListPagingAndConfidence(t *testing.T) {
	var rows []dedup.Row
	for i := range int64(5) {
		title := string(rune('a' + i))
		rows = append(rows, row(2*i+1, "Title "+title, "EPUB", 1), row(2*i+2, "Title "+title, "EPUB", 1))
	}
	rows = append(rows, row(100, "1984", "EPUB", 1), row(101, "1984", "EPUB", 1))
	src := fakeSource{rows: rows}
	p := list(t, src, ViewCandidates, ConfidenceAll, 1, 2)
	if p.Total != 6 || len(p.Items) != 2 || p.Page != 1 || p.Size != 2 {
		t.Fatalf("page = %+v", p)
	}
	if p := list(t, src, ViewCandidates, ConfidenceAll, 9, 2); len(p.Items) != 0 || p.Total != 6 {
		t.Errorf("page past the end = %+v", p)
	}
	if p := list(t, src, ViewCandidates, ConfidenceAll, 0, 500); p.Size != MaxPageSize {
		t.Errorf("size = %d, want clamp %d", p.Size, MaxPageSize)
	}
	if p := list(t, src, ViewCandidates, ConfidenceLow, 0, 25); p.Total != 1 {
		t.Errorf("low total = %d, want 1 (numeric title)", p.Total)
	}
	if p := list(t, src, ViewCandidates, ConfidenceHigh, 0, 25); p.Total != 5 {
		t.Errorf("high total = %d, want 5", p.Total)
	}
}
