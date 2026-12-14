package handler

import (
	"context"
	"net/http"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

// ProviderRegistry yields a registry built from the current settings
// snapshot. *provider.Manager satisfies it.
type ProviderRegistry interface {
	Registry(ctx context.Context) (*provider.Registry, error)
}

// Providers serves metadata provider status (FR-035,
// contracts/settings-providers.md). Administrators only, chain 8.
//
// Every request builds a fresh registry from the stored settings, so a PUT of
// the metadata block shows on the next call; the breaker, stats and token
// bucket live on the manager and survive the rebuild. Nothing here reads or
// returns the API key.
type Providers struct {
	Registry ProviderRegistry
}

// Status is GET /api/v1/metadata/providers (optional ?id=<provider>). An
// unknown id is 404 PROVIDER_NOT_FOUND. HALF_OPEN is reported as OPEN: the
// circuit has not yet proven healthy again.
func (h *Providers) Status(w http.ResponseWriter, r *http.Request) {
	reg, err := h.Registry.Registry(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	q := r.URL.Query()
	want, filtered := q.Get("id"), q.Has("id")
	if filtered && !reg.Known(want) {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrProviderNotFound, "No such provider"))
		return
	}
	out := dto.ProviderStatusList{Providers: []dto.ProviderStatus{}}
	for _, s := range reg.Status() {
		if filtered && s.ID != want {
			continue
		}
		circuit := "CLOSED"
		if s.Circuit != provider.Closed {
			circuit = "OPEN"
		}
		ps := dto.ProviderStatus{
			ID: s.ID, Enabled: s.Enabled, Circuit: circuit,
			Requests24h: s.Requests24h, Failures24h: s.Failures24h,
		}
		if !s.LastSuccessAt.IsZero() {
			t := dto.NewTime(s.LastSuccessAt)
			ps.LastSuccessAt = &t
		}
		if !s.LastErrorAt.IsZero() {
			t := dto.NewTime(s.LastErrorAt)
			ps.LastErrorAt = &t
		}
		if s.LastError != "" {
			e := s.LastError
			ps.LastError = &e
		}
		out.Providers = append(out.Providers, ps)
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
}
