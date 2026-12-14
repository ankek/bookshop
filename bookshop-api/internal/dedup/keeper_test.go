package dedup

import (
	"slices"
	"testing"
	"time"
)

var keeperPriority = []string{"epub", "fb2", "pdf"}

// level is -1 (worse), 0 (neutral) or 1 (better) for one FR-015 criterion.
type level int

type criterion struct {
	name  string
	apply func(r *Row, l level)
}

// criteria lists FR-015 in order: format, DRM, completeness, loose over
// archive, larger primary file, older added_at. The final tie-break (lowest id)
// is handled by the caller.
var criteria = []criterion{
	{"format priority", func(r *Row, l level) { r.FileType = [3]string{"pdf", "fb2", "epub"}[l+1] }},
	{"no DRM", func(r *Row, l level) { r.DRM = l < 0 }},
	{"completeness", func(r *Row, l level) { r.Completeness = [3]int{2, 4, 6}[l+1] }},
	{"loose over archive entry", func(r *Row, l level) { r.InArchive = l < 0 }},
	{"larger primary file", func(r *Row, l level) { r.PrimarySize = [3]int64{100, 300, 500}[l+1] }},
	{"older added_at", func(r *Row, l level) { r.AddedAt = [3]time.Time{t0.Add(2 * time.Hour), t0.Add(time.Hour), t0}[l+1] }},
}

func neutralRow(id int64) Row {
	r := Row{ID: id, Title: "Dune", Authors: []string{"Frank Herbert"}}
	for _, c := range criteria {
		c.apply(&r, 0)
	}
	return r
}

func suggestBothOrders(t *testing.T, a, b Member, want int64, why string) {
	t.Helper()
	for _, order := range [][]Member{{a, b}, {b, a}} {
		if got := SuggestKeeper(order, keeperPriority); got != want {
			t.Errorf("%s: SuggestKeeper = %d, want %d (order %d,%d)", why, got, want, order[0].ID, order[1].ID)
		}
	}
}

// Each case flips exactly one criterion; the winner always has the HIGHER id so
// the id tie-break cannot explain the result.
func TestSuggestKeeperOneCriterionAtATime(t *testing.T) {
	for _, c := range criteria {
		t.Run(c.name, func(t *testing.T) {
			winner, loser := neutralRow(9), neutralRow(1)
			c.apply(&winner, 1)
			c.apply(&loser, -1)
			suggestBothOrders(t, Member{Row: winner}, Member{Row: loser}, 9, c.name)
		})
	}
	t.Run("lowest id", func(t *testing.T) {
		suggestBothOrders(t, Member{Row: neutralRow(3)}, Member{Row: neutralRow(8)}, 3, "lowest id")
	})
}

// Criterion k decides even when the loser is better at every later criterion.
func TestSuggestKeeperEarlierCriterionBeatsLater(t *testing.T) {
	for k, c := range criteria {
		t.Run(c.name, func(t *testing.T) {
			winner, loser := neutralRow(2), neutralRow(1) // loser also wins the id tie-break
			for j, cj := range criteria {
				switch {
				case j < k:
				case j == k:
					cj.apply(&winner, 1)
					cj.apply(&loser, -1)
				default:
					cj.apply(&winner, -1)
					cj.apply(&loser, 1)
				}
			}
			suggestBothOrders(t, Member{Row: winner}, Member{Row: loser}, 2, c.name+" beats all later criteria")
		})
	}
}

func TestSuggestKeeperAbsentFormatRanksLast(t *testing.T) {
	known, unknown := neutralRow(9), neutralRow(1)
	known.FileType, unknown.FileType = "pdf", "mobi" // pdf is last in the priority, mobi is absent
	suggestBothOrders(t, Member{Row: known}, Member{Row: unknown}, 9, "absent format is last")
}

func TestSuggestKeeperExistingKeeperAlwaysWins(t *testing.T) {
	keeper := neutralRow(50) // worst on every criterion and the highest id
	for _, c := range criteria {
		c.apply(&keeper, -1)
	}
	keeperID := keeper.ID
	var members []Member
	members = append(members, Member{Row: keeper})
	for id := int64(1); id <= 3; id++ {
		r := neutralRow(id)
		for _, c := range criteria {
			c.apply(&r, 1)
		}
		members = append(members, Member{Row: r})
	}
	hidden := neutralRow(4)
	hidden.KeeperID = &keeperID
	members = append(members, Member{Row: hidden, Hidden: true})
	for range 2 {
		if got := SuggestKeeper(members, keeperPriority); got != keeperID {
			t.Fatalf("SuggestKeeper = %d, want existing keeper %d", got, keeperID)
		}
		slices.Reverse(members)
	}
}

func TestSuggestKeeperIsTotalOrder(t *testing.T) {
	a, b, c := neutralRow(5), neutralRow(2), neutralRow(7)
	ms := []Member{{Row: a}, {Row: b}, {Row: c}}
	for range 3 {
		if got := SuggestKeeper(ms, keeperPriority); got != 2 {
			t.Fatalf("SuggestKeeper = %d, want 2", got)
		}
		ms = append(ms[1:], ms[0])
	}
}
