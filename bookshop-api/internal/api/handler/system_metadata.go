package handler

import (
	"fmt"
	"slices"
	"strings"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// applyMetadataSettings merges the partial metadata block onto current and
// returns one message per violation (whole request rejected by the caller).
//
// Messages name fields and bounds, never values: nothing here may echo an API
// key, and a provider id is the only request text quoted (truncated).
func applyMetadataSettings(current *domain.MetadataSettings, req *dto.UpdateMetadataSettings) []string {
	if req == nil {
		return nil
	}
	var details []string
	next := current.Clone() // never mutate the cached snapshot

	seen := map[string]bool{}
	for i, up := range req.Providers {
		idx := slices.IndexFunc(next.Providers, func(p domain.MetadataProviderSettings) bool { return p.ID == up.ID })
		if idx < 0 {
			details = append(details, fmt.Sprintf("metadata.providers[%d].id: unknown provider %s", i, quoteID(up.ID)))
			continue
		}
		if seen[up.ID] {
			details = append(details, fmt.Sprintf("metadata.providers[%d].id: duplicate provider %s", i, quoteID(up.ID)))
			continue
		}
		seen[up.ID] = true
		p := &next.Providers[idx]
		if up.Enabled != nil {
			p.Enabled = *up.Enabled
		}
		if r := up.RateLimitPerSec; r != nil {
			if *r < domain.MinMetadataRateLimitPerSec || *r > domain.MaxMetadataRateLimitPerSec {
				details = append(details, fmt.Sprintf("metadata.providers.%s.rateLimitPerSec must be between %g and %g",
					p.ID, domain.MinMetadataRateLimitPerSec, domain.MaxMetadataRateLimitPerSec))
			} else {
				p.RateLimitPerSec = *r
			}
		}
		if up.APIKey != nil {
			key := strings.TrimSpace(*up.APIKey)
			switch {
			case p.ID != domain.MetadataProviderGoogleBooks:
				details = append(details, fmt.Sprintf("metadata.providers.%s.apiKey is not supported", p.ID))
			case len(key) > domain.MaxMetadataAPIKeyLength:
				details = append(details, fmt.Sprintf("metadata.providers.%s.apiKey must be at most %d characters",
					p.ID, domain.MaxMetadataAPIKeyLength))
			default:
				p.APIKey = key
			}
		}
	}

	groups := make([]string, 0, len(req.FieldPriority))
	for g := range req.FieldPriority {
		groups = append(groups, g)
	}
	slices.Sort(groups)
	for _, g := range groups {
		if _, ok := metadata.ParseGroup(g); !ok {
			details = append(details, "metadata.fieldPriority: unknown field "+quoteID(g))
			continue
		}
		ids := req.FieldPriority[g]
		ok := true
		dup := map[string]bool{}
		for _, id := range ids {
			if !domain.IsMetadataProvider(id) {
				details = append(details, fmt.Sprintf("metadata.fieldPriority.%s: unknown provider %s", g, quoteID(id)))
				ok = false
			} else if dup[id] {
				details = append(details, fmt.Sprintf("metadata.fieldPriority.%s: duplicate provider %s", g, quoteID(id)))
				ok = false
			}
			dup[id] = true
		}
		if ok {
			next.FieldPriority[g] = append([]string{}, ids...)
		}
	}

	if req.AutoEnrichNewBooks != nil {
		next.AutoEnrichNewBooks = *req.AutoEnrichNewBooks
	}
	if t := req.AutoApplyThreshold; t != nil {
		if *t < domain.MinMetadataAutoApply || *t > domain.MaxMetadataAutoApply {
			details = append(details, fmt.Sprintf("metadata.autoApplyThreshold must be between %d and %d",
				domain.MinMetadataAutoApply, domain.MaxMetadataAutoApply))
		} else {
			next.AutoApplyThreshold = *t
		}
	}
	if m := req.DefaultReplaceMode; m != nil {
		if *m != domain.MetadataReplaceFillGaps && *m != domain.MetadataReplaceOverwrite {
			details = append(details, "metadata.defaultReplaceMode must be FILL_GAPS or OVERWRITE")
		} else {
			next.DefaultReplaceMode = *m
		}
	}

	if len(details) == 0 {
		*current = next
	}
	return details
}

// quoteID quotes a request-supplied identifier for an error message,
// truncated so a pasted secret in the wrong field cannot be echoed whole.
func quoteID(s string) string {
	if len(s) > 24 {
		s = s[:24] + "..."
	}
	return fmt.Sprintf("%q", s)
}

// changedMetadataSettings names the metadata keys that differ. A provider
// change (including a key change) is reported by id as
// metadata.providers[<id>]; the key and URL themselves never appear.
func changedMetadataSettings(before, after domain.MetadataSettings) []string {
	var keys []string
	for _, a := range after.Providers {
		if b, ok := before.Provider(a.ID); !ok || b != a {
			keys = append(keys, "metadata.providers["+a.ID+"]")
		}
	}
	groups := make([]string, 0, len(after.FieldPriority))
	for g := range after.FieldPriority {
		groups = append(groups, g)
	}
	slices.Sort(groups)
	for _, g := range groups {
		if !slices.Equal(before.FieldPriority[g], after.FieldPriority[g]) {
			keys = append(keys, "metadata.fieldPriority."+g)
		}
	}
	if before.AutoEnrichNewBooks != after.AutoEnrichNewBooks {
		keys = append(keys, "metadata.autoEnrichNewBooks")
	}
	if before.AutoApplyThreshold != after.AutoApplyThreshold {
		keys = append(keys, "metadata.autoApplyThreshold")
	}
	if before.DefaultReplaceMode != after.DefaultReplaceMode {
		keys = append(keys, "metadata.defaultReplaceMode")
	}
	return keys
}

func metadataToDTO(m domain.MetadataSettings) dto.MetadataSettings {
	out := dto.MetadataSettings{
		Providers:          make([]dto.MetadataProviderSettings, len(m.Providers)),
		FieldPriority:      make(map[string][]string, len(m.FieldPriority)),
		AutoEnrichNewBooks: m.AutoEnrichNewBooks,
		AutoApplyThreshold: m.AutoApplyThreshold,
		DefaultReplaceMode: m.DefaultReplaceMode,
	}
	for i, p := range m.Providers {
		out.Providers[i] = dto.MetadataProviderSettings{
			ID: p.ID, Enabled: p.Enabled, RateLimitPerSec: p.RateLimitPerSec, APIKeySet: p.APIKey != "",
		}
	}
	for g, ids := range m.FieldPriority {
		out.FieldPriority[g] = append([]string{}, ids...)
	}
	return out
}
