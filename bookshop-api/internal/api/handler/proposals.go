package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Proposals serves the metadata review queue (contracts/refresh-proposals.md).
// CAN_BULK_METADATA_REFRESH, chain 8. Visibility and expiry are enforced by
// the service: an invisible, unknown or expired proposal is 404.
//
// A Proposals needs its Service wired.
type Proposals struct {
	Service *enrich.Service
}

// proposalSortFields is the wire whitelist of the list route.
var proposalSortFields = map[string]bool{
	postgres.ProposalSortScore: true, postgres.ProposalSortCreated: true, postgres.ProposalSortTitle: true,
}

// List is GET /api/v1/metadata/proposals.
func (h *Proposals) List(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	sortField, desc := postgres.ProposalSortScore, true
	switch len(page.Sort) {
	case 0:
		page.Sort = []httpx.SortOrder{{Field: sortField, Descending: true}}
	case 1:
		o := page.Sort[0]
		if !proposalSortFields[o.Field] {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrInvalidSortField, "unknown sort field \""+o.Field+"\""))
			return
		}
		sortField, desc = o.Field, o.Descending
	default:
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "only one sort field is supported"))
		return
	}

	q := r.URL.Query()
	in := enrich.ProposalListInput{
		User: user, Sort: sortField, Desc: desc, Limit: int(page.Limit()), Offset: int(page.Offset()),
	}
	if in.LibraryID, err = optInt64Query(q.Get("libraryId"), "libraryId"); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v := q.Get("taskId"); v != "" {
		in.TaskID = &v
	}
	if in.MinScore, err = optScoreQuery(q.Get("minScore"), "minScore"); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if in.MaxScore, err = optScoreQuery(q.Get("maxScore"), "maxScore"); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	rows, total, err := h.Service.ListProposals(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := make([]dto.Proposal, 0, len(rows))
	for _, row := range rows {
		out = append(out, proposalDTO(row))
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// Get is GET /api/v1/metadata/proposals/{id}.
func (h *Proposals) Get(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		httpx.WriteError(w, r, proposalError(enrich.ErrProposalNotFound))
		return
	}
	row, err := h.Service.GetProposal(r.Context(), user, id)
	if err != nil {
		httpx.WriteError(w, r, proposalError(err))
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, proposalDTO(*row))
}

// Apply is POST /api/v1/metadata/proposals/apply. The audit row carries counts
// and field names only, never values.
func (h *Proposals) Apply(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	var req dto.ApplyProposalsRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in := enrich.ApplyProposalsInput{User: user, All: req.All, LibraryID: req.LibraryID, ExpiredIsNotFound: true}
	if req.MinScore != nil {
		in.MinScore = *req.MinScore
	}
	var details []string
	for i, it := range req.Items {
		item := enrich.ProposalApplyItem{ID: it.ID}
		for _, f := range it.Fields {
			g, ok := metadata.ParseGroup(f)
			if !ok {
				details = append(details, "items["+strconv.Itoa(i)+"].fields: unknown field "+f)
				continue
			}
			item.Fields = append(item.Fields, g)
		}
		in.Items = append(in.Items, item)
	}
	if len(details) > 0 {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Invalid apply request").WithDetails(details))
		return
	}

	res, err := h.Service.ApplyProposals(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, proposalError(err))
		return
	}

	out := dto.ApplyProposalsResponse{Results: make([]dto.ApplyProposalResult, 0, len(res.Results)), Remaining: res.Remaining}
	fields := map[string]bool{}
	var appliedFields, skippedFields, appliedProposals int
	for _, pr := range res.Results {
		item := dto.ApplyProposalResult{
			ID: pr.ID, BookID: pr.BookID,
			Applied: make([]string, 0, len(pr.Applied)), Skipped: make([]dto.SkippedField, 0, len(pr.Skipped)),
		}
		for _, g := range pr.Applied {
			item.Applied = append(item.Applied, string(g))
			fields[string(g)] = true
		}
		for _, s := range pr.Skipped {
			item.Skipped = append(item.Skipped, dto.SkippedField{Field: string(s.Field), Reason: s.Reason})
		}
		appliedFields += len(pr.Applied)
		skippedFields += len(pr.Skipped)
		if len(pr.Applied) > 0 {
			appliedProposals++
		}
		out.Results = append(out.Results, item)
	}
	names := make([]string, 0, len(fields))
	for f := range fields {
		names = append(names, f)
	}
	slices.Sort(names)
	mode := "items"
	if req.All {
		mode = "all"
	}
	audit(r, auditlog.ActionMetadataProposalsApply, "mode", mode, "proposals", len(res.Results),
		"appliedProposals", appliedProposals, "appliedFields", appliedFields, "skippedFields", skippedFields,
		"fields", names, "remaining", res.Remaining)
	httpx.WriteJSON(w, r, http.StatusOK, out)
}

