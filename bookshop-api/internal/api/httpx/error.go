package httpx

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Code is an ApiError code. The Java app defines 73 of them; the set below is
// the thin-MVP subset (api-structure.md §5).
//
// RECONCILE WITH THE JAVA `ApiError` ENUM BEFORE FREEZING. These names were
// reconstructed from reverse-engineering.md, not captured from the source, so
// a client written against the Java app may expect different strings.
type Code string

const (
	ErrValidationFailed    Code = "VALIDATION_FAILED"
	ErrInvalidSortField    Code = "INVALID_SORT_FIELD"
	ErrUnauthorized        Code = "UNAUTHORIZED"
	ErrTokenExpired        Code = "TOKEN_EXPIRED"
	ErrRefreshTokenInvalid Code = "REFRESH_TOKEN_INVALID"
	ErrForbidden           Code = "FORBIDDEN"
	ErrLibraryAccessDenied Code = "LIBRARY_ACCESS_DENIED"
	ErrEndpointNotFound    Code = "ENDPOINT_NOT_FOUND"
	ErrBookNotFound        Code = "BOOK_NOT_FOUND"
	ErrLibraryNotFound     Code = "LIBRARY_NOT_FOUND"
	ErrUserNotFound        Code = "USER_NOT_FOUND"
	ErrTaskNotFound        Code = "TASK_NOT_FOUND"
	ErrAuthorNotFound      Code = "AUTHOR_NOT_FOUND"
	ErrSeriesNotFound      Code = "SERIES_NOT_FOUND"
	ErrFileNotFound        Code = "FILE_NOT_FOUND"
	ErrUsernameTaken       Code = "USERNAME_TAKEN"
	ErrLibraryNameTaken    Code = "LIBRARY_NAME_TAKEN"
	// ErrLibraryPathNotAccessible is the unmounted-NAS guard: a scan that finds
	// zero files where books already exist aborts with this rather than
	// mass-deleting. reverse-engineering.md §6.1, §19.
	ErrLibraryPathNotAccessible  Code = "LIBRARY_PATH_NOT_ACCESSIBLE"
	ErrScanAlreadyRunning        Code = "SCAN_ALREADY_RUNNING"
	ErrAuditVerifyAlreadyRunning Code = "AUDIT_VERIFY_ALREADY_RUNNING"
	ErrSetupAlreadyCompleted     Code = "SETUP_ALREADY_COMPLETED"
	ErrPathOutsideRoot           Code = "PATH_OUTSIDE_ROOT"
	ErrStorageReadOnly           Code = "STORAGE_READ_ONLY"
	ErrRateLimited               Code = "RATE_LIMITED"
	ErrInternal                  Code = "INTERNAL_ERROR"

	// M2 Metadata (DEC-085).
	ErrMetadataRefreshAlreadyRunning Code = "METADATA_REFRESH_ALREADY_RUNNING"
	ErrProposalNotFound              Code = "PROPOSAL_NOT_FOUND"
	ErrProviderNotFound              Code = "PROVIDER_NOT_FOUND"
	ErrCoverInvalidImage             Code = "COVER_INVALID_IMAGE"
	ErrCoverFetchFailed              Code = "COVER_FETCH_FAILED"
	ErrCoverURLForbidden             Code = "COVER_URL_FORBIDDEN"
	ErrBulkLimitExceeded             Code = "BULK_LIMIT_EXCEEDED"

	// Zip archive support.
	ErrArchiveEntryNotDeletable Code = "ARCHIVE_ENTRY_NOT_DELETABLE"
	ErrServiceUnavailable       Code = "SERVICE_UNAVAILABLE"

	// Duplicate review (FR-034).
	ErrDuplicateKeeperInvalid Code = "DUPLICATE_KEEPER_INVALID"
	ErrDuplicateStateConflict Code = "DUPLICATE_STATE_CONFLICT"
)

