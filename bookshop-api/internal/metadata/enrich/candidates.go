package enrich

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

// Per-provider outcome of a candidate search (contracts/metadata-rest.md).
const (
	StatusOK          = "OK"
	StatusNoResults   = "NO_RESULTS"
	StatusUnavailable = "UNAVAILABLE"
	StatusDisabled    = "DISABLED"
)

// CandidateTimeout bounds one provider's whole contribution to a candidates
// request (FR-017): the stored-id fetch and the search together.
const CandidateTimeout = 8 * time.Second

// candidateTimeout is CandidateTimeout; tests shorten it.
var candidateTimeout = CandidateTimeout

// CandidateOverride is the optional query override of a candidates request. A
// nil field keeps the book's own value; a non-nil field replaces it (an empty
// string clears it).
type CandidateOverride struct {
	ISBN      *string
	Title     *string
	Author    *string
	Providers []string
}

func (o CandidateOverride) hasQuery() bool {
	return o.ISBN != nil || o.Title != nil || o.Author != nil
}

// CandidatesInput is one candidates request. Identity and ExternalIDs are the
// book's stored evidence, read by the caller through the visibility check; the
// search itself never touches the database.
type CandidatesInput struct {
	BookID      int64
	Identity    metadata.Identity
	ExternalIDs map[string]string // provider id -> the book's id there
	Override    CandidateOverride
}

// CandidateQuery is the query that actually ran. ISBN is the ISBN-13 digits.
type CandidateQuery struct {
	ISBN    string
	Title   string
	Authors []string
}

// ProviderStatus is one provider's outcome. Error is a short message that
// never carries a key, a URL or a query string.
type ProviderStatus struct {
	ID     string
	Status string
	Error  string // "" when none
}

// Candidate is one provider record scored against the query.
type Candidate struct {
	Provider   string
	ExternalID string
	MatchScore int
	Values     metadata.Values
	CoverURL   string
}

// CandidatesResult is the outcome of a candidates request. Candidates is never
// nil; they are ordered by score (desc), then provider priority.
type CandidatesResult struct {
	BookID     int64
	Query      CandidateQuery
	Providers  []ProviderStatus
	Candidates []Candidate
}

// Candidates searches the enabled providers in parallel for records matching
// the book (or the override) and returns them ranked, with a per-provider
// status. A provider failure is a status, never an error. A *ValidationError
// means the query was empty (A34); ErrProviderNotFound means the override
// named an unknown provider.
func (s *Service) Candidates(ctx context.Context, in CandidatesInput) (CandidatesResult, error) {
	reg, err := s.registry(ctx)
	if err != nil {
		return CandidatesResult{}, err
	}
	return candidatesWith(ctx, reg, in)
}

// candidatesWith is Candidates over an explicit registry snapshot. The bulk
// refresh uses it with the registry read once at run start (A38). reg may be
// nil (no providers).
func candidatesWith(ctx context.Context, reg *provider.Registry, in CandidatesInput) (CandidatesResult, error) {
	q, details := buildQuery(in)
	if len(details) > 0 {
		return CandidatesResult{}, &ValidationError{Details: details}
	}
	ids, err := selectProviders(reg, in.Override.Providers)
	if err != nil {
		return CandidatesResult{}, err
	}

	res := CandidatesResult{BookID: in.BookID, Query: q, Providers: make([]ProviderStatus, len(ids)), Candidates: []Candidate{}}
	evidence := metadata.Identity{ISBN: q.ISBN, Title: q.Title, Authors: q.Authors}
	pq := provider.Query{ISBN: q.ISBN, Title: q.Title, Authors: q.Authors}
	// An explicit override means "search for this": the stored id shortcut
	// would answer the old record instead.
	useStored := !in.Override.hasQuery()

	found := make([][]Candidate, len(ids))
	var g errgroup.Group
	for i, id := range ids {
		p, ok := reg.Get(id)
		if !ok {
			res.Providers[i] = ProviderStatus{ID: id, Status: StatusDisabled}
			continue
		}
		stored := ""
		if useStored {
			stored = in.ExternalIDs[id]
		}
		g.Go(func() error { // never returns an error: failures become statuses
			cands, st := searchOne(ctx, p, pq, stored, evidence)
			res.Providers[i], found[i] = st, cands
			return nil
		})
	}
	_ = g.Wait()
	if err := ctx.Err(); err != nil {
		return CandidatesResult{}, err
	}

	for _, cs := range found {
		res.Candidates = append(res.Candidates, cs...)
	}
	rank := map[string]int{}
	for i, id := range ids {
		rank[id] = i
	}
	sort.SliceStable(res.Candidates, func(a, b int) bool {
		x, y := res.Candidates[a], res.Candidates[b]
		if x.MatchScore != y.MatchScore {
			return x.MatchScore > y.MatchScore
		}
		return rank[x.Provider] < rank[y.Provider]
	})
	return res, nil
}

