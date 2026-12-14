package enrich

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

var (
	// ErrRefreshAlreadyRunning: a METADATA_REFRESH task is queued or running
	// (409 METADATA_REFRESH_ALREADY_RUNNING).
	ErrRefreshAlreadyRunning = errors.New("enrich: a metadata refresh is already running")
	// ErrLibraryNotFound: the requested libraryId is not visible to the caller
	// (404 LIBRARY_NOT_FOUND).
	ErrLibraryNotFound = errors.New("enrich: library not found")
	// ErrItemNotPending: the ledger row of an item was not PENDING any more (a
	// duplicate delivery after a crash). Nothing was written; the worker moves on.
	ErrItemNotPending = errors.New("enrich: refresh item is not pending")
)

const (
	// ProposalTTL is how long a pending proposal lives (FR-027).
	ProposalTTL = 30 * 24 * time.Hour
	// DefaultAutoApplyThreshold is the shipped metadata.autoApplyThreshold.
	DefaultAutoApplyThreshold = 80
)

// RefreshRun is the per-run option snapshot. It is taken when the run starts
// (A38) and travels in the River job args, so a settings change mid-run only
// affects the next run. JSON-serialisable.
type RefreshRun struct {
	Mode metadata.Mode `json:"mode"` // FILL_GAPS | OVERWRITE
	// Review: every best candidate becomes a proposal; nothing is auto-applied.
	Review bool `json:"review"`
	// AutoApplyThreshold: a non-review run applies a candidate whose matchScore
	// is >= this and proposes a lower-scoring one (FR-022).
	AutoApplyThreshold int `json:"autoApplyThreshold"`
	// FieldPriority is the provider order per group, already merged over the
	// settings default; a group without an entry uses the registry order.
	FieldPriority         map[metadata.Group][]string `json:"fieldPriority,omitempty"`
	GenerateMissingCovers bool                        `json:"generateMissingCovers,omitempty"`
}

// RefreshQueue enqueues the River job and the QUEUED task row inside the
// caller's transaction. *jobs.MetadataRefreshQueue satisfies it. It returns the
// new task id, and ErrRefreshAlreadyRunning when the one-active-per-type index
// refuses the task (the transaction is then aborted and must be rolled back).
type RefreshQueue interface {
	SubmitRefreshTx(ctx context.Context, tx pgx.Tx, libraryID *int64, run RefreshRun) (taskID string, err error)
}

// RefreshLedgerStore is the resume ledger. *postgres.RefreshLedger satisfies it.
type RefreshLedgerStore interface {
	InsertRefreshItemsTx(ctx context.Context, tx pgx.Tx, taskID string, user *domain.User, scope postgres.RefreshScope) (int64, error)
	FinishRefreshItemTx(ctx context.Context, tx pgx.Tx, taskID string, bookID int64, outcome domain.RefreshOutcome) error
}

// ProposalRepo is the proposal storage. *postgres.ProposalStore satisfies it.
type ProposalRepo interface {
	UpsertProposalTx(ctx context.Context, tx pgx.Tx, p domain.Proposal) (int64, error)
	ProposalsByIDsTx(ctx context.Context, tx pgx.Tx, user *domain.User, ids []int64) ([]postgres.ProposalRow, error)
	ListProposals(ctx context.Context, q postgres.Queryer, user *domain.User, f postgres.ProposalFilter,
		field string, desc bool, now time.Time, limit, offset int) ([]postgres.ProposalRow, int64, error)
	DeleteProposalsTx(ctx context.Context, tx pgx.Tx, ids []int64) (int64, error)
	ProposalByID(ctx context.Context, q postgres.Queryer, user *domain.User, id int64, now time.Time) (*postgres.ProposalRow, error)
	ProposalIDs(ctx context.Context, q postgres.Queryer, user *domain.User, f postgres.ProposalFilter, now time.Time) ([]int64, error)
}

var (
	_ RefreshLedgerStore = (*postgres.RefreshLedger)(nil)
	_ ProposalRepo       = (*postgres.ProposalStore)(nil)
)

