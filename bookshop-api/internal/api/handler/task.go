package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// TaskRepo is the task history the handler reads.
type TaskRepo interface {
	ByID(ctx context.Context, id string) (*domain.Task, error)
	List(ctx context.Context, limit, offset int32) ([]*domain.Task, int64, error)
}

// Canceller stops a running job. It is satisfied by jobs.Service.
type Canceller interface {
	Cancel(ctx context.Context, taskID string) bool
}

// Task serves task history and cancellation.
//
// Progress is polled here in the thin MVP. The resource shape is deliberately
// identical to the payload the WebSocket transport will carry later, so adding
// push changes the delivery mechanism and not the contract
// (api-structure.md §11.2).
type Task struct {
	Tasks TaskRepo
	Jobs  Canceller
}

// List is GET /api/v1/tasks.
func (h *Task) List(w http.ResponseWriter, r *http.Request) {
	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	tasks, total, err := h.Tasks.List(r.Context(), page.Limit(), page.Offset())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out := make([]dto.Task, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, taskToDTO(t))
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// Get is GET /api/v1/tasks/{id} — the scan progress poll.
func (h *Task) Get(w http.ResponseWriter, r *http.Request) {
	task, err := h.Tasks.ByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, taskError(err))
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, taskToDTO(task))
}

// Cancel is DELETE /api/v1/tasks/{id}.
//
// Cancellation is cooperative: the job's context is closed and the job stops
// at its next checkpoint, leaving consistent state. The response is 204 as
// soon as the request is registered, not when the job actually stops — the
// client polls the task to see it reach CANCELLED.
func (h *Task) Cancel(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	task, err := h.Tasks.ByID(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, taskError(err))
		return
	}
	if task.Status.Terminal() {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed,
			"Task has already finished"))
		return
	}

	stopped := h.Jobs.Cancel(r.Context(), id)
	attrs := []any{"taskId", id, "taskType", string(task.Type), "stopped", stopped}
	if task.LibraryID != nil {
		attrs = append(attrs, "libraryId", *task.LibraryID)
	}
	audit(r, auditlog.ActionTaskCancel, attrs...)
	httpx.WriteNoContent(w)
}

func taskError(err error) error {
	if errors.Is(err, postgres.ErrNotFound) {
		return httpx.NewError(httpx.ErrTaskNotFound, "No such task")
	}
	return err
}
