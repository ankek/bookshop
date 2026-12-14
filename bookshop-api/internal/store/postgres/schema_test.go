package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Gate G2's proof. input.md §4 requires tests that a mixed-case login and a
// mixed-case series match both still succeed after the move off MariaDB, whose
// default collation was case-insensitive.
func TestCaseInsensitiveIdentityColumns(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()

	_, err := pool.Exec(ctx,
		`INSERT INTO users (username, email, password_hash) VALUES ($1, $2, $3)`,
		"Anton", "Anton@Example.COM", "hash")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("mixed case login succeeds", func(t *testing.T) {
		for _, attempt := range []string{"Anton", "anton", "ANTON", "aNtOn"} {
			var id int64
			err := pool.QueryRow(ctx,
				`SELECT id FROM users WHERE username = $1`, attempt).Scan(&id)
			if err != nil {
				t.Errorf("login as %q failed: %v", attempt, err)
			}
		}
	})

	t.Run("mixed case email is unique", func(t *testing.T) {
		_, err := pool.Exec(ctx,
			`INSERT INTO users (username, email, password_hash) VALUES ($1, $2, $3)`,
			"other", "anton@example.com", "hash")
		if err == nil {
			t.Fatal("a differently-cased email must collide, as it did under MariaDB")
		}
		if !strings.Contains(err.Error(), "duplicate key") {
			t.Fatalf("expected a unique violation, got %v", err)
		}
	})

	t.Run("mixed case username is unique", func(t *testing.T) {
		_, err := pool.Exec(ctx,
			`INSERT INTO users (username, password_hash) VALUES ($1, $2)`, "ANTON", "hash")
		if err == nil {
			t.Fatal("a differently-cased username must collide")
		}
	})
}

// Series grouping was case-insensitive under MariaDB. Every user's existing
// rule-based shelf depends on it, so the functional index and the lower()
// comparison must agree.
func TestCaseInsensitiveSeriesMatch(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()

	libID := insertLibrary(t, pool, "Fiction")

	for _, series := range []string{"Dune", "dune", "DUNE"} {
		bookID := insertBook(t, pool, libID)
		_, err := pool.Exec(ctx,
			`INSERT INTO book_metadata (book_id, title, series_name) VALUES ($1, $2, $3)`,
			bookID, "Book "+series, series)
		if err != nil {
			t.Fatal(err)
		}
	}

	var count int
	err := pool.QueryRow(ctx,
		`SELECT count(*) FROM book_metadata WHERE lower(series_name) = lower($1)`, "DuNe").Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("mixed-case series match found %d books, want 3", count)
	}
}

// Library names collide case-insensitively so two libraries cannot be created
// over the same folder under different casing.
func TestLibraryNameCaseInsensitiveUnique(t *testing.T) {
	pool := TestPool(t)

	insertLibrary(t, pool, "Fiction")
	_, err := pool.Exec(context.Background(), `INSERT INTO libraries (name) VALUES ($1)`, "fiction")
	if err == nil {
		t.Fatal("a differently-cased library name must collide")
	}
}

