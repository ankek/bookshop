package handler

import (
	"net/http"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// SetReadStatus is PUT /api/v1/books/{id}/read-status.
//
// Visibility is the only requirement: load applies the caller's library
// scoping, so a book outside their libraries is 404. The write touches only
// the database, so it is allowed under READ_ONLY_STORAGE (A22). The user id
// comes from the auth context, never the request.
func (h *Book) SetReadStatus(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	book, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req dto.SetReadStatusRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	status := postgres.ReadStatus(req.Status)
	if !status.Valid() {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed,
			"status must be one of UNREAD, READING, READ"))
		return
	}

	if err := h.ReadStatus.SetStatus(r.Context(), user.ID, book.ID, status); err != nil {
		httpx.WriteError(w, r, bookError(err))
		return
	}

	httpx.WriteJSON(w, r, http.StatusOK, dto.ReadStatus{
		BookID:    book.ID,
		Status:    string(status),
		UpdatedAt: dto.NewTime(time.Now()),
	})
}