// StartRefreshInput is POST /metadata/refresh after request decoding.
type StartRefreshInput struct {
	// User is the caller; nil is the system actor (no visibility filter).
	User *domain.User
	// Exactly one of BookIDs and LibraryID. Ids the caller cannot see are
	// dropped; an invisible LibraryID is ErrLibraryNotFound.
	BookIDs   []int64
	LibraryID *int64
	Mode      metadata.Mode
	// Review nil defaults to true for OVERWRITE and false for FILL_GAPS (FR-022).
	Review *bool
	// FieldPriority overrides the settings order per group for this run.
	FieldPriority         map[metadata.Group][]string
	GenerateMissingCovers bool
	// AutoApplyThreshold is the settings snapshot; 0 means DefaultAutoApplyThreshold.
	AutoApplyThreshold int
}

// StartRefreshResult describes the accepted run.
type StartRefreshResult struct {
	TaskID    string
	ItemCount int64
	Run       RefreshRun // the resolved options that were enqueued
}

// ExternalIDReader reads a book's stored provider ids. *postgres.BookStore
// satisfies it.
type ExternalIDReader interface {
	ExternalIDs(ctx context.Context, q postgres.Queryer, bookID int64) (map[string]string, error)
}

// PublishTask is optionally implemented by a RefreshQueue: StartRefresh calls
// it after the enqueue transaction commits so clients see the new task.
type taskPublisher interface {
	PublishTask(ctx context.Context, taskID string)
}

// StartRefresh resolves the scope, then in ONE transaction enqueues the task
// and River job (via Queue) and writes the PENDING ledger rows (via Ledger).
// A *ValidationError means a bad scope/mode or an empty resulting scope and
// nothing was written; ErrRefreshAlreadyRunning rolls everything back.
func (s *Service) StartRefresh(ctx context.Context, in StartRefreshInput) (StartRefreshResult, error) {
	if s.Queue == nil || s.Ledger == nil {
		return StartRefreshResult{}, errors.New("enrich: refresh queue and ledger are not configured")
	}
	var details []string
	if in.Mode != metadata.ModeFillGaps && in.Mode != metadata.ModeOverwrite {
		details = append(details, "mode: must be FILL_GAPS or OVERWRITE")
	}
	if (len(in.BookIDs) > 0) == (in.LibraryID != nil) {
		details = append(details, "scope: exactly one of bookIds and libraryId is required")
	}
	if in.AutoApplyThreshold < 0 || in.AutoApplyThreshold > 100 {
		details = append(details, "autoApplyThreshold: must be between 0 and 100")
	}
	prio, perr := s.checkFieldPriority(ctx, in.FieldPriority)
	if perr != nil {
		return StartRefreshResult{}, perr
	}
	details = append(details, prio...)
	if len(details) > 0 {
		return StartRefreshResult{}, &ValidationError{Details: details}
	}

	run := RefreshRun{
		Mode:                  in.Mode,
		Review:                in.Mode == metadata.ModeOverwrite,
		AutoApplyThreshold:    in.AutoApplyThreshold,
		FieldPriority:         cloneFieldPriority(in.FieldPriority),
		GenerateMissingCovers: in.GenerateMissingCovers,
	}
	if in.Review != nil {
		run.Review = *in.Review
	}
	if run.AutoApplyThreshold == 0 {
		run.AutoApplyThreshold = DefaultAutoApplyThreshold
	}

	var res StartRefreshResult
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		if in.LibraryID != nil {
			if err := checkLibraryVisible(ctx, tx.Tx, in.User, *in.LibraryID); err != nil {
				return err
			}
		}
		id, err := s.Queue.SubmitRefreshTx(ctx, tx.Tx, in.LibraryID, run)
		if err != nil {
			return err
		}
		n, err := s.Ledger.InsertRefreshItemsTx(ctx, tx.Tx, id, in.User,
			postgres.RefreshScope{BookIDs: in.BookIDs, LibraryID: in.LibraryID})
		if err != nil {
			return err
		}
		if n == 0 {
			return &ValidationError{Details: []string{"scope: no visible books to refresh"}}
		}
		if p, ok := s.Queue.(taskPublisher); ok {
			tx.AfterCommit(func() { p.PublishTask(context.WithoutCancel(ctx), id) })
		}
		res = StartRefreshResult{TaskID: id, ItemCount: n, Run: run}
		return nil
	})
	if err != nil {
		return StartRefreshResult{}, err
	}
	return res, nil
}

