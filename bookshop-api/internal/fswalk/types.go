// Package fswalk is the symlink-following library walker: it enumerates book
// files under a library path through a pathx.Resolver, follows links that stay
// inside the configured content roots and reports the rest as counted,
// bounded-sample health data (contracts/follow-walker.md).
package fswalk

import "io/fs"

// Entry is one book file (or .zip archive candidate) found by Walk.
type Entry struct {
	Logical string      // logical path, carried down the walk, never derived from Real
	Real    string      // absolute real path of the target
	Info    fs.FileInfo // Stat of the target, not Lstat of a link
	IsLink  bool        // the entry was reached through a symlink
	Name    string      // base name as it appears in the directory
}

// Reason classifies a symlink health item.
type Reason string

// Item reasons.
const (
	ReasonEscape     Reason = "SYMLINK_ESCAPE"
	ReasonLoop       Reason = "SYMLINK_LOOP"
	ReasonDepthLimit Reason = "SYMLINK_DEPTH_LIMIT"
	ReasonDangling   Reason = "SYMLINK_DANGLING"
)

// Item is one sampled problem link.
type Item struct {
	Path   string
	Reason Reason
}

// Stats are the exact counters of one walk plus a sorted sample of at most
// MaxItems problem links.
type Stats struct {
	Followed, Escaped, Loops, Dangling int
	Items                              []Item
}

// Result is what Walk returns besides entries.
type Result struct {
	Stats       Stats
	Unreachable []string // logical directory prefixes that could not be listed
}
