package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func TestLibraryWatchDefaultsAndRoundTrip(t *testing.T) {
	pool := TestPool(t)
	store := NewLibraryStore(pool)
	ctx := context.Background()

	id, err := store.Create(ctx, CreateLibraryParams{
		Name:             "Fiction",
		Paths:            []string{"fiction"},
		OrganizationMode: domain.ModeAutoDetect,
		AllowedFormats:   []domain.FileType{domain.FileTypeEPUB},
		FormatPriority:   []domain.FileType{domain.FileTypeEPUB},
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.ByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.WatchMode != domain.WatchModeAuto || got.PollIntervalSeconds != 300 {
		t.Fatalf("defaults = %q/%d, want AUTO/300", got.WatchMode, got.PollIntervalSeconds)
	}

	mode, interval := domain.WatchModePoll, int32(120)
	if err := store.Update(ctx, id, UpdateLibraryParams{WatchMode: &mode, PollIntervalSeconds: &interval}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ByID(ctx, id)
	if got.WatchMode != domain.WatchModePoll || got.PollIntervalSeconds != 120 {
		t.Fatalf("after update = %q/%d, want POLL/120", got.WatchMode, got.PollIntervalSeconds)
	}

	// An update that omits both fields leaves them unchanged.
	name := "Fiction 2"
	if err := store.Update(ctx, id, UpdateLibraryParams{Name: &name}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ByID(ctx, id)
	if got.WatchMode != domain.WatchModePoll || got.PollIntervalSeconds != 120 {
		t.Fatalf("unrelated update changed watch fields: %q/%d", got.WatchMode, got.PollIntervalSeconds)
	}
}

func TestLibraryWatchConstraints(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	id := insertLibrary(t, pool, "Fiction")

	tests := []struct {
		name, sql, constraint string
		arg                   any
	}{
		{"interval 59", `UPDATE libraries SET poll_interval_seconds = $1 WHERE id = $2`, "libraries_poll_interval_check", 59},
		{"invalid mode", `UPDATE libraries SET watch_mode = $1 WHERE id = $2`, "libraries_watch_mode_check", "SOMETIMES"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, tt.sql, tt.arg, id)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != tt.constraint {
				t.Fatalf("err = %v, want check violation of %s", err, tt.constraint)
			}
		})
	}

	if _, err := pool.Exec(ctx, `UPDATE libraries SET poll_interval_seconds = 60 WHERE id = $1`, id); err != nil {
		t.Fatalf("interval 60 must be accepted: %v", err)
	}
}

func TestLibraryScanArchivesPersistence(t *testing.T) {
	pool := TestPool(t)
	store := NewLibraryStore(pool)
	ctx := context.Background()

	base := CreateLibraryParams{
		Paths:            []string{"fiction"},
		OrganizationMode: domain.ModeAutoDetect,
		AllowedFormats:   []domain.FileType{domain.FileTypeEPUB},
		FormatPriority:   []domain.FileType{domain.FileTypeEPUB},
	}

	off := base
	off.Name = "Off"
	offID, err := store.Create(ctx, off)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ByID(ctx, offID); got.ScanArchives {
		t.Fatal("scan_archives must default to false on create")
	}

	yes, no := true, false
	on := base
	on.Name = "On"
	on.ScanArchives = &yes
	onID, err := store.Create(ctx, on)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ByID(ctx, onID); !got.ScanArchives {
		t.Fatal("scan_archives=true not persisted on create")
	}

	// nil keeps the stored value.
	name := "On 2"
	if err := store.Update(ctx, onID, UpdateLibraryParams{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ByID(ctx, onID); !got.ScanArchives {
		t.Fatal("update with nil ScanArchives changed the value")
	}

	if err := store.Update(ctx, onID, UpdateLibraryParams{ScanArchives: &no}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ByID(ctx, onID); got.ScanArchives {
		t.Fatal("update to false not applied")
	}
	if err := store.Update(ctx, onID, UpdateLibraryParams{ScanArchives: &yes}); err != nil {
		t.Fatal(err)
	}

	libs, err := store.List(ctx, &domain.User{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range libs {
		if l.ID == onID && !l.ScanArchives {
			t.Fatal("List does not read scan_archives")
		}
	}
}