func cloneFieldPriority(in map[metadata.Group][]string) map[metadata.Group][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[metadata.Group][]string, len(in))
	for g, ids := range in {
		out[g] = slices.Clone(ids)
	}
	return out
}

// checkFieldPriority validates the per-run provider order: known groups and,
// when a provider registry is wired, known provider ids.
func (s *Service) checkFieldPriority(ctx context.Context, prio map[metadata.Group][]string) ([]string, error) {
	if len(prio) == 0 {
		return nil, nil
	}
	reg, err := s.registry(ctx)
	if err != nil {
		return nil, err
	}
	var details []string
	groups := make([]string, 0, len(prio))
	for g := range prio {
		groups = append(groups, string(g))
	}
	slices.Sort(groups)
	for _, name := range groups {
		g := metadata.Group(name)
		if _, ok := metadata.ParseGroup(name); !ok || g == metadata.GroupCover {
			details = append(details, "fieldPriority: unknown field "+name)
			continue
		}
		for _, id := range prio[g] {
			if reg != nil && !reg.Known(id) {
				details = append(details, "fieldPriority."+name+": unknown provider "+id)
			}
		}
	}
	return details, nil
}

// checkLibraryVisible is ErrLibraryNotFound unless the library exists and the
// user may see it (a nil user is the system actor).
func checkLibraryVisible(ctx context.Context, tx interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, user *domain.User, libraryID int64) error {
	if user != nil && !user.Admin && !slices.Contains(user.LibraryIDs, libraryID) {
		return ErrLibraryNotFound
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM libraries WHERE id = $1)`, libraryID).Scan(&ok); err != nil {
		return fmt.Errorf("check library: %w", err)
	}
	if !ok {
		return ErrLibraryNotFound
	}
	return nil
}

// ItemInput is one book of a run.
type ItemInput struct {
	TaskID string
	BookID int64
	Run    RefreshRun
	// Registry is the provider snapshot taken at run start (A38).
	Registry *provider.Registry
}

// ItemResult is what one processed book produced.
type ItemResult struct {
	Outcome   domain.RefreshOutcome
	LibraryID int64
	// Applied are the groups written (outcome APPLIED); Proposed are the groups
	// stored in the proposal (outcome PROPOSED).
	Applied  []metadata.Group
	Proposed []metadata.Group
	// ProposalID is the stored proposal, 0 when none.
	ProposalID int64
	// MatchScore, Provider and ExternalID describe the chosen candidate; zero
	// values when there was none.
	MatchScore int
	Provider   string
	ExternalID string
}

// ProcessItem handles one PENDING ledger row end to end: fully locked books are
// SKIPPED_LOCKED without any provider call; otherwise candidates are gathered
// OUTSIDE any transaction (stored external id fetched before searching), every
// value is validated (invalid values are dropped, never fail the item), the
// best candidate per field is chosen by provider priority, and then ONE
// transaction applies (matchScore >= threshold, non-review) or upserts a
// superseding proposal, and moves the ledger row to its terminal outcome.
// Provider failures are outcomes (PROVIDER_UNAVAILABLE), never errors; a
// non-nil error means the item transaction rolled back and the row is still
// PENDING. Pushes are NOT sent here: the worker batches them from the results.
func (s *Service) ProcessItem(ctx context.Context, in ItemInput) (ItemResult, error) {
	if s.Ledger == nil {
		return ItemResult{}, errors.New("enrich: refresh ledger is not configured")
	}
	snap, found, err := s.readItem(ctx, in.BookID)
	if err != nil {
		return ItemResult{}, err
	}
	if !found {
		// Deleted since the run started: nothing to refresh.
		if err := s.finishItem(ctx, in, domain.RefreshFailed); err != nil {
			return ItemResult{}, err
		}
		return ItemResult{Outcome: domain.RefreshFailed}, nil
	}
	res := ItemResult{LibraryID: snap.libraryID}

	if metadata.AllLocked(snap.state) {
		res.Outcome = domain.RefreshSkippedLocked
		return res, s.finishItem(ctx, in, res.Outcome)
	}

	cres, err := candidatesWith(ctx, in.Registry, CandidatesInput{
		BookID: in.BookID, Identity: identityOf(snap.state), ExternalIDs: snap.externalIDs,
	})
	var verr *ValidationError
	switch {
	case errors.As(err, &verr):
		cres = CandidatesResult{} // nothing searchable: treated as no match
	case err != nil:
		return ItemResult{}, err // includes cancellation: the row stays PENDING
	}

	ranked := bestPerProvider(cres.Candidates)
	if len(ranked) == 0 {
		res.Outcome = domain.RefreshNoMatch
		if unavailableOnly(cres.Providers) {
			res.Outcome = domain.RefreshProviderUnavailable
		}
		res = s.withGeneratedCover(res, s.generateMissingCover(ctx, in, snap))
		return res, s.finishItem(ctx, in, res.Outcome)
	}

	primary := ranked[0]
	res.MatchScore, res.Provider, res.ExternalID = primary.MatchScore, primary.Provider, primary.ExternalID
	auto := !in.Run.Review && primary.MatchScore >= in.Run.AutoApplyThreshold
	eligible := ranked[:1]
	if auto {
		eligible = nil
		for _, c := range ranked {
			if c.MatchScore >= in.Run.AutoApplyThreshold {
				eligible = append(eligible, c)
			}
		}
	}
	assigned := assignFields(eligible, in.Run.FieldPriority, registryOrder(in.Registry))

	// US2 AC5 / A27: an auto-applied match also brings its provider cover when
	// the book's cover is fillable; the placeholder is only the fallback.
	coverGenerated := auto && s.applyRefreshCover(ctx, in, snap, eligible)
	if !coverGenerated {
		coverGenerated = s.generateMissingCover(ctx, in, snap)
	}

	err = s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		st, err := s.Store.ReadMetadataState(ctx, tx.Tx, in.BookID)
		if err != nil {
			return err
		}
		patch, contributors := mergeAssigned(st, assigned, eligible, in.Run.Mode)

		switch {
		case len(patch) == 0:
			res.Outcome = domain.RefreshUnchanged
		case auto:
			score := int16(primary.MatchScore)
			if err := s.Store.ApplyMetadataPatch(ctx, tx.Tx, in.BookID, patch,
				postgres.PatchOptions{SetMatchScore: true, MatchScore: &score}); err != nil {
				return err
			}
			rec, ok := s.Store.(ExternalIDRecorder)
			if !ok {
				return errors.New("enrich: store cannot record external ids")
			}
			for _, c := range contributors {
				if err := rec.UpsertExternalID(ctx, tx.Tx, in.BookID, c.Provider, c.ExternalID); err != nil {
					return err
				}
			}
			res.Outcome, res.Applied = domain.RefreshApplied, patchGroups(patch)
		default:
			if s.Proposals == nil {
				return errors.New("enrich: proposal store is not configured")
			}
			taskID := in.TaskID
			p := domain.Proposal{
				BookID: in.BookID, TaskID: &taskID, Provider: primary.Provider, ExternalID: primary.ExternalID,
				MatchScore: int16(primary.MatchScore), Fields: proposalFields(st, patch),
				CoverURL: safeCoverURL(primary.CoverURL), ExpiresAt: time.Now().Add(ProposalTTL),
			}
			id, err := s.Proposals.UpsertProposalTx(ctx, tx.Tx, p)
			if err != nil {
				return err
			}
			res.Outcome, res.ProposalID, res.Proposed = domain.RefreshProposed, id, patchGroups(patch)
		}
		res = s.withGeneratedCover(res, coverGenerated)
		if err := s.Ledger.FinishRefreshItemTx(ctx, tx.Tx, in.TaskID, in.BookID, res.Outcome); err != nil {
			if errors.Is(err, postgres.ErrNotFound) {
				return ErrItemNotPending
			}
			return err
		}
		return nil
	})
	if err != nil {
		return ItemResult{}, err
	}
	return res, nil
}

// itemSnapshot is what the pre-read of an item collects.
type itemSnapshot struct {
	state       metadata.State
	libraryID   int64
	externalIDs map[string]string
}

// readItem reads the book's state, library and stored provider ids in one short
// transaction. found is false for a missing or soft-deleted book.
func (s *Service) readItem(ctx context.Context, bookID int64) (snap itemSnapshot, found bool, err error) {
	err = s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT b.library_id FROM books b WHERE b.id = $1 AND `+postgres.ActiveBookPred, bookID).Scan(&snap.libraryID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("read book %d: %w", bookID, err)
		}
		st, err := s.Store.ReadMetadataState(ctx, tx.Tx, bookID)
		if errors.Is(err, postgres.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		snap.state, snap.externalIDs, found = st, map[string]string{}, true
		if r, ok := s.Store.(ExternalIDReader); ok {
			if snap.externalIDs, err = r.ExternalIDs(ctx, tx.Tx, bookID); err != nil {
				return err
			}
		}
		return nil
	})
	return snap, found, err
}

