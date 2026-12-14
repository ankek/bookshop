package fswalk

import "sort"

// MaxItems bounds Stats.Items (A22).
const MaxItems = 50

// collector accumulates Stats during a walk: exact counters plus the
// MaxItems smallest problem paths. Not safe for concurrent use.
type collector struct {
	stats Stats
	items []Item
}

// record counts one problem link and samples it.
func (c *collector) record(path string, reason Reason) {
	switch reason {
	case ReasonEscape:
		c.stats.Escaped++
	case ReasonLoop, ReasonDepthLimit:
		c.stats.Loops++
	case ReasonDangling:
		c.stats.Dangling++
	}
	c.items = append(c.items, Item{Path: path, Reason: reason})
	// Keeping the MaxItems smallest paths is stable under truncation, so
	// pruning early bounds memory without changing the final sample.
	if len(c.items) >= 4*MaxItems {
		c.prune()
	}
}

func (c *collector) prune() {
	sort.SliceStable(c.items, func(i, j int) bool { return c.items[i].Path < c.items[j].Path })
	if len(c.items) > MaxItems {
		c.items = c.items[:MaxItems]
	}
}

// snapshot returns the final Stats with Items sorted by path.
func (c *collector) snapshot() Stats {
	c.prune()
	s := c.stats
	if len(c.items) > 0 {
		s.Items = append([]Item(nil), c.items...)
	}
	return s
}
