package dedup

import "slices"

// SuggestKeeper picks the member that should stay visible. A member that
// already has hidden copies (another member's KeeperID points at it) wins;
// otherwise the FR-015 order applies. The order is total, so the result does
// not depend on the order of members. It returns 0 for no members.
func SuggestKeeper(members []Member, formatPriority []string) int64 {
	if len(members) == 0 {
		return 0
	}
	keepers := make(map[int64]struct{})
	for i := range members {
		if k := members[i].KeeperID; k != nil {
			keepers[*k] = struct{}{}
		}
	}
	var best *Member
	for pass := 0; pass < 2 && best == nil; pass++ {
		for i := range members {
			m := &members[i]
			if pass == 0 {
				if _, ok := keepers[m.ID]; !ok {
					continue
				}
			}
			if best == nil || keeperLess(m, best, formatPriority) {
				best = m
			}
		}
	}
	return best.ID
}

func formatRank(fileType string, priority []string) int {
	if i := slices.Index(priority, fileType); i >= 0 {
		return i
	}
	return len(priority)
}

// keeperLess reports whether a is a better keeper than b (FR-015).
func keeperLess(a, b *Member, priority []string) bool {
	if ra, rb := formatRank(a.FileType, priority), formatRank(b.FileType, priority); ra != rb {
		return ra < rb
	}
	if a.DRM != b.DRM {
		return !a.DRM
	}
	if a.Completeness != b.Completeness {
		return a.Completeness > b.Completeness
	}
	if a.InArchive != b.InArchive {
		return !a.InArchive
	}
	if a.PrimarySize != b.PrimarySize {
		return a.PrimarySize > b.PrimarySize
	}
	if !a.AddedAt.Equal(b.AddedAt) {
		return a.AddedAt.Before(b.AddedAt)
	}
	return a.ID < b.ID
}
