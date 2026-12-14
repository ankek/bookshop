// Package provider is the contract between the enrichment engine and the
// external metadata sources (Open Library, Google Books), plus the politeness
// layer every outbound call goes through (FR-016, FR-023, NFR-02).
//
// Adapters (T026, T027) implement Provider against an *http.Client built by
// NewHTTPClient and return plain errors (CheckStatus for HTTP statuses,
// ErrNotFound for a missing record). Callers never use an adapter directly:
// Manager.Registry wraps each one in Guarded, which applies the token bucket,
// the 8 s timeout, the circuit breaker, the 24 h stats and the WARN log, and
// maps every failure to ErrUnavailable or ErrNotFound.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/bookshop-app/bookshop/internal/metadata"
)

// Provider ids. They are the wire ids in settings, provenance
// (PROVIDER:<id>) and book_external_ids.
const (
	OpenLibrary = "openlibrary"
	GoogleBooks = "googlebooks"
)

// MaxCandidates is the per-provider candidate cap (architecture §5).
const MaxCandidates = 5

var (
	// ErrUnavailable: breaker open, 429, 5xx, timeout, transport failure or a
	// malformed response. The caller records PROVIDER_UNAVAILABLE.
	ErrUnavailable = errors.New("metadata provider unavailable")
	// ErrNotFound: the provider answered and has no such record.
	ErrNotFound = errors.New("metadata provider: not found")
)

// Query is a candidate search. Empty fields are not sent.
type Query struct {
	ISBN     string // normalized ISBN-13 if known
	Title    string
	Authors  []string
	Language string
}

// Candidate is one provider record mapped onto the metadata groups.
//
// Absence is the natural representation of "the provider has no value": the
// group is simply not a key of Values. A candidate never carries an explicit
// null, because under OVERWRITE a null would clear the book's field (T004
// merge-engine decision). Use Set/SetList, which drop empty input, and
// Normalize, which Guarded applies to every candidate an adapter returns.
type Candidate struct {
	Provider   string          // provider id
	ExternalID string          // provider-native record id
	Values     metadata.Values // groups the provider has a value for
	CoverURL   string          // https, provider host only; "" if none
}

// NewCandidate returns a candidate with an empty value set.
func NewCandidate(providerID, externalID string) Candidate {
	return Candidate{Provider: providerID, ExternalID: externalID, Values: metadata.Values{}}
}

// Set stores a scalar group, or leaves it absent when s is blank.
func (c *Candidate) Set(g metadata.Group, s string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return
	}
	if c.Values == nil {
		c.Values = metadata.Values{}
	}
	c.Values[g] = metadata.StrValue(s)
}

// SetList stores a multi-valued group with blank entries removed, or leaves it
// absent when nothing remains.
func (c *Candidate) SetList(g metadata.Group, items []string) {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it = strings.TrimSpace(it); it != "" {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return
	}
	if c.Values == nil {
		c.Values = metadata.Values{}
	}
	c.Values[g] = metadata.ListValue(out...)
}

// Has reports whether the provider supplied a value for g.
func (c Candidate) Has(g metadata.Group) bool {
	_, ok := c.Values[g]
	return ok
}

// Normalize removes every null or empty group so absence is the only way to
// say "no value", and never returns a nil Values map.
func (c *Candidate) Normalize() {
	if c.Values == nil {
		c.Values = metadata.Values{}
		return
	}
	for g, v := range c.Values {
		if v.IsEmpty() {
			delete(c.Values, g)
		}
	}
}

// Provider is one external metadata source. Implementations must be safe for
// concurrent use and must honour ctx.
type Provider interface {
	ID() string
	// Search returns at most limit candidates; no hit is an empty slice and a
	// nil error.
	Search(ctx context.Context, q Query, limit int) ([]Candidate, error)
	// Fetch returns one record by its provider id, or ErrNotFound.
	Fetch(ctx context.Context, externalID string) (Candidate, error)
	// FetchCover streams the candidate's cover from the provider's own image
	// host. The caller closes the reader.
	FetchCover(ctx context.Context, c Candidate) (io.ReadCloser, error)
}

// StatusError is a non-2xx, non-404 HTTP answer. Adapters return it (via
// CheckStatus) so Guarded can tell a 429 from a 5xx.
type StatusError struct {
	Status int
}

func (e *StatusError) Error() string { return fmt.Sprintf("http status %d", e.Status) }

// CheckStatus maps an HTTP response status for adapters: 2xx is nil, 404 and
// 410 are ErrNotFound, anything else is a *StatusError. It does not read or
// close the body.
func CheckStatus(resp *http.Response) error {
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrNotFound
	default:
		return &StatusError{Status: resp.StatusCode}
	}
}

// Error is what Guarded returns for a failed call. Its message carries only
// the provider id, the operation and a short code: never a URL, query string
// or key. It unwraps to ErrUnavailable or ErrNotFound.
type Error struct {
	Provider string
	Op       string // "search" | "fetch" | "cover"
	Code     string // see the code* constants
	Status   int    // HTTP status when known, else 0
	kind     error
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("metadata provider %s: %s: %s", e.Provider, e.Op, e.Code)
	if e.Status != 0 {
		msg += fmt.Sprintf(" (status %d)", e.Status)
	}
	return msg
}

func (e *Error) Unwrap() error { return e.kind }

// Short failure codes. They are the only error text that reaches logs, stats
// and the provider status endpoint.
const (
	CodeBreakerOpen = "circuit_open"
	CodeRateLimited = "rate_limited"
	CodeHTTPStatus  = "http_error"
	CodeTimeout     = "timeout"
	CodeNetwork     = "network_error"
	CodeBadResponse = "bad_response"
	CodeNotFound    = "not_found"
	CodeRateRefused = "rate_limit_refused"
)
