package enrich

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

var (
	// ErrProposalNotFound: unknown, invisible (A36) or unlisted proposal id
	// (404 PROPOSAL_NOT_FOUND).
	ErrProposalNotFound = errors.New("enrich: proposal not found")
	// ErrBulkLimitExceeded: more than MaxProposalBatch items (400 BULK_LIMIT_EXCEEDED).
	ErrBulkLimitExceeded = errors.New("enrich: bulk limit exceeded")
)

// MaxProposalBatch caps one apply call ({items} length and {all:true} work, A48).
const MaxProposalBatch = 500

// Skip reasons reported per field by ApplyProposals.
const (
	ProposalSkipLocked      = "LOCKED"       // the group was locked since the proposal
	ProposalSkipChanged     = "CHANGED"      // the group's value or provenance changed since
	ProposalSkipExpired     = "EXPIRED"      // the proposal passed its expiry
	ProposalSkipNotSelected = "NOT_SELECTED" // the caller named other fields
)

// ProposalApplyItem selects one proposal; empty Fields means every field.
type ProposalApplyItem struct {
	ID     int64
	Fields []metadata.Group
}

// ApplyProposalsInput is POST /metadata/proposals/apply.
type ApplyProposalsInput struct {
	User *domain.User // nil: system actor
	// Items XOR All. All processes at most MaxProposalBatch proposals with
	// matchScore >= MinScore, ordered by score descending.
	Items     []ProposalApplyItem
	All       bool
	MinScore  int
	LibraryID *int64
	// ExpiredIsNotFound makes an expired id in Items ErrProposalNotFound for
	// the whole request (the HTTP contract, A36). Unset, an expired proposal is
	// reported per field as EXPIRED.
	ExpiredIsNotFound bool
}

// ProposalSkip is one field that was not applied.
type ProposalSkip struct {
	Field  metadata.Group
	Reason string
}

// ProposalApplyResult is the per-proposal outcome.
type ProposalApplyResult struct {
	ID      int64
	BookID  int64
	Applied []metadata.Group
	Skipped []ProposalSkip
}

// ApplyProposalsResult is the apply response.
type ApplyProposalsResult struct {
	Results []ProposalApplyResult
	// Remaining counts matching proposals NOT considered by this call because of
	// the MaxProposalBatch cap (always 0 for Items).
	Remaining int
}

