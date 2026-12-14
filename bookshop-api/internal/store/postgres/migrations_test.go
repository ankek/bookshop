package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// Migrations are forward-only, versioned, and validated in CI (input.md §1,
// principle 7). This asserts the baseline applies to an empty database, that
// the down migration is complete, and that re-applying is clean — so a broken
// migration fails the build rather than a deployment.
func TestMigrations(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run scripts/test-db.sh to start one")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := Connect(ctx, Options{URL: url, MaxConns: 2, MinConns: 1})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}

	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()

	// Start from a known-empty state so a leftover schema cannot mask a broken
	// baseline.
	if err := goose.DownToContext(ctx, db, "migrations", 0); err != nil {
		t.Fatalf("reset to empty: %v", err)
	}

	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		t.Fatalf("apply migrations to an empty database: %v", err)
	}

	assertAppliedVersions(t, ctx, db, "after up on an empty database")

	// The down path must be complete: a partial DROP would leave the next
	// up-migration failing on an object that already exists.
	if err := goose.DownToContext(ctx, db, "migrations", 0); err != nil {
		t.Fatalf("roll back to empty: %v", err)
	}
	if got := appliedVersions(t, ctx, db); len(got) != 0 {
		t.Fatalf("versions still applied after down to 0: %v", got)
	}
	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		t.Fatalf("re-apply after rollback: %v", err)
	}
	assertAppliedVersions(t, ctx, db, "after up->down->up")
}

// expectedMigrationVersions is the single explicit list of goose versions the
// schema must consist of: 00001..00014, where 00003 is the Go migration
// (00003_river.go) and the rest are embedded SQL. Adding a migration is a
// deliberate edit of this list.
var expectedMigrationVersions = []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}

