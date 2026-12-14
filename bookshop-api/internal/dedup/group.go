package dedup

import (
	"cmp"
	"slices"
	"strings"
)

// Group builds candidate groups from the rows of one library. Two rows are a
// candidate pair when they share a valid ISBN-13 (ISBN-10 converted) or equal
// non-empty title and author keys; a pair is dropped when both languages are
// set and differ, both series numbers are set and differ, or it is dismissed.
// Connected components with two or more members are returned, largest first,
// then by suggested keeper title, then keeper id. Deleted rows are ignored.
// The result does not depend on the order of rows.
func Group(rows []Row, dismissed map[[2]int64]struct{}) []Cluster {
	rs := make([]*Row, 0, len(rows))
	for i := range rows {
		if !rows[i].Deleted {
			rs = append(rs, &rows[i])
		}
	}
	slices.SortFunc(rs, func(a, b *Row) int { return cmp.Compare(a.ID, b.ID) })
	n := len(rs)

	titles := make([]string, n)
	byISBN := make(map[string][]int)
	byKey := make(map[string][]int)
	isbns := make([]string, n)
	for i, r := range rs {
		titles[i] = NormalizeTitle(r.Title)
		isbns[i] = NormalizeISBN(r.ISBN13, r.ISBN10)
		if isbns[i] != "" {
			byISBN[isbns[i]] = append(byISBN[isbns[i]], i)
		}
		if ak := AuthorKey(r.Authors); titles[i] != "" && ak != "" {
			k := titles[i] + "\x00" + ak
			byKey[k] = append(byKey[k], i)
		}
	}

	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	find := func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	hasISBN := make([]bool, n)
	hasKey := make([]bool, n)

	link := func(idx map[string][]int, mark []bool) {
		for _, ids := range idx {
			if len(ids) < 2 {
				continue
			}
			for a := range ids {
				for b := a + 1; b < len(ids); b++ {
					i, j := ids[a], ids[b]
					if blocked(rs[i], rs[j]) || isDismissed(dismissed, rs[i].ID, rs[j].ID) {
						continue
					}
					mark[i], mark[j] = true, true
					if ri, rj := find(i), find(j); ri != rj {
						if ri < rj {
							parent[rj] = ri
						} else {
							parent[ri] = rj
						}
					}
				}
			}
		}
	}
	link(byISBN, hasISBN)
	link(byKey, hasKey)

	comps := make(map[int][]int)
	for i := range n {
		if hasISBN[i] || hasKey[i] {
			r := find(i)
			comps[r] = append(comps[r], i)
		}
	}

	type built struct {
		c     Cluster
		title string
	}
	var out []built
	for _, idxs := range comps {
		if len(idxs) < 2 {
			continue
		}
		members := make([]Member, len(idxs))
		ts := make([]string, len(idxs))
		for k, i := range idxs { // idxs ascend, hence members ascend by ID
			m := Member{Row: *rs[i], Hidden: rs[i].KeeperID != nil}
			if hasISBN[i] {
				m.Reasons = append(m.Reasons, ReasonISBN13)
			}
			if hasKey[i] {
				m.Reasons = append(m.Reasons, ReasonTitleAuthors)
			}
			members[k] = m
			ts[k] = titles[i]
		}
		keeper := SuggestKeeper(members, nil)
		var keeperISBN, keeperTitle string
		for k, i := range idxs {
			if members[k].ID == keeper {
				keeperISBN, keeperTitle = isbns[i], ts[k]
			}
		}
		if keeperISBN != "" {
			for k, i := range idxs {
				members[k].DifferentISBN = isbns[i] != "" && isbns[i] != keeperISBN
			}
		}
		out = append(out, built{
			c: Cluster{
				Members:           members,
				Confidence:        confidenceFor(members, ts),
				SuggestedKeeperID: keeper,
			},
			title: keeperTitle,
		})
	}
	if len(out) == 0 {
		return nil
	}
	slices.SortFunc(out, func(a, b built) int {
		if c := cmp.Compare(len(b.c.Members), len(a.c.Members)); c != 0 {
			return c
		}
		if c := strings.Compare(a.title, b.title); c != 0 {
			return c
		}
		return cmp.Compare(a.c.SuggestedKeeperID, b.c.SuggestedKeeperID)
	})
	res := make([]Cluster, len(out))
	for i := range out {
		res[i] = out[i].c
	}
	return res
}

// blocked reports whether two rows are ruled out as duplicates: both
// languages set and different, or both series numbers set and different.
func blocked(a, b *Row) bool {
	if a.Language != "" && b.Language != "" && a.Language != b.Language {
		return true
	}
	return a.SeriesNumber != "" && b.SeriesNumber != "" && a.SeriesNumber != b.SeriesNumber
}

func isDismissed(d map[[2]int64]struct{}, a, b int64) bool {
	if len(d) == 0 {
		return false
	}
	if a > b {
		a, b = b, a
	}
	_, ok := d[[2]int64{a, b}]
	return ok
}