// finishItem moves the ledger row to outcome in its own transaction.
func (s *Service) finishItem(ctx context.Context, in ItemInput, outcome domain.RefreshOutcome) error {
	return s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		err := s.Ledger.FinishRefreshItemTx(ctx, tx.Tx, in.TaskID, in.BookID, outcome)
		if errors.Is(err, postgres.ErrNotFound) {
			return ErrItemNotPending
		}
		return err
	})
}

// refreshCoverFillable reports whether a refresh of the given mode may replace
// the book's cover with a provider cover: never a locked, MANUAL or EMBEDDED
// one (A83); FILL_GAPS only an empty or GENERATED one (A27); OVERWRITE also an
// unlocked provider-sourced one.
func refreshCoverFillable(st metadata.State, mode metadata.Mode) bool {
	if mode == metadata.ModeOverwrite {
		return coverReplaceable(st)
	}
	if st.Locked[metadata.GroupCover] {
		return false
	}
	return st.Current[metadata.GroupCover].IsEmpty() || st.Sources[metadata.GroupCover].Kind == metadata.KindGenerated
}

// applyRefreshCover installs the first eligible candidate's provider cover as
// PROVIDER:<id> (lock untouched, A28) through the same adapter path and guards
// as a proposal apply (A83). A failure is logged and never fails the item.
func (s *Service) applyRefreshCover(ctx context.Context, in ItemInput, snap itemSnapshot, eligible []Candidate) bool {
	if s.Covers == nil || s.Providers == nil || !refreshCoverFillable(snap.state, in.Run.Mode) {
		return false
	}
	for _, c := range eligible {
		if c.CoverURL == "" {
			continue
		}
		data, err := s.providerCoverImage(ctx, c.Provider, c.ExternalID)
		if err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "refresh: provider cover not applied", "book_id", in.BookID, "provider", c.Provider, "err", err)
			}
			continue
		}
		mode := in.Run.Mode
		_, err = s.setCoverIf(ctx, CoverTarget{BookID: in.BookID, LibraryID: snap.libraryID},
			metadata.Provider(c.Provider), lockKeep, data, func(st metadata.State) bool {
				return refreshCoverFillable(st, mode)
			})
		if err != nil {
			if !errors.Is(err, errCoverGuard) && ctx.Err() == nil {
				slog.WarnContext(ctx, "refresh: installing the provider cover failed", "book_id", in.BookID, "err", err)
			}
			return false
		}
		return true
	}
	return false
}

