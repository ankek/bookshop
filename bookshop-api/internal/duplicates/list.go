// Package duplicates is the read-side service behind the duplicate review
// list: it runs detection (package dedup) over the store's rows and shapes
// the three views (candidates, hidden, dismissed) into stably identified
// groups. It reads through the narrow Source interface, which the postgres
// BookStore satisfies, and has no HTTP or SQL knowledge.
package duplicates

import (
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // a short stable id, not a security primitive
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/bookshop-app/bookshop/internal/dedup"
)

// MaxPageSize is the largest page the list returns (A36).
const MaxPageSize = 100

// View selects which list is built.
type View string

// ConfidenceFilter restricts the list by group confidence.
type ConfidenceFilter string

const (
	// ViewCandidates lists groups with at least one visible non-keeper member (A4, A20).
	ViewCandidates View = "candidates"
	// ViewHidden lists one group per keeper with a non-deleted hidden copy (A16).
	ViewHidden View = "hidden"
	// ViewDismissed lists one group per connected component of dismissed pairs (A37).
	ViewDismissed View = "dismissed"

	// ConfidenceAll keeps every group.
	ConfidenceAll ConfidenceFilter = "all"
	// ConfidenceHigh keeps HIGH groups.
	ConfidenceHigh ConfidenceFilter = "high"
	// ConfidenceLow keeps LOW groups.
	ConfidenceLow ConfidenceFilter = "low"
)

// Source is the part of the store the service reads. *postgres.BookStore
// implements it.
type Source interface {
	DuplicateRows(ctx context.Context, libraryID int64) ([]dedup.Row, []string, error)
	Dismissals(ctx context.Context, libraryID int64) (map[[2]int64]struct{}, error)
}

// Group is one listed group.
type Group struct {
	// ID is stable: the first 12 hex characters of the SHA-1 of the sorted
	// member ids joined by commas.
	ID         string
	Confidence dedup.Confidence
	// Members ascend by book id.
	Members []dedup.Member
	// SuggestedKeeperID is the existing keeper when there is one (FR-016),
	// otherwise the FR-015 choice under the library's format priority (A33).
	SuggestedKeeperID int64
	// KeeperID is the existing keeper, nil when the group has none yet.
	KeeperID *int64
	// KeeperDeleted is true when the keeper is soft-deleted (hidden view, A16).
	KeeperDeleted bool
	// HiddenCount is the number of hidden (non-deleted) members.
	HiddenCount int
}

// Page is one page of groups. Page is 0-based (A36).
type Page struct {
	Items []Group
	Page  int
	Size  int
	Total int
}

// List builds the requested view for one library and returns one page of it.
// page is 0-based and size is clamped to [1, MaxPageSize] (A36).
func List(ctx context.Context, src Source, libraryID int64, view View, conf ConfidenceFilter, page, size int) (Page, error) {
	size = max(1, min(size, MaxPageSize))
	page = max(page, 0)

	rows, priority, err := src.DuplicateRows(ctx, libraryID)
	if err != nil {
		return Page{}, fmt.Errorf("duplicates list: rows: %w", err)
	}
	var groups []Group
	switch view {
	case ViewHidden, ViewDismissed:
		var dismissed map[[2]int64]struct{}
		if view == ViewDismissed {
			if dismissed, err = src.Dismissals(ctx, libraryID); err != nil {
				return Page{}, fmt.Errorf("duplicates list: dismissals: %w", err)
			}
		}
		groups = familyGroups(rows, dismissed, priority, view)
	default:
		dismissed, err := src.Dismissals(ctx, libraryID)
		if err != nil {
			return Page{}, fmt.Errorf("duplicates list: dismissals: %w", err)
		}
		groups = candidateGroups(rows, dismissed, priority)
	}

	groups = filterConfidence(groups, conf)
	sortGroups(groups)

	out := Page{Page: page, Size: size, Total: len(groups), Items: []Group{}}
	if start := page * size; start < len(groups) {
		out.Items = groups[start:min(start+size, len(groups))]
	}
	return out, nil
}