// registry returns the provider registry; a service with none wired behaves
// like one with no providers at all.
func (s *Service) registry(ctx context.Context) (*provider.Registry, error) {
	if s.Providers == nil {
		return nil, nil
	}
	reg, err := s.Providers.Registry(ctx)
	if err != nil {
		return nil, fmt.Errorf("provider registry: %w", err)
	}
	return reg, nil
}

// selectProviders returns the provider ids to report on, in registry order:
// the named ones (unknown id: ErrProviderNotFound) or every known provider.
func selectProviders(reg *provider.Registry, named []string) ([]string, error) {
	var all []string
	if reg != nil {
		all = reg.IDs()
	}
	if len(named) == 0 {
		return all, nil
	}
	for _, id := range named {
		if reg == nil || !reg.Known(id) {
			return nil, ErrProviderNotFound
		}
	}
	out := make([]string, 0, len(named))
	for _, id := range all {
		if slices.Contains(named, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// buildQuery merges the override over the book's evidence. An ISBN override
// must be a valid ISBN; a search needs an ISBN or a title (A34).
func buildQuery(in CandidatesInput) (CandidateQuery, []string) {
	var details []string
	q := CandidateQuery{Title: strings.TrimSpace(in.Identity.Title)}
	if d, err := metadata.NormalizeISBN(in.Identity.ISBN); err == nil {
		q.ISBN = d
	}
	q.Authors = cleanAuthors(in.Identity.Authors)

	o := in.Override
	if o.ISBN != nil {
		q.ISBN = ""
		if raw := strings.TrimSpace(*o.ISBN); raw != "" {
			d, err := metadata.NormalizeISBN(raw)
			if err != nil {
				details = append(details, "isbn: "+trimErr(err))
			}
			q.ISBN = d
		}
	}
	if o.Title != nil {
		q.Title = ""
		if raw := strings.TrimSpace(*o.Title); raw != "" {
			t, err := metadata.ValidateTitle(raw)
			if err != nil {
				details = append(details, "title: "+trimErr(err))
			}
			q.Title = t
		}
	}
	if o.Author != nil {
		q.Authors = nil
		if raw := strings.TrimSpace(*o.Author); raw != "" {
			a, err := metadata.ValidateOptionalText(raw, metadata.MaxShortText)
			if err != nil {
				details = append(details, "author: "+trimErr(err))
			}
			q.Authors = cleanAuthors([]string{a})
		}
	}
	if len(details) == 0 && q.ISBN == "" && q.Title == "" {
		details = append(details, "query: an isbn or a title is required")
	}
	if q.Authors == nil {
		q.Authors = []string{}
	}
	return q, details
}

func cleanAuthors(in []string) []string {
	out := make([]string, 0, len(in))
	for _, a := range in {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// searchOne runs one provider: the stored external id first, then the search.
// It returns the scored candidates and the provider's status.
func searchOne(ctx context.Context, p provider.Provider, q provider.Query, storedID string, evidence metadata.Identity) ([]Candidate, ProviderStatus) {
	st := ProviderStatus{ID: p.ID()}
	pctx, cancel := context.WithTimeout(ctx, candidateTimeout)
	defer cancel()

	var raw []provider.Candidate
	if storedID != "" {
		// Any miss or failure falls through to the search, which reports the
		// provider's health accurately.
		if c, err := p.Fetch(pctx, storedID); err == nil {
			raw = []provider.Candidate{c}
		}
	}
	if raw == nil {
		cs, err := p.Search(pctx, q, provider.MaxCandidates)
		switch {
		case err == nil:
			raw = cs
		case errors.Is(err, provider.ErrNotFound):
			// no hit
		default:
			st.Status, st.Error = StatusUnavailable, failureText(pctx, ctx, err)
			return nil, st
		}
	}

	out := make([]Candidate, 0, len(raw))
	for _, c := range raw {
		out = append(out, Candidate{
			Provider:   p.ID(),
			ExternalID: c.ExternalID,
			MatchScore: metadata.MatchScore(evidence, candidateIdentity(c)),
			Values:     c.Values,
			CoverURL:   c.CoverURL,
		})
	}
	st.Status = StatusOK
	if len(out) == 0 {
		st.Status = StatusNoResults
	}
	return out, st
}

// candidateIdentity is the identity evidence of a provider record.
func candidateIdentity(c provider.Candidate) metadata.Identity {
	return metadata.Identity{
		ISBN:    c.Values[metadata.GroupISBN].Str,
		Title:   c.Values[metadata.GroupTitle].Str,
		Authors: c.Values[metadata.GroupAuthors].List,
	}
}

// failureText is the short, secret-free reason for an UNAVAILABLE status.
// provider.Error messages hold only the provider id, the operation and a code.
func failureText(pctx, parent context.Context, err error) string {
	var pe *provider.Error
	switch {
	case errors.As(err, &pe):
		return pe.Error()
	case pctx.Err() != nil && parent.Err() == nil:
		return "timeout"
	}
	return "provider unavailable"
}
