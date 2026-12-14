package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// SettingStore reads and writes the app_settings key-value rows.
type SettingStore struct{ pool *pgxpool.Pool }

// NewSettingStore builds a SettingStore.
func NewSettingStore(pool *pgxpool.Pool) *SettingStore { return &SettingStore{pool: pool} }

// Load reads every setting row and folds it into the typed struct.
//
// A missing key falls back to its default, and so does a key whose stored
// value will not decode into the expected type. That second case is a
// downgrade hazard rather than a hypothetical: a newer version storing an
// object where this one expects a string must not take the server down on
// every request that reads settings. The bad value is logged and skipped.
func (s *SettingStore) Load(ctx context.Context) (domain.Settings, error) {
	out := domain.DefaultSettings()

	rows, err := s.pool.Query(ctx, `SELECT key, value FROM app_settings`)
	if err != nil {
		return out, fmt.Errorf("load settings: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return out, fmt.Errorf("scan setting: %w", err)
		}

		switch key {
		case domain.SettingAppName:
			decodeSetting(ctx, key, raw, &out.AppName)
		case domain.SettingDefaultPageSize:
			decodeSetting(ctx, key, raw, &out.DefaultPageSize)
		case domain.SettingDeletedBooksCleanupEnabled:
			decodeSetting(ctx, key, raw, &out.Jobs.DeletedBooksCleanup.Enabled)
		case domain.SettingDeletedBooksCleanupRetentionDays:
			decodeSetting(ctx, key, raw, &out.Jobs.DeletedBooksCleanup.RetentionDays)
		case domain.SettingLibraryRescanEnabled:
			decodeSetting(ctx, key, raw, &out.Jobs.LibraryRescan.Enabled)
		case domain.SettingLibraryRescanIntervalHours:
			decodeSetting(ctx, key, raw, &out.Jobs.LibraryRescan.IntervalHours)
		case domain.SettingAuditRetentionDays:
			decodeSetting(ctx, key, raw, &out.Audit.RetentionDays)
		case domain.SettingMetadataProviders:
			loadMetadataProviders(ctx, raw, &out.Metadata)
		case domain.SettingMetadataFieldPriority:
			loadMetadataFieldPriority(ctx, raw, &out.Metadata)
		case domain.SettingMetadataAutoEnrichNewBooks:
			decodeSetting(ctx, key, raw, &out.Metadata.AutoEnrichNewBooks)
		case domain.SettingMetadataAutoApplyThreshold:
			decodeSetting(ctx, key, raw, &out.Metadata.AutoApplyThreshold)
		case domain.SettingMetadataDefaultReplaceMode:
			decodeSetting(ctx, key, raw, &out.Metadata.DefaultReplaceMode)
		case domain.SettingMetadataAPIKeyGoogleBooks:
			var k string
			decodeSetting(ctx, key, raw, &k)
			for i := range out.Metadata.Providers {
				if out.Metadata.Providers[i].ID == domain.MetadataProviderGoogleBooks {
					out.Metadata.Providers[i].APIKey = k
				}
			}
		default:
			// A key this build does not know. Reserved for a later milestone,
			// or left behind by a downgrade; either way it is not an error.
		}
	}
	if err := rows.Err(); err != nil {
		return domain.DefaultSettings(), fmt.Errorf("load settings: %w", err)
	}
	return out, nil
}

// decodeSetting overwrites dst only when raw decodes cleanly, so a corrupt row
// leaves the caller's default in place.
func decodeSetting[T any](ctx context.Context, key string, raw []byte, dst *T) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		slog.WarnContext(ctx, "ignoring unreadable setting, using default",
			"key", key, "error", err)
		return
	}
	*dst = v
}