// appliedVersions reads the applied version set straight from goose's version
// table (version 0 is goose's bookkeeping row, not a migration).
func appliedVersions(t *testing.T, ctx context.Context, db *sql.DB) []int64 {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT version_id FROM goose_db_version
		WHERE is_applied AND version_id > 0 ORDER BY version_id`)
	if err != nil {
		t.Fatalf("read goose_db_version: %v", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertAppliedVersions(t *testing.T, ctx context.Context, db *sql.DB, when string) {
	t.Helper()
	if got := appliedVersions(t, ctx, db); !slices.Equal(got, expectedMigrationVersions) {
		t.Fatalf("applied migration versions %s = %v, want exactly %v", when, got, expectedMigrationVersions)
	}
	version, err := goose.GetDBVersionContext(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if want := expectedMigrationVersions[len(expectedMigrationVersions)-1]; version != want {
		t.Fatalf("db version %s = %d, want %d", when, version, want)
	}
}

// River's schema (goose version 3, a Go migration) and the tasks columns added
// in version 4 must roll back to version 2 and re-apply cleanly.
func TestMigrationsRiverDownUp(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run scripts/test-db.sh to start one")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := Connect(ctx, Options{URL: url, MaxConns: 2, MinConns: 1})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()

	exists := func(q string) bool {
		var ok bool
		if err := db.QueryRowContext(ctx, q).Scan(&ok); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return ok
	}
	const riverJob = `SELECT to_regclass('public.river_job') IS NOT NULL`
	const attemptCol = `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'tasks' AND column_name = 'attempt')`

	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		t.Fatalf("up: %v", err)
	}
	if !exists(riverJob) || !exists(attemptCol) {
		t.Fatal("expected river_job and tasks.attempt after up")
	}

	if err := goose.DownToContext(ctx, db, "migrations", 2); err != nil {
		t.Fatalf("down to 2: %v", err)
	}
	if exists(riverJob) || exists(attemptCol) {
		t.Fatal("river_job or tasks.attempt survived down to 2")
	}

	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		t.Fatalf("re-apply after down to 2: %v", err)
	}
	if !exists(riverJob) || !exists(attemptCol) {
		t.Fatal("expected river_job and tasks.attempt after re-apply")
	}
}

// Migration 00011 (metadata) must roll back to 00010 and re-apply cleanly:
// its Down removes the three book_metadata columns and the four new tables,
// and leaves the 00010 schema exactly as it was.
func TestMigrationsMetadataDownUp(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run scripts/test-db.sh to start one")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := Connect(ctx, Options{URL: url, MaxConns: 2, MinConns: 1})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()

	// Always leave the database fully migrated for the rest of the package.
	defer func() {
		if err := goose.UpContext(context.Background(), db, "migrations"); err != nil {
			t.Errorf("restore latest schema: %v", err)
		}
	}()

	tables := []string{"tags", "book_tags", "book_external_ids", "metadata_proposals", "metadata_refresh_items"}
	columns := []string{"tags_locked", "field_sources", "match_score"}
	present := func(when string, want bool) {
		t.Helper()
		for _, tbl := range tables {
			var ok bool
			if err := db.QueryRowContext(ctx,
				`SELECT to_regclass('public.' || $1) IS NOT NULL`, tbl).Scan(&ok); err != nil {
				t.Fatalf("%s: probe table %s: %v", when, tbl, err)
			}
			if ok != want {
				t.Fatalf("%s: table %s present = %v, want %v", when, tbl, ok, want)
			}
		}
		for _, col := range columns {
			var ok bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = 'book_metadata' AND column_name = $1)`,
				col).Scan(&ok); err != nil {
				t.Fatalf("%s: probe column %s: %v", when, col, err)
			}
			if ok != want {
				t.Fatalf("%s: book_metadata.%s present = %v, want %v", when, col, ok, want)
			}
		}
	}

	if err := goose.DownToContext(ctx, db, "migrations", 10); err != nil {
		t.Fatalf("down to 10: %v", err)
	}
	present("at 00010", false)
	at10 := schemaSnapshot(t, ctx, db)

	if err := goose.UpToContext(ctx, db, "migrations", 11); err != nil {
		t.Fatalf("up 00010 -> 00011: %v", err)
	}
	present("after up to 00011", true)
	at11 := schemaSnapshot(t, ctx, db)

	if err := goose.DownToContext(ctx, db, "migrations", 10); err != nil {
		t.Fatalf("down 00011 -> 00010: %v", err)
	}
	present("after down to 00010", false)
	if got := schemaSnapshot(t, ctx, db); got != at10 {
		t.Fatalf("00011 Down does not restore the 00010 schema\n--- at 00010\n%s\n--- after down\n%s", at10, got)
	}

	if err := goose.UpToContext(ctx, db, "migrations", 11); err != nil {
		t.Fatalf("re-apply 00011: %v", err)
	}
	if got := schemaSnapshot(t, ctx, db); got != at11 {
		t.Fatalf("00011 up->down->up differs from first up\n--- first\n%s\n--- second\n%s", at11, got)
	}
}