// ApplyProposals applies pending proposals as provider data. Each field is
// re-checked for staleness (BaseHash: value, lock and provenance since the
// proposal was made) and skipped individually; a proposal with at least one
// applied field is deleted. A fully skipped proposal stays pending when named
// by Items, but is deleted by an {all:true} call (A75): a stale base never
// becomes fresh again, and keeping it would let a "repeat until remaining is 0"
// client re-select the same top-scored rows forever. Unknown or invisible ids
// in Items give ErrProposalNotFound for the whole request (nothing applied);
// more than MaxProposalBatch items is ErrBulkLimitExceeded. Applied books are
// announced in one batched BooksUpdated per library after commit; a provider
// cover (when the proposal carries one and the cover is neither locked nor
// MANUAL) is fetched through the adapter after the commit.
func (s *Service) ApplyProposals(ctx context.Context, in ApplyProposalsInput) (ApplyProposalsResult, error) {
	if s.Proposals == nil {
		return ApplyProposalsResult{}, errors.New("enrich: proposal store is not configured")
	}
	var details []string
	switch {
	case in.All && len(in.Items) > 0:
		details = append(details, "exactly one of items and all is required")
	case !in.All && len(in.Items) == 0:
		details = append(details, "items: at least one item is required (or all: true)")
	}
	if in.All && (in.MinScore < 0 || in.MinScore > 100) {
		details = append(details, "minScore: must be between 0 and 100")
	}
	if len(in.Items) > MaxProposalBatch {
		return ApplyProposalsResult{}, ErrBulkLimitExceeded
	}
	if len(details) > 0 {
		return ApplyProposalsResult{}, &ValidationError{Details: details}
	}

	now := time.Now()
	var (
		res     ApplyProposalsResult
		covers  []coverJob
		perLib  map[int64][]int64
		reqIdx  map[int64]int
		wantIDs []int64
	)
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		res, covers, perLib = ApplyProposalsResult{Results: []ProposalApplyResult{}}, nil, map[int64][]int64{}

		var rows []postgres.ProposalRow
		if in.All {
			min := in.MinScore
			listed, total, err := s.Proposals.ListProposals(ctx, tx.Tx, in.User,
				postgres.ProposalFilter{LibraryID: in.LibraryID, MinScore: &min},
				postgres.ProposalSortScore, true, now, MaxProposalBatch, 0)
			if err != nil {
				return err
			}
			ids := make([]int64, len(listed))
			for i, r := range listed {
				ids[i] = r.ID
			}
			locked, err := s.Proposals.ProposalsByIDsTx(ctx, tx.Tx, in.User, ids)
			if err != nil {
				return err
			}
			byID := make(map[int64]postgres.ProposalRow, len(locked))
			for _, r := range locked {
				byID[r.ID] = r
			}
			for _, id := range ids { // keep the score-descending order
				if r, ok := byID[id]; ok {
					rows = append(rows, r)
				}
			}
			res.Remaining = max(int(total)-len(listed), 0)
		} else {
			reqIdx, wantIDs = map[int64]int{}, nil
			for _, it := range in.Items {
				if _, dup := reqIdx[it.ID]; !dup {
					reqIdx[it.ID] = len(wantIDs)
					wantIDs = append(wantIDs, it.ID)
				}
			}
			got, err := s.Proposals.ProposalsByIDsTx(ctx, tx.Tx, in.User, wantIDs)
			if err != nil {
				return err
			}
			if len(got) != len(wantIDs) {
				return ErrProposalNotFound
			}
			if in.ExpiredIsNotFound {
				for _, r := range got {
					if !r.ExpiresAt.After(now) {
						return ErrProposalNotFound
					}
				}
			}
			rows = got
			slices.SortFunc(rows, func(a, b postgres.ProposalRow) int { return reqIdx[a.ID] - reqIdx[b.ID] })
		}

		sel := map[int64][]metadata.Group{}
		for _, it := range in.Items {
			sel[it.ID] = append(sel[it.ID], it.Fields...)
		}
		var consume []int64
		for _, row := range rows {
			r, cj, done, err := s.applyOne(ctx, tx.Tx, row, sel[row.ID], now, in.All)
			if err != nil {
				return err
			}
			res.Results = append(res.Results, r)
			if done {
				consume = append(consume, row.ID)
			}
			if len(r.Applied) > 0 {
				perLib[row.LibraryID] = append(perLib[row.LibraryID], row.BookID)
			}
			if cj != nil {
				covers = append(covers, *cj)
			}
		}
		if _, err := s.Proposals.DeleteProposalsTx(ctx, tx.Tx, consume); err != nil {
			return err
		}
		if s.Events != nil && len(perLib) > 0 {
			libs := make([]int64, 0, len(perLib))
			for l := range perLib {
				libs = append(libs, l)
			}
			slices.Sort(libs)
			ctxPush := context.WithoutCancel(ctx)
			tx.AfterCommit(func() {
				for _, l := range libs {
					s.Events.BooksUpdated(ctxPush, l, perLib[l]...)
				}
			})
		}
		return nil
	})
	if err != nil {
		return ApplyProposalsResult{}, err
	}

	// Provider covers: network work, so after the commit and outside any lock.
	idx := map[int64]int{}
	for i, r := range res.Results {
		idx[r.ID] = i
	}
	for _, cj := range covers {
		if s.applyProposalCover(ctx, cj) {
			i := idx[cj.proposalID]
			res.Results[i].Applied = append(res.Results[i].Applied, metadata.GroupCover)
		}
	}
	return res, nil
}

// coverJob is a provider cover to install after the commit.
type coverJob struct {
	proposalID int64
	bookID     int64
	libraryID  int64
	provider   string
	externalID string
}

