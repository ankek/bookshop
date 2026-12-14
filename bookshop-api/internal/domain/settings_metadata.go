package domain

import (
	"slices"

	"github.com/bookshop-app/bookshop/internal/metadata"
)

// Metadata-provider ids (A22). They equal provider.OpenLibrary and
// provider.GoogleBooks; a test in internal/api pins the equality, so domain
// does not have to import the provider package.
const (
	MetadataProviderOpenLibrary = "openlibrary"
	MetadataProviderGoogleBooks = "googlebooks"
)

// Storage keys of the `metadata` settings block (FR-034, A22). All are
// non-public and none is in PublicKeys. The API key is its own row so the
// providers row can be logged or exported without ever holding the secret.
const (
	SettingMetadataProviders          = "metadata.providers"
	SettingMetadataFieldPriority      = "metadata.fieldPriority"
	SettingMetadataAutoEnrichNewBooks = "metadata.autoEnrichNewBooks"
	SettingMetadataAutoApplyThreshold = "metadata.autoApplyThreshold"
	SettingMetadataDefaultReplaceMode = "metadata.defaultReplaceMode"
	SettingMetadataAPIKeyGoogleBooks  = "metadata.apiKey.googlebooks"
)

// Bounds and defaults of the metadata block (contracts/settings-providers.md).
const (
	MinMetadataRateLimitPerSec = 0.1
	MaxMetadataRateLimitPerSec = 10.0
	MinMetadataAutoApply       = int32(50)
	MaxMetadataAutoApply       = int32(100)
	DefaultMetadataAutoApply   = int32(80)
	MaxMetadataAPIKeyLength    = 256

	MetadataReplaceFillGaps  = "FILL_GAPS"
	MetadataReplaceOverwrite = "OVERWRITE"
)

// MetadataProviderIDs lists the known provider ids in display order.
func MetadataProviderIDs() []string {
	return []string{MetadataProviderOpenLibrary, MetadataProviderGoogleBooks}
}

// MetadataProviderSettings is one provider's entry. APIKey is write-only on
// the wire: it is stored and read back for the adapter, never serialised.
type MetadataProviderSettings struct {
	ID              string
	Enabled         bool
	RateLimitPerSec float64
	APIKey          string
}

// MetadataSettings is the `metadata` block of Settings. Administrator-only.
type MetadataSettings struct {
	Providers          []MetadataProviderSettings
	FieldPriority      map[string][]string // always all 13 group keys
	AutoEnrichNewBooks bool
	AutoApplyThreshold int32
	DefaultReplaceMode string
}

// DefaultMetadataSettings returns the shipped defaults: both providers
// enabled and keyless (Open Library 1 req/s, Google Books 2 req/s), description
// and categories prefer Google Books, tags are empty, the rest prefer Open
// Library; auto-enrich off.
func DefaultMetadataSettings() MetadataSettings {
	prio := make(map[string][]string, 13)
	for _, g := range metadata.Groups() {
		switch g {
		case metadata.GroupTags:
			prio[string(g)] = []string{}
		case metadata.GroupDescription, metadata.GroupCategories:
			prio[string(g)] = []string{MetadataProviderGoogleBooks, MetadataProviderOpenLibrary}
		default:
			prio[string(g)] = []string{MetadataProviderOpenLibrary, MetadataProviderGoogleBooks}
		}
	}
	return MetadataSettings{
		Providers: []MetadataProviderSettings{
			{ID: MetadataProviderOpenLibrary, Enabled: true, RateLimitPerSec: 1},
			{ID: MetadataProviderGoogleBooks, Enabled: true, RateLimitPerSec: 2},
		},
		FieldPriority:      prio,
		AutoApplyThreshold: DefaultMetadataAutoApply,
		DefaultReplaceMode: MetadataReplaceFillGaps,
	}
}

// Clone returns a deep copy, so a merge never mutates a cached snapshot.
func (m MetadataSettings) Clone() MetadataSettings {
	out := m
	out.Providers = slices.Clone(m.Providers)
	out.FieldPriority = make(map[string][]string, len(m.FieldPriority))
	for g, ids := range m.FieldPriority {
		out.FieldPriority[g] = slices.Clone(ids)
		if out.FieldPriority[g] == nil {
			out.FieldPriority[g] = []string{}
		}
	}
	return out
}

// Provider returns the entry for id.
func (m MetadataSettings) Provider(id string) (MetadataProviderSettings, bool) {
	for _, p := range m.Providers {
		if p.ID == id {
			return p, true
		}
	}
	return MetadataProviderSettings{}, false
}

// IsMetadataProvider reports whether id is a known provider id.
func IsMetadataProvider(id string) bool { return slices.Contains(MetadataProviderIDs(), id) }
