package handler

import (
	"errors"
	"net/http"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// AuditLogs serves the admin audit trail: the paged read API and the
// chain-verification trigger.
type AuditLogs struct {
	Store auditlog.Store
	Jobs  Submitter
}

// auditSortFields is the wire whitelist; audit.Store.List enforces the same
// set, this copy exists so an unknown field is rejected before any query.
var auditSortFields = map[string]bool{"occurredAt": true, "action": true, "actor": true}

// List is GET /api/v1/audit-logs.
func (h *AuditLogs) List(w http.ResponseWriter, r *http.Request) {
	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	sort, dir := "occurredAt", "desc"
	switch len(page.Sort) {
	case 0:
		page.Sort = []httpx.SortOrder{{Field: sort, Descending: true}}
	case 1:
		o := page.Sort[0]
		if !auditSortFields[o.Field] {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrInvalidSortField,
				"unknown sort field \""+o.Field+"\""))
			return
		}
		sort = o.Field
		dir = "asc"
		if o.Descending {
			dir = "desc"
		}
	default:
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed,
			"only one sort field is supported"))
		return
	}

	q := r.URL.Query()
	f := auditlog.Filter{Actions: q["action"], Actor: q.Get("actor")}
	if f.From, err = parseAuditTime(q.Get("from"), "from"); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if f.To, err = parseAuditTime(q.Get("to"), "to"); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	entries, total, err := h.Store.List(r.Context(), f, auditlog.Page{
		Limit: int(page.Limit()), Offset: int(page.Offset()), Sort: sort, Direction: dir,
	})
	if err != nil {
		if errors.Is(err, auditlog.ErrInvalidSort) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrInvalidSortField, "invalid sort"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}

	out := make([]dto.AuditLog, 0, len(entries))
	for _, e := range entries {
		details := e.Details
		if details == nil {
			details = map[string]any{}
		}
		out = append(out, dto.AuditLog{
			ID: e.ID, OccurredAt: dto.NewTime(e.OccurredAt), Action: e.Action,
			Actor: e.Actor, RemoteAddress: e.RemoteAddr, Details: details,
		})
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// Verify is POST /api/v1/audit-logs/verify: it queues an AUDIT_VERIFY task and
// answers 202 with the task resource.
func (h *AuditLogs) Verify(w http.ResponseWriter, r *http.Request) {
	t, err := h.Jobs.Submit(r.Context(), domain.TaskTypeAuditVerify, nil,
		jobs.AuditVerifyArgs{V: jobs.AuditVerifyArgsVersion})
	if err != nil {
		if errors.Is(err, postgres.ErrConflict) || errors.Is(err, jobs.ErrAlreadyRunning) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrAuditVerifyAlreadyRunning,
				"An audit verification is already running"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}

	audit(r, auditlog.ActionAuditVerifyStart, "taskId", t.ID)
	httpx.WriteJSON(w, r, http.StatusAccepted, taskToDTO(t))
}

// parseAuditTime reads an optional RFC 3339 query bound.
func parseAuditTime(raw, name string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, httpx.NewError(httpx.ErrValidationFailed,
			name+" must be an RFC 3339 timestamp")
	}
	return t.UTC(), nil
}