// schemaSnapshot renders the structure of schema public (tables, columns,
// indexes, constraints, enum types, functions) as a sorted, comparable string.
// goose's own version table is excluded: its rows legitimately differ between
// states, and it is not part of what a migration's Down must reverse.
func schemaSnapshot(t *testing.T, ctx context.Context, db *sql.DB) string {
	t.Helper()
	queries := []struct{ label, q string }{
		{"column", `SELECT table_name || '.' || column_name || ' ' || data_type || ' ' || udt_name ||
			' null=' || is_nullable || ' default=' || COALESCE(column_default, '')
			FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name <> 'goose_db_version'`},
		{"index", `SELECT tablename || ' ' || indexdef FROM pg_indexes
			WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`},
		{"constraint", `SELECT c.conrelid::regclass::text || ' ' || c.conname || ' ' || pg_get_constraintdef(c.oid)
			FROM pg_constraint c JOIN pg_namespace n ON n.oid = c.connamespace
			WHERE n.nspname = 'public' AND c.conrelid::regclass::text <> 'goose_db_version'`},
		{"enum", `SELECT t.typname || ' ' || e.enumlabel FROM pg_type t
			JOIN pg_enum e ON e.enumtypid = t.oid
			JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname = 'public'`},
		{"function", `SELECT p.proname || ' ' || pg_get_function_identity_arguments(p.oid)
			FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public'`},
	}
	var lines []string
	for _, qq := range queries {
		rows, err := db.QueryContext(ctx, qq.q)
		if err != nil {
			t.Fatalf("snapshot %s: %v", qq.label, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				t.Fatalf("snapshot %s scan: %v", qq.label, err)
			}
			lines = append(lines, qq.label+": "+s)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("snapshot %s rows: %v", qq.label, err)
		}
		rows.Close()
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func publicTables(t *testing.T, ctx context.Context, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'public' ORDER BY table_name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMigrationsRoundTripEveryVersion proves, for every embedded version (SQL
// and Go, including River's tables), that up -> down one step -> up again is
// clean and that Down fully reverses Up. The version list is derived from the
// goose provider (embedded SQL plus registered Go migrations), so later
// migrations are covered automatically.
func TestMigrationsRoundTripEveryVersion(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run scripts/test-db.sh to start one")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	pool, err := Connect(ctx, Options{URL: url, MaxConns: 2, MinConns: 1})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()

	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, sub)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}

	// Always leave the database fully migrated for the rest of the package.
	defer func() {
		if _, err := provider.Up(context.Background()); err != nil {
			t.Errorf("restore latest schema: %v", err)
		}
	}()

	sources := provider.ListSources()
	if len(sources) == 0 {
		t.Fatal("no migrations discovered")
	}
	var versions []int64
	var haveSQL, haveGo bool
	for _, s := range sources {
		versions = append(versions, s.Version)
		switch s.Type {
		case goose.TypeSQL:
			haveSQL = true
		case goose.TypeGo:
			haveGo = true
		}
	}
	if !haveSQL || !haveGo {
		t.Fatalf("expected both SQL and Go migrations, got sql=%v go=%v", haveSQL, haveGo)
	}
	slices.Sort(versions)

	assertVersion := func(step string, want int64) {
		t.Helper()
		got, err := provider.GetDBVersion(ctx)
		if err != nil {
			t.Fatalf("%s: read version: %v", step, err)
		}
		if got != want {
			t.Fatalf("%s: db version = %d, want %d", step, got, want)
		}
	}

	// Known-empty start.
	if _, err := provider.DownTo(ctx, 0); err != nil {
		t.Fatalf("reset to empty: %v", err)
	}
	assertVersion("reset", 0)
	prevSnapshot := schemaSnapshot(t, ctx, db)

	var prev int64
	for _, v := range versions {
		// Run each version as a subtest-free loop so a failure names the version.
		if _, err := provider.UpTo(ctx, v); err != nil {
			t.Fatalf("v%d: first up: %v", v, err)
		}
		assertVersion(fmt.Sprintf("v%d first up", v), v)
		first := schemaSnapshot(t, ctx, db)

		if _, err := provider.DownTo(ctx, prev); err != nil {
			t.Fatalf("v%d: down to %d: %v", v, prev, err)
		}
		assertVersion(fmt.Sprintf("v%d down", v), prev)
		if got := schemaSnapshot(t, ctx, db); got != prevSnapshot {
			t.Fatalf("v%d: schema after Down differs from schema at v%d (Down does not fully reverse Up)\n--- v%d\n%s\n--- after down\n%s",
				v, prev, prev, prevSnapshot, got)
		}

		if _, err := provider.UpTo(ctx, v); err != nil {
			t.Fatalf("v%d: re-up: %v", v, err)
		}
		assertVersion(fmt.Sprintf("v%d re-up", v), v)
		if second := schemaSnapshot(t, ctx, db); second != first {
			t.Fatalf("v%d: schema after up->down->up differs from first up\n--- first\n%s\n--- second\n%s", v, first, second)
		}

		prev = v
		prevSnapshot = first
	}

	// Top version: River's tables are present (queried, not assumed).
	var river []string
	for _, tbl := range publicTables(t, ctx, db) {
		if strings.HasPrefix(tbl, "river_") {
			river = append(river, tbl)
		}
	}
	if len(river) == 0 {
		t.Fatal("no river_* tables at the top version")
	}
	for _, want := range []string{"river_job", "river_migration"} {
		if !slices.Contains(river, want) {
			t.Fatalf("expected %s among river tables, got %v", want, river)
		}
	}

	// Down to 0 leaves nothing but goose's own version table.
	if _, err := provider.DownTo(ctx, 0); err != nil {
		t.Fatalf("final down to 0: %v", err)
	}
	assertVersion("final down", 0)
	for _, tbl := range publicTables(t, ctx, db) {
		if tbl != "goose_db_version" {
			t.Fatalf("table %q survived down to 0", tbl)
		}
	}
}