// coverReplaceable: an empty, GENERATED or provider-sourced cover may be
// replaced by a provider cover; a locked or MANUAL/EMBEDDED one never is.
func coverReplaceable(st metadata.State) bool {
	if st.Locked[metadata.GroupCover] {
		return false
	}
	if st.Current[metadata.GroupCover].IsEmpty() {
		return true
	}
	switch st.Sources[metadata.GroupCover].Kind {
	case metadata.KindGenerated, metadata.KindProvider:
		return true
	}
	return false
}

func (s *Service) applyProposalCover(ctx context.Context, cj coverJob) bool {
	if s.Covers == nil || s.Providers == nil {
		return false
	}
	data, err := s.providerCoverImage(ctx, cj.provider, cj.externalID)
	if err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "proposal apply: provider cover not applied", "book_id", cj.bookID, "provider", cj.provider, "err", err)
		}
		return false
	}
	_, err = s.setCoverIf(ctx, CoverTarget{BookID: cj.bookID, LibraryID: cj.libraryID},
		metadata.Provider(cj.provider), lockKeep, data, coverReplaceable)
	if err != nil {
		if !errors.Is(err, errCoverGuard) && ctx.Err() == nil {
			slog.WarnContext(ctx, "proposal apply: installing the provider cover failed", "book_id", cj.bookID, "err", err)
		}
		return false
	}
	return true
}

// applyOne applies one locked proposal inside tx. consume reports whether the
// proposal row must be deleted.
func (s *Service) applyOne(ctx context.Context, tx pgx.Tx, row postgres.ProposalRow, sel []metadata.Group,
	now time.Time, all bool) (res ProposalApplyResult, cj *coverJob, consume bool, err error) {
	res = ProposalApplyResult{ID: row.ID, BookID: row.BookID, Applied: []metadata.Group{}, Skipped: []ProposalSkip{}}
	expired := !row.ExpiresAt.After(now)

	st, err := s.Store.ReadMetadataState(ctx, tx, row.BookID)
	missing := errors.Is(err, postgres.ErrNotFound)
	if err != nil && !missing {
		return res, nil, false, err
	}

	patch := metadata.Patch{}
	for _, f := range row.Fields {
		g := metadata.Group(f.Field)
		skip := func(reason string) { res.Skipped = append(res.Skipped, ProposalSkip{Field: g, Reason: reason}) }
		_, known := metadata.ParseGroup(f.Field)
		switch {
		case len(sel) > 0 && !slices.Contains(sel, g):
			skip(ProposalSkipNotSelected)
		case expired:
			skip(ProposalSkipExpired)
		case missing || !known:
			skip(ProposalSkipChanged)
		case st.Locked[g]:
			skip(ProposalSkipLocked)
		case BaseHash(st, g) != f.BaseHash:
			skip(ProposalSkipChanged)
		default:
			v, ok := ValueFromJSON(g, f.Proposed)
			if ok && !v.IsEmpty() {
				if fd, has := metadata.Lookup(g); has {
					nv, verr := fd.Validate(v)
					if verr == nil && !nv.IsEmpty() {
						patch[g] = metadata.Change{Value: nv, Source: metadata.Provider(row.Provider), Locked: false}
						continue
					}
				}
			}
			skip(ProposalSkipChanged)
		}
	}

	if len(patch) > 0 {
		score := row.MatchScore
		if err := s.Store.ApplyMetadataPatch(ctx, tx, row.BookID, patch,
			postgres.PatchOptions{SetMatchScore: true, MatchScore: &score}); err != nil {
			return res, nil, false, err
		}
		rec, ok := s.Store.(ExternalIDRecorder)
		if !ok {
			return res, nil, false, errors.New("enrich: store cannot record external ids")
		}
		if err := rec.UpsertExternalID(ctx, tx, row.BookID, row.Provider, row.ExternalID); err != nil {
			return res, nil, false, err
		}
		res.Applied = patchGroups(patch)
		consume = true

		coverWanted := len(sel) == 0 || slices.Contains(sel, metadata.GroupCover)
		if coverWanted && row.CoverURL != nil && coverReplaceable(st) {
			cj = &coverJob{proposalID: row.ID, bookID: row.BookID, libraryID: row.LibraryID,
				provider: row.Provider, externalID: row.ExternalID}
		}
	} else if all {
		consume = true // A75: a fully stale proposal cannot apply later
	}
	return res, cj, consume, nil
}