// Counts is the library-health summary of the duplicate state (A9, A20). It is
// computed from the same candidateGroups function as the Candidates view, so
// the two always agree.
type Counts struct {
	// CandidateGroups is the number of Candidates groups (HIGH and LOW).
	CandidateGroups int
	// CandidateBooks is the number of non-hidden members of those groups.
	CandidateBooks int
	// HiddenBooks is the number of non-deleted hidden copies in the library.
	HiddenBooks int
}

// Summarize counts the library's candidate groups, candidate books and hidden
// copies.
func Summarize(ctx context.Context, src Source, libraryID int64) (Counts, error) {
	rows, priority, err := src.DuplicateRows(ctx, libraryID)
	if err != nil {
		return Counts{}, fmt.Errorf("duplicates summary: rows: %w", err)
	}
	dismissed, err := src.Dismissals(ctx, libraryID)
	if err != nil {
		return Counts{}, fmt.Errorf("duplicates summary: dismissals: %w", err)
	}
	var out Counts
	for _, g := range candidateGroups(rows, dismissed, priority) {
		out.CandidateGroups++
		for i := range g.Members {
			if !g.Members[i].Hidden {
				out.CandidateBooks++
			}
		}
	}
	for i := range rows {
		if rows[i].KeeperID != nil && !rows[i].Deleted {
			out.HiddenBooks++
		}
	}
	return out, nil
}

// candidateGroups runs detection and keeps the clusters that still have work
// to do: at least one visible member that is not the keeper (A4, A20).
func candidateGroups(rows []dedup.Row, dismissed map[[2]int64]struct{}, priority []string) []Group {
	var out []Group
	for _, c := range dedup.Group(rows, dismissed) {
		g := finish(c.Members, c.Confidence, priority)
		pending := false
		for i := range g.Members {
			m := &g.Members[i]
			if !m.Hidden && m.ID != g.SuggestedKeeperID {
				pending = true
				break
			}
		}
		if pending {
			out = append(out, g)
		}
	}
	return out
}

// familyGroups builds the hidden view (one group per keeper) or the dismissed
// view (one group per connected component of dismissed pairs). Reasons and
// confidence come from detection over all rows with nothing dismissed.
func familyGroups(rows []dedup.Row, dismissed map[[2]int64]struct{}, priority []string, view View) []Group {
	byID := make(map[int64]*dedup.Row, len(rows))
	for i := range rows {
		byID[rows[i].ID] = &rows[i]
	}
	// detail holds the detection verdict per book id.
	type detail struct {
		m    dedup.Member
		conf dedup.Confidence
	}
	detailOf := make(map[int64]detail)
	for _, c := range dedup.Group(rows, nil) {
		for _, m := range c.Members {
			detailOf[m.ID] = detail{m: m, conf: c.Confidence}
		}
	}

	var families [][]int64
	if view == ViewHidden {
		copies := make(map[int64][]int64)
		for i := range rows {
			if r := &rows[i]; r.KeeperID != nil && !r.Deleted {
				copies[*r.KeeperID] = append(copies[*r.KeeperID], r.ID)
			}
		}
		for keeper, cs := range copies {
			if _, ok := byID[keeper]; !ok {
				continue // keeper not in this library's rows (cannot happen: FK, same library)
			}
			families = append(families, append(cs, keeper))
		}
	} else {
		families = components(dismissed, byID)
	}

	out := make([]Group, 0, len(families))
	for _, ids := range families {
		slices.Sort(ids)
		members := make([]dedup.Member, 0, len(ids))
		conf := dedup.ConfidenceHigh
		for k, id := range ids {
			r := byID[id]
			m := dedup.Member{Row: *r, Hidden: r.KeeperID != nil}
			if d, ok := detailOf[id]; ok {
				m.Reasons, m.DifferentISBN = d.m.Reasons, d.m.DifferentISBN
				if k == 0 || d.conf == dedup.ConfidenceLow {
					conf = d.conf
				}
			}
			if m.Reasons == nil {
				m.Reasons = []dedup.Reason{}
			}
			members = append(members, m)
		}
		out = append(out, finish(members, conf, priority))
	}
	return out
}

