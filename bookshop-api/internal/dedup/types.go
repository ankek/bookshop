// Package dedup is the pure duplicate-detection core: title and author
// normalization, ISBN normalization, grouping, confidence and keeper choice.
// It depends only on the standard library and golang.org/x/text.
package dedup

import "time"

// Row is one book as seen by detection. The store scopes rows to one library.
type Row struct {
	ID                     int64
	Title, ISBN13, ISBN10  string
	Language, SeriesNumber string
	Authors                []string
	FileType               string
	DRM, InArchive         bool
	PrimarySize            int64
	AddedAt                time.Time
	Completeness           int // 0..8
	KeeperID               *int64
	Deleted                bool
}

// Reason says why a member joined its group.
type Reason string

// Confidence rates a group.
type Confidence string

const (
	// ReasonISBN13 marks a match on an equal valid ISBN-13.
	ReasonISBN13 Reason = "ISBN13"
	// ReasonTitleAuthors marks a match on equal title and author-set keys.
	ReasonTitleAuthors Reason = "TITLE_AUTHORS"

	// ConfidenceHigh is the default confidence.
	ConfidenceHigh Confidence = "HIGH"
	// ConfidenceLow groups are never pre-selected for bulk hiding.
	ConfidenceLow Confidence = "LOW"
)

// Member is a Row inside a candidate group.
type Member struct {
	Row
	Reasons       []Reason
	DifferentISBN bool
	Hidden        bool
}

// Cluster is one candidate group of likely duplicates. The contract calls this
// type Group, which cannot coexist with the function Group in one package.
type Cluster struct {
	Members           []Member
	Confidence        Confidence
	SuggestedKeeperID int64
}