// RejectProposalsInput is POST /metadata/proposals/reject.
type RejectProposalsInput struct {
	User *domain.User
	// IDs XOR All. All rejects every visible proposal with matchScore <= MaxScore
	// (nil: no bound), optionally within one library.
	IDs       []int64
	All       bool
	MaxScore  *int
	LibraryID *int64
}

// RejectProposals deletes the selected proposals and returns how many. An
// unknown, invisible or expired id in IDs is ErrProposalNotFound and nothing is
// rejected.
func (s *Service) RejectProposals(ctx context.Context, in RejectProposalsInput) (int64, error) {
	if s.Proposals == nil {
		return 0, errors.New("enrich: proposal store is not configured")
	}
	if in.All == (len(in.IDs) > 0) {
		return 0, &ValidationError{Details: []string{"exactly one of ids and all is required"}}
	}
	if in.MaxScore != nil && (*in.MaxScore < 0 || *in.MaxScore > 100) {
		return 0, &ValidationError{Details: []string{"maxScore: must be between 0 and 100"}}
	}
	now := time.Now()
	var n int64
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		var ids []int64
		if in.All {
			var err error
			ids, err = s.Proposals.ProposalIDs(ctx, tx.Tx, in.User,
				postgres.ProposalFilter{LibraryID: in.LibraryID, MaxScore: in.MaxScore}, now)
			if err != nil {
				return err
			}
		} else {
			want := slices.Clone(in.IDs)
			slices.Sort(want)
			want = slices.Compact(want)
			got, err := s.Proposals.ProposalsByIDsTx(ctx, tx.Tx, in.User, want)
			if err != nil {
				return err
			}
			if len(got) != len(want) {
				return ErrProposalNotFound
			}
			for _, r := range got {
				if !r.ExpiresAt.After(now) {
					return ErrProposalNotFound
				}
				ids = append(ids, r.ID)
			}
		}
		var err error
		n, err = s.Proposals.DeleteProposalsTx(ctx, tx.Tx, ids)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ProposalListInput is GET /metadata/proposals after parsing.
type ProposalListInput struct {
	User      *domain.User
	LibraryID *int64
	TaskID    *string
	MinScore  *int
	MaxScore  *int
	// Sort is a postgres.ProposalSort* constant.
	Sort          string
	Desc          bool
	Limit, Offset int
}

// ListProposals returns one page of the visible, unexpired proposals and the
// filtered total.
func (s *Service) ListProposals(ctx context.Context, in ProposalListInput) ([]postgres.ProposalRow, int64, error) {
	if s.Proposals == nil {
		return nil, 0, errors.New("enrich: proposal store is not configured")
	}
	var (
		rows  []postgres.ProposalRow
		total int64
	)
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		var err error
		rows, total, err = s.Proposals.ListProposals(ctx, tx.Tx, in.User,
			postgres.ProposalFilter{LibraryID: in.LibraryID, TaskID: in.TaskID, MinScore: in.MinScore, MaxScore: in.MaxScore},
			in.Sort, in.Desc, time.Now(), in.Limit, in.Offset)
		return err
	})
	return rows, total, err
}

// GetProposal returns one visible, unexpired proposal; anything else is
// ErrProposalNotFound.
func (s *Service) GetProposal(ctx context.Context, user *domain.User, id int64) (*postgres.ProposalRow, error) {
	if s.Proposals == nil {
		return nil, errors.New("enrich: proposal store is not configured")
	}
	var row *postgres.ProposalRow
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		var err error
		row, err = s.Proposals.ProposalByID(ctx, tx.Tx, user, id, time.Now())
		if errors.Is(err, postgres.ErrNotFound) {
			return ErrProposalNotFound
		}
		return err
	})
	return row, err
}
