// Package opds renders format-neutral catalog feeds as OPDS 1.2 Atom. It is
// pure: no database, no HTTP and no clock.
package opds

import "time"

// Kind selects the OPDS feed profile.
type Kind int

const (
	// Navigation feeds list other feeds.
	Navigation Kind = iota
	// Acquisition feeds list publications.
	Acquisition
)

// PageSize is the number of entries on a paginated feed page.
const PageSize = 50

// Feed is a format-neutral catalog feed.
type Feed struct {
	ID, Title string
	Updated   time.Time
	Kind      Kind
	Links     []Link
	Paging    *Paging
	Entries   []Entry
}

// Entry is one navigation entry or one publication.
type Entry struct {
	ID, Title                       string
	Updated                         time.Time
	Authors                         []string
	Language, Publisher, Identifier string
	Issued                          *time.Time
	Categories                      []string
	Summary                         string
	Content                         string
	Links                           []Link
}

// Link is an Atom link element.
type Link struct {
	Rel, Href, Type, Title string
	Length                 int64
}

// Paging carries the OpenSearch counters of a paginated feed.
type Paging struct {
	TotalResults, ItemsPerPage, StartIndex int
}