// status maps each code to its HTTP status. Adding a code without adding it
// here is a bug: the fallback is 500, which would mask a client error.
var status = map[Code]int{
	ErrValidationFailed:          http.StatusBadRequest,
	ErrInvalidSortField:          http.StatusBadRequest,
	ErrUnauthorized:              http.StatusUnauthorized,
	ErrTokenExpired:              http.StatusUnauthorized,
	ErrRefreshTokenInvalid:       http.StatusUnauthorized,
	ErrForbidden:                 http.StatusForbidden,
	ErrLibraryAccessDenied:       http.StatusForbidden,
	ErrEndpointNotFound:          http.StatusNotFound,
	ErrBookNotFound:              http.StatusNotFound,
	ErrLibraryNotFound:           http.StatusNotFound,
	ErrUserNotFound:              http.StatusNotFound,
	ErrTaskNotFound:              http.StatusNotFound,
	ErrAuthorNotFound:            http.StatusNotFound,
	ErrSeriesNotFound:            http.StatusNotFound,
	ErrFileNotFound:              http.StatusNotFound,
	ErrUsernameTaken:             http.StatusConflict,
	ErrLibraryNameTaken:          http.StatusConflict,
	ErrLibraryPathNotAccessible:  http.StatusConflict,
	ErrScanAlreadyRunning:        http.StatusConflict,
	ErrAuditVerifyAlreadyRunning: http.StatusConflict,
	ErrSetupAlreadyCompleted:     http.StatusConflict,
	ErrPathOutsideRoot:           http.StatusUnprocessableEntity,
	ErrStorageReadOnly:           http.StatusUnprocessableEntity,
	ErrRateLimited:               http.StatusTooManyRequests,
	ErrInternal:                  http.StatusInternalServerError,

	ErrMetadataRefreshAlreadyRunning: http.StatusConflict,
	ErrProposalNotFound:              http.StatusNotFound,
	ErrProviderNotFound:              http.StatusNotFound,
	ErrCoverInvalidImage:             http.StatusUnprocessableEntity,
	ErrCoverFetchFailed:              http.StatusBadGateway,
	ErrCoverURLForbidden:             http.StatusUnprocessableEntity,
	ErrBulkLimitExceeded:             http.StatusBadRequest,

	ErrArchiveEntryNotDeletable: http.StatusConflict,

	ErrDuplicateKeeperInvalid: http.StatusUnprocessableEntity,
	ErrDuplicateStateConflict: http.StatusConflict,
	ErrServiceUnavailable:     http.StatusServiceUnavailable,
}

// Status returns the HTTP status for a code.
func (c Code) Status() int {
	if s, ok := status[c]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// ErrorBody is the serialized error response.
//
// FROZEN BY C5 — api-structure.md §5. `details` is always present as a key,
// null when there is nothing to say, so no omitempty.
type ErrorBody struct {
	Code      Code      `json:"code"`
	Message   string    `json:"message"`
	Status    int       `json:"status"`
	Timestamp time.Time `json:"timestamp"`
	Path      string    `json:"path"`
	Details   any       `json:"details"`
}

// Error is an application error carrying an ApiError code.
type Error struct {
	Code    Code
	Message string
	Details any
	cause   error
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }
func (e *Error) Unwrap() error { return e.cause }

// NewError builds an Error with no underlying cause.
func NewError(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// WrapError builds an Error that preserves an underlying cause for logging.
// The cause is never serialized to the client.
func WrapError(code Code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

// WithDetails attaches a details payload, typically per-field validation
// messages.
func (e *Error) WithDetails(details any) *Error {
	e.Details = details
	return e
}

// WriteError renders err as the frozen error body.
//
// An error that is not an *Error is treated as an internal error: its message
// is logged but never sent to the client, so an accidental fmt.Errorf carrying
// a file path or a SQL fragment cannot leak.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var appErr *Error
	if !errors.As(err, &appErr) {
		appErr = WrapError(ErrInternal, "Internal server error", err)
	}

	code := appErr.Code
	body := ErrorBody{
		Code:      code,
		Message:   appErr.Message,
		Status:    code.Status(),
		Timestamp: time.Now().UTC(),
		Path:      r.URL.Path,
		Details:   appErr.Details,
	}

	if body.Status >= http.StatusInternalServerError {
		slog.ErrorContext(r.Context(), "request failed",
			"code", code, "path", r.URL.Path, "method", r.Method, "error", err)
	} else {
		slog.DebugContext(r.Context(), "request rejected",
			"code", code, "path", r.URL.Path, "method", r.Method)
	}

	WriteJSON(w, r, body.Status, body)
}

// WriteJSON renders v as JSON with the given status.
func WriteJSON(w http.ResponseWriter, r *http.Request, statusCode int, v any) {
	buf, err := json.Marshal(v)
	if err != nil {
		slog.ErrorContext(r.Context(), "response marshal failed", "path", r.URL.Path, "error", err)
		http.Error(w, `{"code":"INTERNAL_ERROR"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	w.WriteHeader(statusCode)
	if _, err := w.Write(buf); err != nil {
		slog.DebugContext(r.Context(), "response write failed", "path", r.URL.Path, "error", err)
	}
}

// WriteNoContent renders a 204 with no body.
//
// User creation returns 204 rather than 201 (reverse-engineering.md §15.1
// point 6). A client expecting a body would break on a 201, so this is not a
// detail to "improve".
func WriteNoContent(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }

// DecodeJSON reads a JSON request body into v, rejecting unknown fields.
func DecodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return WrapError(ErrValidationFailed, "Malformed request body", err)
	}
	return nil
}
