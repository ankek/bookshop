package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/bookshop-app/bookshop/internal/api/httpx"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Submitter starts background work. It is satisfied by jobs.Service.
type Submitter interface {
	Submit(ctx context.Context, t domain.TaskType, libraryID *int64, args jobs.Args) (*domain.Task, error)
}

// Scan wires the scan endpoint to the job service. The scan itself runs in the
// jobs package's LibraryScanWorker.
type Scan struct {
	Libraries LibraryRepo
	Jobs      Submitter
}

// Start is POST /api/v1/libraries/{id}/scan.
//
// Responds 202 with the task resource. Progress is polled at
// GET /api/v1/tasks/{id} in the thin MVP (api-structure.md §7.3).
func (h *Scan) Start(w http.ResponseWriter, r *http.Request) {
	lib, err := loadLibrary(r, h.Libraries)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	libID := lib.ID
	t, err := h.Jobs.Submit(r.Context(), domain.TaskTypeLibraryScan, &libID,
		jobs.ScanArgs{V: jobs.ScanArgsVersion, LibraryID: libID})
	if err != nil {
		if errors.Is(err, postgres.ErrConflict) || errors.Is(err, jobs.ErrAlreadyRunning) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrScanAlreadyRunning,
				"A scan is already running"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}

	audit(r, auditlog.ActionLibraryScanStart, "libraryId", lib.ID, "taskId", t.ID)
	httpx.WriteJSON(w, r, http.StatusAccepted, taskToDTO(t))
}