// One run per job type at a time (input.md §3), enforced by the database so a
// race between two API calls cannot start two scans.
func TestOnlyOneActiveTaskPerType(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()

	insert := func(id, status string) error {
		_, err := pool.Exec(ctx,
			`INSERT INTO tasks (id, type, status) VALUES ($1, 'LIBRARY_SCAN', $2)`, id, status)
		return err
	}

	if err := insert("task-1", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	if err := insert("task-2", "QUEUED"); err == nil {
		t.Fatal("a second active LIBRARY_SCAN must be refused by the database")
	}

	// Once the first task reaches a terminal state, a new run is allowed.
	if _, err := pool.Exec(ctx,
		`UPDATE tasks SET status = 'COMPLETED', finished_at = now() WHERE id = 'task-1'`); err != nil {
		t.Fatal(err)
	}
	if err := insert("task-3", "RUNNING"); err != nil {
		t.Fatalf("a new run after completion must be allowed: %v", err)
	}
}

// The generated search vector replaces the Java app's denormalized searchText
// column and its substring scans.
func TestFullTextSearchVector(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()

	libID := insertLibrary(t, pool, "Fiction")
	bookID := insertBook(t, pool, libID)

	_, err := pool.Exec(ctx,
		`INSERT INTO book_metadata (book_id, title, subtitle, series_name, publisher)
		 VALUES ($1, 'Dune', 'A Novel', 'Dune Chronicles', 'Chilton Books')`, bookID)
	if err != nil {
		t.Fatal(err)
	}

	for _, q := range []string{"dune", "novel", "chilton", "chronicles"} {
		var got int64
		err := pool.QueryRow(ctx,
			`SELECT book_id FROM book_metadata WHERE search_vector @@ plainto_tsquery('simple', $1)`,
			q).Scan(&got)
		if err != nil {
			t.Errorf("search %q found nothing: %v", q, err)
			continue
		}
		if got != bookID {
			t.Errorf("search %q returned book %d, want %d", q, got, bookID)
		}
	}
}

// The partial index backs the pervasive not-deleted predicate; this asserts the
// soft-delete semantics it exists to serve.
func TestSoftDeleteHidesBooks(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()

	libID := insertLibrary(t, pool, "Fiction")
	bookID := insertBook(t, pool, libID)

	if _, err := pool.Exec(ctx,
		`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, bookID); err != nil {
		t.Fatal(err)
	}

	var active int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM books WHERE library_id = $1 AND NOT deleted`, libID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Fatalf("soft-deleted book still visible, count = %d", active)
	}

	// The row is retained so a returning file restores the book with its history.
	var total int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM books WHERE library_id = $1`, libID).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("soft delete must retain the row, count = %d", total)
	}
}

func insertLibrary(t *testing.T, pool *pgxpool.Pool, name string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO libraries (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertBook(t *testing.T, pool *pgxpool.Pool, libraryID int64) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO books (library_id) VALUES ($1) RETURNING id`, libraryID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Migration 00014 drops app_passwords: OPDS authenticates with the account
// password (spec 007), so no per-device secret table may remain.
func TestSchemaAppPasswordsDropped(t *testing.T) {
	pool := TestPool(t)
	var exists bool
	if err := pool.QueryRow(context.Background(),
		`SELECT to_regclass('public.app_passwords') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("app_passwords still exists after migration 00014")
	}
}

// Metadata objects (migration 00011): defaults that make existing rows valid
// without a backfill, the match-score and enum CHECKs, case-insensitively
// unique tags, one pending proposal per book, and cascades on book deletion.
func TestSchemaMetadataConstraints(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()

	libID := insertLibrary(t, pool, "Fiction")
	bookID := insertBook(t, pool, libID)
	if _, err := pool.Exec(ctx,
		`INSERT INTO book_metadata (book_id, title) VALUES ($1, 'Dune')`, bookID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO tasks (id, type, status) VALUES ('refresh-1', 'METADATA_REFRESH', 'RUNNING')`); err != nil {
		t.Fatalf("METADATA_REFRESH task rejected: %v", err)
	}

	t.Run("new book_metadata columns default without backfill", func(t *testing.T) {
		var locked bool
		var sources string
		var score *int16
		if err := pool.QueryRow(ctx,
			`SELECT tags_locked, field_sources::text, match_score FROM book_metadata WHERE book_id = $1`,
			bookID).Scan(&locked, &sources, &score); err != nil {
			t.Fatal(err)
		}
		if locked || sources != "{}" || score != nil {
			t.Fatalf("defaults = (%v, %q, %v), want (false, \"{}\", nil)", locked, sources, score)
		}
	})

	t.Run("match_score is bounded", func(t *testing.T) {
		for _, v := range []int{0, 100} {
			if _, err := pool.Exec(ctx,
				`UPDATE book_metadata SET match_score = $2 WHERE book_id = $1`, bookID, v); err != nil {
				t.Errorf("match_score %d rejected: %v", v, err)
			}
		}
		for _, v := range []int{-1, 101} {
			if _, err := pool.Exec(ctx,
				`UPDATE book_metadata SET match_score = $2 WHERE book_id = $1`, bookID, v); err == nil {
				t.Errorf("match_score %d must be refused", v)
			}
		}
	})

	t.Run("tags are case-insensitively unique", func(t *testing.T) {
		var tagID int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO tags (name) VALUES ('To-Read') RETURNING id`).Scan(&tagID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO tags (name) VALUES ('to-read')`); err == nil {
			t.Fatal("a differently-cased tag must collide")
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO book_tags (book_id, tag_id) VALUES ($1, $2)`, bookID, tagID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO book_tags (book_id, tag_id) VALUES ($1, $2)`, bookID, tagID); err == nil {
			t.Fatal("a book must not carry the same tag twice")
		}
	})

	t.Run("external id provider is checked", func(t *testing.T) {
		for _, p := range []string{"openlibrary", "googlebooks"} {
			if _, err := pool.Exec(ctx,
				`INSERT INTO book_external_ids (book_id, provider, external_id) VALUES ($1, $2, 'x')`,
				bookID, p); err != nil {
				t.Errorf("provider %s rejected: %v", p, err)
			}
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO book_external_ids (book_id, provider, external_id) VALUES ($1, 'amazon', 'x')`,
			bookID); err == nil {
			t.Fatal("an unknown provider must be refused")
		}
	})

	t.Run("one pending proposal per book", func(t *testing.T) {
		insert := func(score int) error {
			_, err := pool.Exec(ctx,
				`INSERT INTO metadata_proposals (book_id, task_id, provider, external_id, match_score, fields, expires_at)
				 VALUES ($1, 'refresh-1', 'openlibrary', 'OL1M', $2, '{}', now() + interval '30 days')`,
				bookID, score)
			return err
		}
		if err := insert(101); err == nil {
			t.Fatal("a proposal score over 100 must be refused")
		}
		if err := insert(80); err != nil {
			t.Fatalf("valid proposal rejected: %v", err)
		}
		if err := insert(90); err == nil {
			t.Fatal("a second pending proposal for the same book must be refused")
		}
	})

	t.Run("refresh item outcome is checked", func(t *testing.T) {
		var outcome string
		if err := pool.QueryRow(ctx,
			`INSERT INTO metadata_refresh_items (task_id, book_id) VALUES ('refresh-1', $1) RETURNING outcome`,
			bookID).Scan(&outcome); err != nil {
			t.Fatal(err)
		}
		if outcome != "PENDING" {
			t.Fatalf("default outcome = %q, want PENDING", outcome)
		}
		for _, o := range []string{"APPLIED", "PROPOSED", "UNCHANGED", "SKIPPED_LOCKED",
			"NO_MATCH", "PROVIDER_UNAVAILABLE", "FAILED"} {
			if _, err := pool.Exec(ctx,
				`UPDATE metadata_refresh_items SET outcome = $2 WHERE book_id = $1`, bookID, o); err != nil {
				t.Errorf("outcome %s rejected: %v", o, err)
			}
		}
		if _, err := pool.Exec(ctx,
			`UPDATE metadata_refresh_items SET outcome = 'DONE' WHERE book_id = $1`, bookID); err == nil {
			t.Fatal("an unknown outcome must be refused")
		}
	})

	t.Run("deleting the task keeps the proposal and drops the ledger", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `DELETE FROM tasks WHERE id = 'refresh-1'`); err != nil {
			t.Fatal(err)
		}
		var taskID *string
		if err := pool.QueryRow(ctx,
			`SELECT task_id FROM metadata_proposals WHERE book_id = $1`, bookID).Scan(&taskID); err != nil {
			t.Fatalf("proposal must survive its task: %v", err)
		}
		if taskID != nil {
			t.Fatalf("proposal task_id = %q, want NULL", *taskID)
		}
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT count(*) FROM metadata_refresh_items WHERE task_id = 'refresh-1'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%d ledger rows survived task deletion", n)
		}
	})

	t.Run("deleting the book cascades", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `DELETE FROM books WHERE id = $1`, bookID); err != nil {
			t.Fatal(err)
		}
		for _, tbl := range []string{"book_tags", "book_external_ids", "metadata_proposals"} {
			var n int
			if err := pool.QueryRow(ctx,
				`SELECT count(*) FROM `+tbl+` WHERE book_id = $1`, bookID).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatalf("%d %s rows survived book deletion", n, tbl)
			}
		}
		// The tag itself is shared vocabulary and outlives the book.
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM tags`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("tags count = %d, want 1", n)
		}
	})
}

// 00013: the duplicate-hiding columns exist, default to NULL, and the
// dismissals table is present.
func TestSchemaBookDuplicatesColumns(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	libID := insertLibrary(t, pool, "Dups")
	bookID := insertBook(t, pool, libID)

	var dupOf *int64
	var hiddenAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT duplicate_of, duplicate_hidden_at FROM books WHERE id = $1`, bookID).
		Scan(&dupOf, &hiddenAt); err != nil {
		t.Fatal(err)
	}
	if dupOf != nil || hiddenAt != nil {
		t.Errorf("new book has duplicate_of=%v hidden_at=%v, want NULL", dupOf, hiddenAt)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM book_duplicate_dismissals`).Scan(&n); err != nil {
		t.Fatal(err)
	}
}
