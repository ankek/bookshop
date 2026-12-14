package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// RefreshSummaries counts the ledger rows of a refresh task per outcome,
// limited to the books the user can see. *postgres.RefreshLedger satisfies it.
type RefreshSummaries interface {
	RefreshOutcomeCounts(ctx context.Context, taskID string, user *domain.User) (map[domain.RefreshOutcome]int, error)
}

var _ RefreshSummaries = (*postgres.RefreshLedger)(nil)

// refreshOutcomes are the eight summary keys, always all present.
var refreshOutcomes = []domain.RefreshOutcome{
	domain.RefreshPending, domain.RefreshApplied, domain.RefreshProposed, domain.RefreshUnchanged,
	domain.RefreshSkippedLocked, domain.RefreshNoMatch, domain.RefreshProviderUnavailable, domain.RefreshFailed,
}

// Enrich serves bulk metadata refresh runs and their summaries
// (contracts/refresh-proposals.md). CAN_BULK_METADATA_REFRESH, chain 8.
//
// Service, Tasks and Summaries must be wired.
type Enrich struct {
	// Service starts the run (StartRefresh).
	Service *enrich.Service
	// Tasks resolves the task resource of a run.
	Tasks TaskRepo
	// Summaries counts a run's outcomes.
	Summaries RefreshSummaries
	// Settings supplies the run defaults (autoApplyThreshold, fieldPriority)
	// from the metadata settings block (A73). Nil keeps the service defaults.
	Settings MetadataDefaults
}

// MetadataDefaults reads the metadata settings block. *settings.Service
// satisfies it.
type MetadataDefaults interface {
	Metadata(ctx context.Context) (domain.MetadataSettings, error)
}

// Refresh is POST /api/v1/metadata/refresh. The scope is filtered to the
// caller's visible books inside the service; the response is the existing task
// resource. The audit row carries the scope summary and options only, never
// values or the id list.
func (h *Enrich) Refresh(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	var req dto.MetadataRefreshRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		msg := "Malformed request body"
		if errors.Is(err, io.EOF) {
			msg = "Request body is required"
		}
		httpx.WriteError(w, r, httpx.WrapError(httpx.ErrValidationFailed, msg, err))
		return
	}
	if dec.More() {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Malformed request body"))
		return
	}

	in := enrich.StartRefreshInput{
		User:      user,
		BookIDs:   req.BookIDs,
		LibraryID: req.LibraryID,
		Mode:      metadata.Mode(req.Mode),
		Review:    req.Review,
	}
	if req.GenerateMissingCovers != nil {
		in.GenerateMissingCovers = *req.GenerateMissingCovers
	}
	// A38/A73: the run's options are snapshotted at start; settings supply the
	// defaults (threshold, provider order) and the request overrides per group.
	if h.Settings != nil {
		ms, err := h.Settings.Metadata(r.Context())
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		in.AutoApplyThreshold = int(ms.AutoApplyThreshold)
		for g, ids := range ms.FieldPriority {
			// cover has no per-run provider order and an empty list (tags) is
			// the registry order anyway; neither is seeded.
			if g == string(metadata.GroupCover) || len(ids) == 0 {
				continue
			}
			if in.FieldPriority == nil {
				in.FieldPriority = map[metadata.Group][]string{}
			}
			in.FieldPriority[metadata.Group(g)] = slices.Clone(ids)
		}
	}
	if len(req.FieldPriority) > 0 {
		if in.FieldPriority == nil {
			in.FieldPriority = make(map[metadata.Group][]string, len(req.FieldPriority))
		}
		for g, ids := range req.FieldPriority {
			in.FieldPriority[metadata.Group(g)] = ids
		}
	}

	res, err := h.Service.StartRefresh(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, refreshError(err))
		return
	}

	attrs := []any{"taskId", res.TaskID, "mode", string(res.Run.Mode), "review", res.Run.Review,
		"itemCount", res.ItemCount}
	if req.LibraryID != nil {
		attrs = append(attrs, "scope", "library", "libraryId", *req.LibraryID)
	} else {
		attrs = append(attrs, "scope", "books", "requestedBooks", len(req.BookIDs))
	}
	audit(r, auditlog.ActionMetadataRefreshStart, attrs...)

	task, err := h.Tasks.ByID(r.Context(), res.TaskID)
	if err != nil {
		httpx.WriteError(w, r, taskError(err))
		return
	}
	httpx.WriteJSON(w, r, http.StatusAccepted, taskToDTO(task))
}

// Summary is GET /api/v1/metadata/refresh/{taskId}/summary. An unknown task and
// a task that is not a refresh are the same 404; counts cover only the books
// the caller can see.
func (h *Enrich) Summary(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())
	id := chi.URLParam(r, "taskId")

	task, err := h.Tasks.ByID(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, taskError(err))
		return
	}
	if task.Type != domain.TaskTypeMetadataRefresh {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrTaskNotFound, "No such task"))
		return
	}
	counts, err := h.Summaries.RefreshOutcomeCounts(r.Context(), id, user)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out := dto.MetadataRefreshSummary{TaskID: id, Outcomes: make(map[string]int, len(refreshOutcomes))}
	for _, o := range refreshOutcomes {
		n := counts[o]
		out.Outcomes[string(o)] = n
		out.Total += n
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
}

// refreshError maps a StartRefresh failure to its API error.
func refreshError(err error) error {
	var ve *enrich.ValidationError
	switch {
	case errors.As(err, &ve):
		return httpx.NewError(httpx.ErrValidationFailed, "Invalid refresh request").WithDetails(ve.Details)
	case errors.Is(err, enrich.ErrRefreshAlreadyRunning):
		return httpx.NewError(httpx.ErrMetadataRefreshAlreadyRunning, "A metadata refresh is already running")
	case errors.Is(err, enrich.ErrLibraryNotFound):
		return httpx.NewError(httpx.ErrLibraryNotFound, "No such library")
	}
	return err
}