// Save writes the whole typed struct back as individual rows.
//
// One transaction, so a client never observes half an update: the settings
// snapshot is read as a unit and must change as a unit. The public flag is set
// from domain.PublicKeys on every write rather than left to whatever the row
// already carried, so a key cannot drift into the unauthenticated response
// because one migration wrote it with the wrong flag.
func (s *SettingStore) Save(ctx context.Context, in domain.Settings) error {
	values := map[string]any{
		domain.SettingAppName:         in.AppName,
		domain.SettingDefaultPageSize: in.DefaultPageSize,

		domain.SettingDeletedBooksCleanupEnabled:       in.Jobs.DeletedBooksCleanup.Enabled,
		domain.SettingDeletedBooksCleanupRetentionDays: in.Jobs.DeletedBooksCleanup.RetentionDays,
		domain.SettingLibraryRescanEnabled:             in.Jobs.LibraryRescan.Enabled,
		domain.SettingLibraryRescanIntervalHours:       in.Jobs.LibraryRescan.IntervalHours,
		domain.SettingAuditRetentionDays:               in.Audit.RetentionDays,

		domain.SettingMetadataProviders:          storedProviders(in.Metadata.Providers),
		domain.SettingMetadataFieldPriority:      in.Metadata.FieldPriority,
		domain.SettingMetadataAutoEnrichNewBooks: in.Metadata.AutoEnrichNewBooks,
		domain.SettingMetadataAutoApplyThreshold: in.Metadata.AutoApplyThreshold,
		domain.SettingMetadataDefaultReplaceMode: in.Metadata.DefaultReplaceMode,
		domain.SettingMetadataAPIKeyGoogleBooks:  googleBooksKey(in.Metadata),
	}

	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for key, v := range values {
			raw, err := json.Marshal(v)
			if err != nil {
				return fmt.Errorf("encode setting %s: %w", key, err)
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO app_settings (key, value, public, updated_at)
				VALUES ($1, $2, $3, now())
				ON CONFLICT (key) DO UPDATE
				SET value = EXCLUDED.value,
				    public = EXCLUDED.public,
				    updated_at = now()`,
				key, raw, domain.PublicKeys[key])
			if err != nil {
				return fmt.Errorf("save setting %s: %w", key, err)
			}
		}
		return nil
	})
}

// storedProvider is the persisted form of one provider entry. It has no key
// field: the secret lives in its own row (metadata.apiKey.<id>).
type storedProvider struct {
	ID              string  `json:"id"`
	Enabled         bool    `json:"enabled"`
	RateLimitPerSec float64 `json:"rateLimitPerSec"`
}

func storedProviders(in []domain.MetadataProviderSettings) []storedProvider {
	out := make([]storedProvider, len(in))
	for i, p := range in {
		out[i] = storedProvider{ID: p.ID, Enabled: p.Enabled, RateLimitPerSec: p.RateLimitPerSec}
	}
	return out
}

func googleBooksKey(m domain.MetadataSettings) string {
	p, _ := m.Provider(domain.MetadataProviderGoogleBooks)
	return p.APIKey
}

// loadMetadataProviders folds the stored entries over the defaults by id:
// an id this build does not know is ignored, a provider missing from the row
// keeps its default.
func loadMetadataProviders(ctx context.Context, raw []byte, dst *domain.MetadataSettings) {
	var stored []storedProvider
	decodeSetting(ctx, domain.SettingMetadataProviders, raw, &stored)
	for _, sp := range stored {
		for i := range dst.Providers {
			if dst.Providers[i].ID == sp.ID {
				dst.Providers[i].Enabled = sp.Enabled
				dst.Providers[i].RateLimitPerSec = sp.RateLimitPerSec
			}
		}
	}
}

// loadMetadataFieldPriority overlays stored groups on the defaults, so the
// block always carries all 13 keys even when a group was added later.
func loadMetadataFieldPriority(ctx context.Context, raw []byte, dst *domain.MetadataSettings) {
	var stored map[string][]string
	decodeSetting(ctx, domain.SettingMetadataFieldPriority, raw, &stored)
	for g, ids := range stored {
		if _, known := dst.FieldPriority[g]; !known {
			continue
		}
		if ids == nil {
			ids = []string{}
		}
		dst.FieldPriority[g] = ids
	}
}
