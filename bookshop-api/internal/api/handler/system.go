package handler

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// UserCounter reports how many accounts exist, which is how first-run setup
// decides whether it has completed.
type UserCounter interface {
	Count(ctx context.Context) (int64, error)
}

// SettingsService reads and writes the application settings.
type SettingsService interface {
	Get(ctx context.Context) (domain.Settings, error)
	Update(ctx context.Context, s domain.Settings) error
}

// Runtime is the environment the process was started with. It is reported to
// administrators and never written through the API.
type Runtime struct {
	Version         string
	ReadOnlyStorage bool
	LibraryRoot     string
	ImportRoot      string
}

// System serves the healthcheck and the settings resource.
type System struct {
	Users    UserCounter
	Settings SettingsService
	Runtime  Runtime
}

// maxAppNameLength bounds the one free-text setting. The value is rendered
// into a page title, so an unbounded string is a layout defect waiting to be
// filed rather than a security problem — but it is still not a text field.
const maxAppNameLength = 64

// Health is GET /api/v1/healthcheck. Public, and wired into the compose
// healthcheck.
func (h *System) Health(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, r, http.StatusOK, dto.HealthResponse{Status: "UP"})
}

// PublicSettings is GET /api/v1/settings/public: what the sign-in screen needs
// before authenticating.
//
// Everything here is deliberately safe to hand an anonymous caller. The app
// name is administrator-set; setup completion and the auth method list are
// facts the sign-in screen cannot render without, and neither tells an
// attacker anything the login form does not already reveal. No other setting
// is served on this route — the public subset is the allowlist in
// domain.PublicKeys, not "whatever AppSettings happens to carry".
func (h *System) PublicSettings(w http.ResponseWriter, r *http.Request) {
	n, err := h.Users.Count(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	settings, err := h.Settings.Get(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	httpx.WriteJSON(w, r, http.StatusOK, dto.PublicSettings{
		AppName:        settings.AppName,
		SetupCompleted: n > 0,
		AuthMethods:    []string{"LOCAL"},
		Version:        h.Runtime.Version,
	})
}

// Get is GET /api/v1/settings. Administrator only.
func (h *System) Get(w http.ResponseWriter, r *http.Request) {
	settings, err := h.Settings.Get(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, h.toDTO(settings))
}

// Update is PUT /api/v1/settings. Administrator only.
//
// A partial update: absent fields keep their stored value, so a client may
// send one key without reading the rest first, and two administrators editing
// different fields do not clobber each other. The merge happens against a
// fresh read rather than against the request, so an omitted field cannot be
// zeroed by a struct's default.
func (h *System) Update(w http.ResponseWriter, r *http.Request) {
	var req dto.UpdateSettingsRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	current, err := h.Settings.Get(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	merged, err := applySettings(current, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	if err := h.Settings.Update(r.Context(), merged); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	audit(r, auditlog.ActionSettingsUpdate, "changed", strings.Join(changedSettings(current, merged), ","))

	httpx.WriteJSON(w, r, http.StatusOK, h.toDTO(merged))
}

// changedSettings names the setting keys whose value differs between before
// and after. Names only: values stay out of the audit row.
func changedSettings(before, after domain.Settings) []string {
	var keys []string
	add := func(changed bool, key string) {
		if changed {
			keys = append(keys, key)
		}
	}
	add(before.AppName != after.AppName, "appName")
	add(before.DefaultPageSize != after.DefaultPageSize, "defaultPageSize")
	add(before.Jobs.DeletedBooksCleanup.Enabled != after.Jobs.DeletedBooksCleanup.Enabled, "jobs.deletedBooksCleanup.enabled")
	add(before.Jobs.DeletedBooksCleanup.RetentionDays != after.Jobs.DeletedBooksCleanup.RetentionDays, "jobs.deletedBooksCleanup.retentionDays")
	add(before.Jobs.LibraryRescan.Enabled != after.Jobs.LibraryRescan.Enabled, "jobs.libraryRescan.enabled")
	add(before.Jobs.LibraryRescan.IntervalHours != after.Jobs.LibraryRescan.IntervalHours, "jobs.libraryRescan.intervalHours")
	add(before.Audit.RetentionDays != after.Audit.RetentionDays, "audit.retentionDays")
	return append(keys, changedMetadataSettings(before.Metadata, after.Metadata)...)
}

// applySettings merges a partial request onto the stored snapshot, rejecting
// values a list endpoint or a page title could not survive.
func applySettings(current domain.Settings, req dto.UpdateSettingsRequest) (domain.Settings, error) {
	var details []string

	if req.AppName != nil {
		name := strings.TrimSpace(*req.AppName)
		switch {
		case name == "":
			details = append(details, "appName must not be empty")
		case len(name) > maxAppNameLength:
			details = append(details, fmt.Sprintf("appName must be at most %d characters", maxAppNameLength))
		default:
			current.AppName = name
		}
	}

	if req.DefaultPageSize != nil {
		size := *req.DefaultPageSize
		if size < 1 || size > httpx.MaxPageSize {
			details = append(details, fmt.Sprintf("defaultPageSize must be between 1 and %d", httpx.MaxPageSize))
		} else {
			current.DefaultPageSize = size
		}
	}

	details = append(details, applyJobSettings(&current, req)...)
	details = append(details, applyMetadataSettings(&current.Metadata, req.Metadata)...)

	if len(details) > 0 {
		return current, httpx.NewError(httpx.ErrValidationFailed, "Invalid settings").WithDetails(details)
	}
	return current, nil
}

// applyJobSettings merges the jobs.* and audit.* keys onto current and returns
// one message per out-of-range value (A23).
func applyJobSettings(current *domain.Settings, req dto.UpdateSettingsRequest) []string {
	var details []string

	atLeast := func(name string, v, min int32, dst *int32) {
		if v < min {
			details = append(details, fmt.Sprintf("%s must be at least %d", name, min))
			return
		}
		*dst = v
	}

	if j := req.Jobs; j != nil {
		if c := j.DeletedBooksCleanup; c != nil {
			if c.Enabled != nil {
				current.Jobs.DeletedBooksCleanup.Enabled = *c.Enabled
			}
			if c.RetentionDays != nil {
				atLeast("jobs.deletedBooksCleanup.retentionDays", *c.RetentionDays,
					domain.MinDeletedBooksRetentionDays, &current.Jobs.DeletedBooksCleanup.RetentionDays)
			}
		}
		if r := j.LibraryRescan; r != nil {
			if r.Enabled != nil {
				current.Jobs.LibraryRescan.Enabled = *r.Enabled
			}
			if r.IntervalHours != nil {
				atLeast("jobs.libraryRescan.intervalHours", *r.IntervalHours,
					domain.MinLibraryRescanIntervalHrs, &current.Jobs.LibraryRescan.IntervalHours)
			}
		}
	}
	if a := req.Audit; a != nil && a.RetentionDays != nil {
		atLeast("audit.retentionDays", *a.RetentionDays,
			domain.MinAuditRetentionDays, &current.Audit.RetentionDays)
	}
	return details
}

func (h *System) toDTO(s domain.Settings) dto.AppSettings {
	return dto.AppSettings{
		AppName:         s.AppName,
		DefaultPageSize: s.DefaultPageSize,
		Jobs: dto.JobsSettings{
			DeletedBooksCleanup: dto.DeletedBooksCleanupSettings{
				Enabled:       s.Jobs.DeletedBooksCleanup.Enabled,
				RetentionDays: s.Jobs.DeletedBooksCleanup.RetentionDays,
			},
			LibraryRescan: dto.LibraryRescanSettings{
				Enabled:       s.Jobs.LibraryRescan.Enabled,
				IntervalHours: s.Jobs.LibraryRescan.IntervalHours,
			},
		},
		Audit: dto.AuditSettings{RetentionDays: s.Audit.RetentionDays},

		Metadata: metadataToDTO(s.Metadata),
		Runtime: dto.AppRuntime{
			Version:         h.Runtime.Version,
			ReadOnlyStorage: h.Runtime.ReadOnlyStorage,
			LibraryRoot:     h.Runtime.LibraryRoot,
			ImportRoot:      h.Runtime.ImportRoot,
		},
	}
}