// generateMissingCover installs the GENERATED, unlocked placeholder when the
// run asks for it and the book has no cover and no cover lock. The guard runs
// under the row lock, so a cover that appeared meanwhile is never replaced.
func (s *Service) generateMissingCover(ctx context.Context, in ItemInput, snap itemSnapshot) bool {
	if !in.Run.GenerateMissingCovers || s.Covers == nil ||
		snap.state.Locked[metadata.GroupCover] || !snap.state.Current[metadata.GroupCover].IsEmpty() {
		return false
	}
	_, err := s.setCoverIf(ctx, CoverTarget{BookID: in.BookID, LibraryID: snap.libraryID},
		metadata.Generated, lockKeep, nil, func(st metadata.State) bool {
			return !st.Locked[metadata.GroupCover] && st.Current[metadata.GroupCover].IsEmpty()
		})
	if err != nil {
		if !errors.Is(err, errCoverGuard) && ctx.Err() == nil {
			slog.WarnContext(ctx, "refresh: generating the missing cover failed", "book_id", in.BookID, "err", err)
		}
		return false
	}
	return true
}

// withGeneratedCover folds a generated cover into the result: a book whose
// only change was the cover counts as APPLIED.
func (s *Service) withGeneratedCover(res ItemResult, generated bool) ItemResult {
	if !generated {
		return res
	}
	if res.Outcome == domain.RefreshUnchanged {
		res.Outcome = domain.RefreshApplied
	}
	if res.Outcome == domain.RefreshApplied {
		res.Applied = append(slices.Clone(res.Applied), metadata.GroupCover)
	}
	return res
}

