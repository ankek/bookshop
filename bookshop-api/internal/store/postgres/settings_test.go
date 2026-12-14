package postgres

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// An install that has never written a setting must still come up with a usable
// configuration rather than an empty title and a zero-sized page.
func TestSettingsDefaultWhenUnwritten(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)

	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := domain.DefaultSettings(); !reflect.DeepEqual(got, want) {
		t.Errorf("Load on empty table = %+v, want %+v", got, want)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)
	ctx := context.Background()

	want := domain.DefaultSettings()
	want.AppName, want.DefaultPageSize = "Anton's Library", 48
	if err := store.Save(ctx, want); err != nil {
		t.Fatal(err)
	}

	got, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}

	// Saving again must update in place rather than conflict on the primary key.
	want.AppName = "Renamed"
	if err := store.Save(ctx, want); err != nil {
		t.Fatalf("second save: %v", err)
	}
	if got, _ = store.Load(ctx); !reflect.DeepEqual(got, want) {
		t.Errorf("after update Load = %+v, want %+v", got, want)
	}
}

// The public flag decides what an unauthenticated caller may be shown. It is
// written from domain.PublicKeys on every save, so a key cannot drift into the
// public subset by way of a row that was inserted with the wrong flag.
func TestSettingsPublicFlagFollowsAllowlist(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)
	ctx := context.Background()

	if err := store.Save(ctx, domain.DefaultSettings()); err != nil {
		t.Fatal(err)
	}

	// Corrupt the flags the way a bad migration would, then save again.
	if _, err := pool.Exec(ctx, `UPDATE app_settings SET public = true`); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, domain.DefaultSettings()); err != nil {
		t.Fatal(err)
	}

	rows, err := pool.Query(ctx, `SELECT key, public FROM app_settings ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var key string
		var public bool
		if err := rows.Scan(&key, &public); err != nil {
			t.Fatal(err)
		}
		seen++
		if want := domain.PublicKeys[key]; public != want {
			t.Errorf("key %q public = %v, want %v", key, public, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no settings rows written")
	}
}

// A value that will not decode must degrade one field, not the request. The
// realistic source is a downgrade: a newer version wrote a shape this build
// does not understand.
func TestSettingsUnreadableValueFallsBackToDefault(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)
	ctx := context.Background()

	if err := store.Save(ctx, domain.Settings{AppName: "Kept", DefaultPageSize: 33}); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(ctx,
		`UPDATE app_settings SET value = '{"nested":"object"}'::jsonb WHERE key = $1`,
		domain.SettingDefaultPageSize)
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load must not fail on one bad row: %v", err)
	}
	if got.DefaultPageSize != domain.DefaultPageSize {
		t.Errorf("DefaultPageSize = %d, want the default %d", got.DefaultPageSize, domain.DefaultPageSize)
	}
	if got.AppName != "Kept" {
		t.Errorf("AppName = %q, want the readable row to survive", got.AppName)
	}
}

// A key from a later milestone, left behind by a downgrade, is not an error.
func TestSettingsUnknownKeyIgnored(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)
	ctx := context.Background()

	_, err := pool.Exec(ctx,
		`INSERT INTO app_settings (key, value, public) VALUES ('metadata.provider', '"google"', false)`)
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("unknown key must not fail Load: %v", err)
	}
	if want := domain.DefaultSettings(); !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}
}

// opds.enabled was removed (spec 007 A2): a row an older build wrote is a
// key this build does not know, so Load ignores it and Save leaves it alone.
func TestSettingsLegacyOPDSEnabledIgnored(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)
	ctx := context.Background()

	if _, err := pool.Exec(ctx,
		`INSERT INTO app_settings (key, value, public) VALUES ('opds.enabled', 'true', false)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, got); err != nil {
		t.Fatalf("Save with a legacy opds.enabled row present: %v", err)
	}
	if _, err := store.Load(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsMetadataRoundTrip(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)
	ctx := context.Background()

	want := domain.DefaultSettings()
	want.Metadata.AutoEnrichNewBooks = true
	want.Metadata.AutoApplyThreshold = 95
	want.Metadata.DefaultReplaceMode = domain.MetadataReplaceOverwrite
	want.Metadata.Providers[0].Enabled = false
	want.Metadata.Providers[1].RateLimitPerSec = 7.5
	want.Metadata.Providers[1].APIKey = "k-123"
	want.Metadata.FieldPriority["title"] = []string{"googlebooks"}
	if err := store.Save(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got.Metadata, want.Metadata)
	}

	// Every metadata row is non-public; the providers row never holds the key.
	var nPublic int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM app_settings WHERE key LIKE 'metadata.%' AND public`).Scan(&nPublic); err != nil || nPublic != 0 {
		t.Errorf("public metadata rows = %d (%v)", nPublic, err)
	}
	var row string
	if err := pool.QueryRow(ctx, `SELECT value::text FROM app_settings WHERE key = 'metadata.providers'`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, "k-123") {
		t.Errorf("metadata.providers holds the key: %s", row)
	}
}

// A stale or hand-edited metadata row degrades to the default instead of
// failing every settings read; unknown providers and groups are ignored.
func TestSettingsMetadataTolerantLoad(t *testing.T) {
	pool := TestPool(t)
	store := NewSettingStore(pool)
	ctx := context.Background()

	for k, v := range map[string]string{
		"metadata.providers":          `[{"id":"goodreads","enabled":false,"rateLimitPerSec":3},{"id":"openlibrary","enabled":false,"rateLimitPerSec":3}]`,
		"metadata.fieldPriority":      `{"colour":["openlibrary"],"title":["googlebooks"]}`,
		"metadata.autoApplyThreshold": `"high"`,
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO app_settings (key, value, public) VALUES ($1, $2, false)`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := got.Metadata
	if len(m.Providers) != 2 || m.Providers[0].Enabled || m.Providers[0].RateLimitPerSec != 3 || !m.Providers[1].Enabled {
		t.Errorf("providers = %+v", m.Providers)
	}
	if len(m.FieldPriority) != 13 || m.FieldPriority["title"][0] != "googlebooks" || m.FieldPriority["authors"][0] != "openlibrary" {
		t.Errorf("fieldPriority = %v", m.FieldPriority)
	}
	if m.AutoApplyThreshold != domain.DefaultMetadataAutoApply {
		t.Errorf("unreadable threshold = %d, want default", m.AutoApplyThreshold)
	}
}