// components returns the connected components (two or more live books) of the
// dismissed pairs. Pairs naming a book that is absent or soft-deleted are
// ignored.
func components(dismissed map[[2]int64]struct{}, byID map[int64]*dedup.Row) [][]int64 {
	parent := make(map[int64]int64)
	var find func(int64) int64
	find = func(x int64) int64 {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for p := range dismissed {
		a, b := byID[p[0]], byID[p[1]]
		if a == nil || b == nil || a.Deleted || b.Deleted {
			continue
		}
		for _, id := range p {
			if _, ok := parent[id]; !ok {
				parent[id] = id
			}
		}
		if ra, rb := find(p[0]), find(p[1]); ra != rb {
			parent[max(ra, rb)] = min(ra, rb)
		}
	}
	byRoot := make(map[int64][]int64)
	for id := range parent {
		r := find(id)
		byRoot[r] = append(byRoot[r], id)
	}
	out := make([][]int64, 0, len(byRoot))
	for _, ids := range byRoot {
		out = append(out, ids)
	}
	return out
}

// finish fills the derived fields of a group. The existing keeper (a member
// that other members are hidden under) always wins (FR-016). Without one the
// keeper is recomputed with the library's format priority, because
// dedup.Group ranks with a nil priority (A33).
func finish(members []dedup.Member, conf dedup.Confidence, priority []string) Group {
	g := Group{Confidence: conf, Members: members}

	present := make(map[int64]*dedup.Member, len(members))
	for i := range members {
		present[members[i].ID] = &members[i]
	}
	var existing []int64
	for i := range members {
		m := &members[i]
		if m.Hidden {
			g.HiddenCount++
		}
		if m.KeeperID != nil {
			if k, ok := present[*m.KeeperID]; ok && !slices.Contains(existing, k.ID) {
				existing = append(existing, k.ID)
			}
		}
	}
	g.SuggestedKeeperID = dedup.SuggestKeeper(members, priority)
	if len(existing) > 0 {
		id := g.SuggestedKeeperID
		g.KeeperID = &id
		g.KeeperDeleted = present[id].Deleted
	}
	g.ID = groupID(members)
	return g
}

// groupID is the first 12 hex characters of the SHA-1 of the ascending member
// ids joined by commas; the same members always yield the same id.
func groupID(members []dedup.Member) string {
	ids := make([]int64, len(members))
	for i := range members {
		ids[i] = members[i].ID
	}
	slices.Sort(ids)
	var sb strings.Builder
	for i, id := range ids {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatInt(id, 10))
	}
	sum := sha1.Sum([]byte(sb.String())) //nolint:gosec // see import
	return hex.EncodeToString(sum[:])[:12]
}

func filterConfidence(groups []Group, conf ConfidenceFilter) []Group {
	var want dedup.Confidence
	switch conf {
	case ConfidenceHigh:
		want = dedup.ConfidenceHigh
	case ConfidenceLow:
		want = dedup.ConfidenceLow
	default:
		return groups
	}
	out := groups[:0]
	for _, g := range groups {
		if g.Confidence == want {
			out = append(out, g)
		}
	}
	return out
}

// sortGroups orders by member count descending, then the suggested keeper's
// normalized title, then the keeper id: the order dedup.Group documents.
func sortGroups(groups []Group) {
	title := func(g *Group) string {
		for i := range g.Members {
			if g.Members[i].ID == g.SuggestedKeeperID {
				return dedup.NormalizeTitle(g.Members[i].Title)
			}
		}
		return ""
	}
	titles := make(map[string]string, len(groups))
	for i := range groups {
		titles[groups[i].ID] = title(&groups[i])
	}
	slices.SortStableFunc(groups, func(a, b Group) int {
		if c := cmp.Compare(len(b.Members), len(a.Members)); c != 0 {
			return c
		}
		if c := strings.Compare(titles[a.ID], titles[b.ID]); c != 0 {
			return c
		}
		return cmp.Compare(a.SuggestedKeeperID, b.SuggestedKeeperID)
	})
}