// Reject is POST /api/v1/metadata/proposals/reject.
func (h *Proposals) Reject(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	var req dto.RejectProposalsRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	n, err := h.Service.RejectProposals(r.Context(), enrich.RejectProposalsInput{
		User: user, IDs: req.IDs, All: req.All, MaxScore: req.MaxScore, LibraryID: req.LibraryID,
	})
	if err != nil {
		httpx.WriteError(w, r, proposalError(err))
		return
	}
	mode := "ids"
	if req.All {
		mode = "all"
	}
	attrs := []any{"mode", mode, "rejected", n}
	if req.LibraryID != nil {
		attrs = append(attrs, "libraryId", *req.LibraryID)
	}
	if req.MaxScore != nil {
		attrs = append(attrs, "maxScore", *req.MaxScore)
	}
	audit(r, auditlog.ActionMetadataProposalsReject, attrs...)
	httpx.WriteJSON(w, r, http.StatusOK, dto.RejectProposalsResponse{Rejected: int(n)})
}

// decodeJSONBody strictly decodes one JSON object from the request body.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		msg := "Malformed request body"
		if errors.Is(err, io.EOF) {
			msg = "Request body is required"
		}
		return httpx.WrapError(httpx.ErrValidationFailed, msg, err)
	}
	if dec.More() {
		return httpx.NewError(httpx.ErrValidationFailed, "Malformed request body")
	}
	return nil
}

func optInt64Query(raw, name string) (*int64, error) {
	if raw == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return nil, httpx.NewError(httpx.ErrValidationFailed, name+" must be a positive integer")
	}
	return &n, nil
}

func optScoreQuery(raw, name string) (*int, error) {
	if raw == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > 100 {
		return nil, httpx.NewError(httpx.ErrValidationFailed, name+" must be an integer between 0 and 100")
	}
	return &n, nil
}

// proposalError maps a proposals service failure to its API error.
func proposalError(err error) error {
	var ve *enrich.ValidationError
	switch {
	case errors.Is(err, enrich.ErrProposalNotFound):
		return httpx.NewError(httpx.ErrProposalNotFound, "No such proposal")
	case errors.Is(err, enrich.ErrBulkLimitExceeded):
		return httpx.NewError(httpx.ErrBulkLimitExceeded, "At most 500 proposals can be applied per request")
	case errors.As(err, &ve):
		return httpx.NewError(httpx.ErrValidationFailed, "Invalid request").WithDetails(ve.Details)
	}
	return err
}

// proposalDTO renders a stored proposal. Values are the stored JSON; a series
// stored as its canonical string form is shown as the object it encodes.
func proposalDTO(row postgres.ProposalRow) dto.Proposal {
	fields := make([]dto.ProposalField, 0, len(row.Fields))
	for _, f := range row.Fields {
		pf := dto.ProposalField{
			Field:    f.Field,
			Current:  decodeProposalValue(f.Field, f.Current),
			Proposed: decodeProposalValue(f.Field, f.Proposed),
		}
		if f.CurrentSource != "" {
			s := f.CurrentSource
			pf.CurrentSource = &s
		}
		fields = append(fields, pf)
	}
	return dto.Proposal{
		ID: row.ID, BookID: row.BookID, Title: row.Title, TaskID: row.TaskID, Provider: row.Provider,
		ExternalID: row.ExternalID, MatchScore: int(row.MatchScore),
		CreatedAt: dto.NewTime(row.CreatedAt), ExpiresAt: dto.NewTime(row.ExpiresAt),
		Fields: fields, CoverURL: row.CoverURL,
	}
}

func decodeProposalValue(field string, raw json.RawMessage) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	if s, ok := v.(string); ok && field == string(metadata.GroupSeries) {
		var obj map[string]any
		if json.Unmarshal([]byte(s), &obj) == nil {
			return obj
		}
	}
	return v
}