// bestPerProvider keeps each provider's best candidate; the input is ranked
// (score desc, then provider priority), so the first per provider wins and the
// output stays ranked.
func bestPerProvider(cands []Candidate) []Candidate {
	seen := map[string]bool{}
	var out []Candidate
	for _, c := range cands {
		if seen[c.Provider] {
			continue
		}
		seen[c.Provider] = true
		c.Values = cleanValues(c.Values)
		out = append(out, c)
	}
	return out
}

// cleanValues runs every provider value through the group validators (the same
// trim, canonical form and length caps as a manual edit). An invalid or empty
// value is dropped: a provider can neither fail an item nor blank a field.
func cleanValues(in metadata.Values) metadata.Values {
	out := metadata.Values{}
	for _, g := range metadata.Groups() {
		v, ok := in[g]
		if g == metadata.GroupCover || !ok || v.IsEmpty() {
			continue
		}
		f, known := metadata.Lookup(g)
		if !known {
			continue
		}
		nv, err := f.Validate(v)
		if err != nil || nv.IsEmpty() {
			continue
		}
		out[g] = nv
	}
	return out
}

// unavailableOnly reports whether at least one provider failed and none
// answered (OK or NO_RESULTS).
func unavailableOnly(ps []ProviderStatus) bool {
	failed := false
	for _, p := range ps {
		switch p.Status {
		case StatusOK, StatusNoResults:
			return false
		case StatusUnavailable:
			failed = true
		}
	}
	return failed
}

func registryOrder(reg *provider.Registry) []string {
	if reg == nil {
		return nil
	}
	return reg.IDs()
}

// assignFields picks, per group, the value of the first eligible provider in
// that group's priority order that has one. The result maps provider id to the
// values it contributes.
func assignFields(eligible []Candidate, prio map[metadata.Group][]string, regOrder []string) map[string]metadata.Values {
	byID := map[string]Candidate{}
	for _, c := range eligible {
		byID[c.Provider] = c
	}
	out := map[string]metadata.Values{}
	for _, g := range metadata.Groups() {
		order := slices.Clone(prio[g])
		for _, id := range regOrder {
			if !slices.Contains(order, id) {
				order = append(order, id)
			}
		}
		for _, c := range eligible { // providers the registry does not list
			if !slices.Contains(order, c.Provider) {
				order = append(order, c.Provider)
			}
		}
		for _, id := range order {
			c, ok := byID[id]
			if !ok {
				continue
			}
			if v, has := c.Values[g]; has {
				if out[id] == nil {
					out[id] = metadata.Values{}
				}
				out[id][g] = v
				break
			}
		}
	}
	return out
}

// mergeAssigned runs the merge table once per contributing provider (the
// provenance differs per provider) and combines the patches; groups are
// disjoint by construction. contributors are the candidates that supplied at
// least one value, in rank order.
func mergeAssigned(st metadata.State, assigned map[string]metadata.Values, eligible []Candidate, mode metadata.Mode) (metadata.Patch, []Candidate) {
	patch := metadata.Patch{}
	var contributors []Candidate
	for _, c := range eligible {
		vals, ok := assigned[c.Provider]
		if !ok {
			continue
		}
		contributors = append(contributors, c)
		p, _ := metadata.Merge(st, vals, mode, metadata.Provider(c.Provider))
		for g, ch := range p {
			// A refresh reports changed values only: the provenance-only claim
			// Merge makes on an equal EMBEDDED value is not a change here.
			if ch.Value.Equal(st.Current[g]) {
				continue
			}
			patch[g] = ch
		}
	}
	return patch, contributors
}

// patchGroups lists the groups of a patch in wire order.
func patchGroups(p metadata.Patch) []metadata.Group {
	var out []metadata.Group
	for _, g := range metadata.Groups() {
		if _, ok := p[g]; ok {
			out = append(out, g)
		}
	}
	return out
}

// safeCoverURL keeps a provider cover URL only when it is a plain https URL of
// sane length; it is a hint for the review UI and is never fetched by refresh.
func safeCoverURL(raw string) *string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxCoverURLLen {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil
	}
	return &raw
}
