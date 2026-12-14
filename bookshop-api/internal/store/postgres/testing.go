package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestPool connects to the integration-test database and applies migrations.
//
// Integration tests run against a real PostgreSQL instance, never an in-memory
// substitute: the case-sensitivity and full-text behavior being relied upon
// are database-specific (input.md §4, TESTING).
//
// Skips the test when TEST_DATABASE_URL is unset, so `go test ./...` stays
// runnable without Docker.
func TestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run scripts/test-db.sh to start one")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := Connect(ctx, Options{
		URL: url, MaxConns: 4, MinConns: 1, StatementTimeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate test database: %v", err)
	}

	Truncate(t, pool)
	return pool
}

// Truncate empties every data table, leaving the schema in place.
//
// The River queue tables are included: RESTART IDENTITY gives every test's
// first library id 1, so a job left over from an earlier test would otherwise
// be picked up by the next test's client and scan that test's library (A65).
func Truncate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	_, err := pool.Exec(context.Background(), `
		TRUNCATE users, user_permissions, libraries, library_paths, user_libraries,
		         books, book_metadata, authors, book_authors, categories,
		         book_categories, book_files, book_covers, jwt_secret,
		         refresh_tokens, app_settings, tasks,
		         audit_log, audit_checkpoints, user_book_status, tags,
		         river_job, river_leader
		RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("truncate: %v", err)
	}
}
