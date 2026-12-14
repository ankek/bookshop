package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// Migration 00013 (hide duplicate books) tests, written test-first (T001): they
// fail until 00013_book_duplicates.sql exists. Covered: FR-001, FR-002, FR-003,
// FR-004, NFR-012. See specs/006-hide-duplicate-books/data-model.md ("Down").

const (
	dupMigLibPrefix  = "dup-mig-"
	dupMigUserPrefix = "dup-mig-user-"
	dupActiveIdx     = "books_library_active_idx"
)

type dupMigEnv struct {
	ctx context.Context
	db  *sql.DB
	// lib1 holds the seed; lib2 is a second library used by bulk and decoy rows.
	lib1, lib2 int64
	userID     int64
	// books seeded at 00012, in seed order.
	books []int64
}

// newDupMigEnv puts the shared test database at version 00012, seeds two
// libraries, a user, three books with metadata, files and a reading status, and
// registers cleanup that removes the seed and leaves the database fully migrated.
func newDupMigEnv(t *testing.T) *dupMigEnv {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run scripts/test-db.sh to start one")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)

	pool, err := Connect(ctx, Options{URL: url, MaxConns: 2, MinConns: 1})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })

	purge := func() {
		// Cascades to books, book_files, user_book_status and dismissals.
		if _, err := db.ExecContext(context.Background(),
			`DELETE FROM libraries WHERE name LIKE $1`, dupMigLibPrefix+"%"); err != nil {
			t.Errorf("purge seeded libraries: %v", err)
		}
		if _, err := db.ExecContext(context.Background(),
			`DELETE FROM users WHERE username LIKE $1`, dupMigUserPrefix+"%"); err != nil {
			t.Errorf("purge seeded users: %v", err)
		}
	}

	// Make sure the tables exist, remove leftovers (so the Down guard of 00013
	// cannot trip on them), then step to exactly 00012.
	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		t.Fatalf("up to latest: %v", err)
	}
	purge()
	if err := goose.DownToContext(ctx, db, "migrations", 12); err != nil {
		t.Fatalf("down to 00012: %v", err)
	}

	// Registered after the purge so it runs first in LIFO order: remove the
	// seed, then restore the latest schema for the rest of the package.
	t.Cleanup(func() {
		purge()
		if err := goose.UpContext(context.Background(), db, "migrations"); err != nil {
			t.Errorf("restore latest schema: %v", err)
		}
	})

	e := &dupMigEnv{ctx: ctx, db: db}
	e.lib1 = e.insertLibrary(t, dupMigLibPrefix+"one")
	e.lib2 = e.insertLibrary(t, dupMigLibPrefix+"two")
	if err := db.QueryRowContext(ctx, `INSERT INTO users (username, password_hash) VALUES ($1, 'x') RETURNING id`,
		dupMigUserPrefix+"reader").Scan(&e.userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	for i, sub := range []string{"seed/a.epub", "seed/b.epub", "seed/c.pdf"} {
		id := e.insertBook(t, e.lib1, "Seed "+string(rune('A'+i)))
		e.books = append(e.books, id)
		ft := "EPUB"
		if strings.HasSuffix(sub, ".pdf") {
			ft = "PDF"
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, size_bytes)
			VALUES ($1, $2, $3, $4, 100)`, id, sub, sub[strings.LastIndex(sub, "/")+1:], ft); err != nil {
			t.Fatalf("seed file %s: %v", sub, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO user_book_status (user_id, book_id, status) VALUES ($1, $2, 'READING')`,
		e.userID, e.books[0]); err != nil {
		t.Fatalf("seed reading status: %v", err)
	}
	return e
}

func (e *dupMigEnv) insertLibrary(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRowContext(e.ctx,
		`INSERT INTO libraries (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatalf("insert library %s: %v", name, err)
	}
	return id
}

func (e *dupMigEnv) insertBook(t *testing.T, libraryID int64, title string) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRowContext(e.ctx,
		`INSERT INTO books (library_id) VALUES ($1) RETURNING id`, libraryID).Scan(&id); err != nil {
		t.Fatalf("insert book: %v", err)
	}
	if _, err := e.db.ExecContext(e.ctx,
		`INSERT INTO book_metadata (book_id, title) VALUES ($1, $2)`, id, title); err != nil {
		t.Fatalf("insert metadata: %v", err)
	}
	return id
}

func (e *dupMigEnv) up(t *testing.T, version int64) {
	t.Helper()
	if err := goose.UpToContext(e.ctx, e.db, "migrations", version); err != nil {
		t.Fatalf("apply up to %05d: %v", version, err)
	}
	// goose treats a missing target version as a no-op, so check it was reached.
	if v, err := goose.GetDBVersionContext(e.ctx, e.db); err != nil || v != version {
		t.Fatalf("db version after up to %05d = %d (%v); is migrations/%05d_book_duplicates.sql present?", version, v, err, version)
	}
}

func (e *dupMigEnv) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := e.db.ExecContext(e.ctx, q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func (e *dupMigEnv) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.QueryRowContext(e.ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (e *dupMigEnv) indexDef(t *testing.T, name string) string {
	t.Helper()
	var def sql.NullString
	err := e.db.QueryRowContext(e.ctx,
		`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND indexname = $1`, name).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("indexdef %s: %v", name, err)
	}
	return def.String
}

// hide marks copy as hidden under keeper; it only works once 00013 is applied.
func (e *dupMigEnv) hide(t *testing.T, copyID, keeperID int64) {
	t.Helper()
	e.exec(t, `UPDATE books SET duplicate_of = $1, duplicate_hidden_at = now() WHERE id = $2`, keeperID, copyID)
}

// dismiss inserts the ordered dismissal pair of two book ids in lib1.
func (e *dupMigEnv) dismiss(a, b int64) error {
	if a > b {
		a, b = b, a
	}
	_, err := e.db.ExecContext(e.ctx,
		`INSERT INTO book_duplicate_dismissals (book_a, book_b, library_id) VALUES ($1, $2, $3)`, a, b, e.lib1)
	return err
}

// dupWantPgError asserts err is a Postgres error with the given SQLSTATE and,
// when constraint is not empty, constraint name.
func dupWantPgError(t *testing.T, what string, err error, code, constraint string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: accepted, want rejection (%s %s)", what, code, constraint)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("%s: error is not a Postgres error: %v", what, err)
	}
	if pgErr.Code != code || (constraint != "" && pgErr.ConstraintName != constraint) {
		t.Fatalf("%s: got %s on %q, want %s on %q (%v)", what, pgErr.Code, pgErr.ConstraintName, code, constraint, err)
	}
}

const pgCheckViolationDup = "23514"

// (a): Up adds the columns and table with no backfill, and leaves the seed alone.
func TestMigrationDuplicatesUpNoBackfill(t *testing.T) {
	e := newDupMigEnv(t)
	books := e.count(t, `SELECT count(*) FROM books WHERE library_id = $1`, e.lib1)
	files := e.count(t, `SELECT count(*) FROM book_files bf JOIN books b ON b.id = bf.book_id WHERE b.library_id = $1`, e.lib1)
	if books != 3 || files != 3 {
		t.Fatalf("seed at 00012 = %d books, %d files; want 3 and 3", books, files)
	}

	e.up(t, 13)

	if n := e.count(t, `SELECT count(*) FROM books WHERE duplicate_of IS NOT NULL OR duplicate_hidden_at IS NOT NULL`); n != 0 {
		t.Errorf("%d books have duplicate_of or duplicate_hidden_at set after 00013, want 0 (no backfill)", n)
	}
	if n := e.count(t, `SELECT count(*) FROM book_duplicate_dismissals`); n != 0 {
		t.Errorf("%d dismissal rows after 00013, want 0", n)
	}
	if got := e.count(t, `SELECT count(*) FROM books WHERE library_id = $1`, e.lib1); got != books {
		t.Errorf("books in seeded library = %d, want %d", got, books)
	}
	if got := e.count(t, `SELECT count(*) FROM book_files bf JOIN books b ON b.id = bf.book_id WHERE b.library_id = $1`, e.lib1); got != files {
		t.Errorf("book_files in seeded library = %d, want %d", got, files)
	}
	if got := e.count(t, `SELECT count(*) FROM user_book_status WHERE user_id = $1 AND status = 'READING'`, e.userID); got != 1 {
		t.Errorf("reading statuses = %d, want 1", got)
	}
}

// (b): a book cannot be its own keeper.
func TestMigrationDuplicatesNotSelfCheck(t *testing.T) {
	e := newDupMigEnv(t)
	e.up(t, 13)

	_, err := e.db.ExecContext(e.ctx, `UPDATE books SET duplicate_of = id WHERE id = $1`, e.books[0])
	dupWantPgError(t, "update duplicate_of = id", err, pgCheckViolationDup, "books_duplicate_of_not_self")

	_, err = e.db.ExecContext(e.ctx,
		`INSERT INTO books (id, library_id, duplicate_of) OVERRIDING SYSTEM VALUE VALUES (987654321, $1, 987654321)`, e.lib1)
	dupWantPgError(t, "insert duplicate_of = id", err, pgCheckViolationDup, "books_duplicate_of_not_self")

	// A different keeper in the same library is accepted.
	e.hide(t, e.books[1], e.books[0])
}

// (c): dismissal pairs are stored ordered, once.
func TestMigrationDuplicatesDismissalOrderCheck(t *testing.T) {
	e := newDupMigEnv(t)
	e.up(t, 13)
	a, b := e.books[0], e.books[1]

	dupWantPgError(t, "book_a = book_b", e.dismissRaw(a, a), pgCheckViolationDup, "")
	dupWantPgError(t, "book_a > book_b", e.dismissRaw(b, a), pgCheckViolationDup, "")

	if err := e.dismiss(a, b); err != nil {
		t.Fatalf("ordered pair rejected: %v", err)
	}
	if err := e.dismiss(a, b); err == nil {
		t.Error("duplicate pair accepted, want a primary key violation")
	}
}

// dismissRaw inserts the pair exactly as given, without ordering it.
func (e *dupMigEnv) dismissRaw(a, b int64) error {
	_, err := e.db.ExecContext(e.ctx,
		`INSERT INTO book_duplicate_dismissals (book_a, book_b, library_id) VALUES ($1, $2, $3)`, a, b, e.lib1)
	return err
}

// (d): deleting a keeper releases its copies; deleting a book drops its dismissals.
func TestMigrationDuplicatesDeleteBehaviour(t *testing.T) {
	e := newDupMigEnv(t)
	e.up(t, 13)
	keeper, c1, c2 := e.books[0], e.books[1], e.books[2]
	e.hide(t, c1, keeper)
	e.hide(t, c2, keeper)
	if n := e.count(t, `SELECT count(*) FROM books WHERE duplicate_of = $1`, keeper); n != 2 {
		t.Fatalf("hidden copies = %d, want 2", n)
	}

	e.exec(t, `DELETE FROM books WHERE id = $1`, keeper)
	if n := e.count(t, `SELECT count(*) FROM books WHERE id = ANY($1) AND duplicate_of IS NULL`, []int64{c1, c2}); n != 2 {
		t.Errorf("copies with duplicate_of NULL after deleting the keeper = %d, want 2 (ON DELETE SET NULL)", n)
	}
	if n := e.count(t, `SELECT count(*) FROM books WHERE id = ANY($1)`, []int64{c1, c2}); n != 2 {
		t.Errorf("copies after deleting the keeper = %d, want 2 (the copies must survive)", n)
	}

	if err := e.dismiss(c1, c2); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	e.exec(t, `DELETE FROM books WHERE id = $1`, c2)
	if n := e.count(t, `SELECT count(*) FROM book_duplicate_dismissals WHERE book_a = $1 OR book_b = $1`, c1); n != 0 {
		t.Errorf("dismissals left after deleting one book = %d, want 0 (ON DELETE CASCADE)", n)
	}

	// Deleting the library cascades to its dismissals as well.
	x := e.insertBook(t, e.lib1, "X")
	y := e.insertBook(t, e.lib1, "Y")
	if err := e.dismiss(x, y); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `DELETE FROM libraries WHERE id = $1`, e.lib1)
	if n := e.count(t, `SELECT count(*) FROM book_duplicate_dismissals WHERE library_id = $1`, e.lib1); n != 0 {
		t.Errorf("dismissals left after deleting the library = %d, want 0", n)
	}
}

// (e): both partial indexes exist and the active-books index has the new predicate.
func TestMigrationDuplicatesIndexes(t *testing.T) {
	e := newDupMigEnv(t)
	if def := e.indexDef(t, dupActiveIdx); !strings.Contains(def, "WHERE (NOT deleted)") || strings.Contains(def, "duplicate_of") {
		t.Fatalf("%s at 00012 = %q, want the baseline predicate NOT deleted", dupActiveIdx, def)
	}
	e.up(t, 13)

	active := e.indexDef(t, dupActiveIdx)
	if !strings.Contains(active, "(library_id)") || !strings.Contains(active, "WHERE ((NOT deleted) AND (duplicate_of IS NULL))") {
		t.Errorf("%s = %q, want a partial index on (library_id) WHERE NOT deleted AND duplicate_of IS NULL", dupActiveIdx, active)
	}
	of := e.indexDef(t, "books_duplicate_of_idx")
	if !strings.Contains(of, "(duplicate_of)") || !strings.Contains(of, "WHERE (duplicate_of IS NOT NULL)") {
		t.Errorf("books_duplicate_of_idx = %q, want a partial index on (duplicate_of) WHERE duplicate_of IS NOT NULL", of)
	}
	if e.indexDef(t, "book_duplicate_dismissals_library_idx") == "" {
		t.Error("index book_duplicate_dismissals_library_idx missing")
	}
}

// (f): the shared list query still plans on books_library_active_idx once the
// predicate carries duplicate_of IS NULL (NFR-012).
func TestMigrationDuplicatesListQueryUsesActiveIndex(t *testing.T) {
	e := newDupMigEnv(t)
	e.up(t, 13)

	// 2 000 books in lib1 (a handful hidden), plus a decoy library so the
	// library filter is selective.
	e.exec(t, `WITH ins AS (
			INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, 2000) RETURNING id)
		INSERT INTO book_metadata (book_id, title) SELECT id, 'Bulk ' || id FROM ins`, e.lib1)
	e.exec(t, `WITH ins AS (
			INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, 2000) RETURNING id)
		INSERT INTO book_metadata (book_id, title) SELECT id, 'Decoy ' || id FROM ins`, e.lib2)
	e.exec(t, `UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now()
		WHERE id IN (SELECT id FROM books WHERE library_id = $1 AND id <> $2 ORDER BY id LIMIT 20)`, e.lib1, e.books[0])

	user := &domain.User{ID: e.userID, LibraryIDs: []int64{e.lib1}}
	_, idSQL, _, args := buildListSQL(user, BookFilter{}, "lower(m.title) ASC", 20, 0)
	// The list query carries the shared read predicate; spell it as the
	// migration's index predicate so the check does not depend on T007.
	if !strings.Contains(idSQL, "duplicate_of") {
		idSQL = strings.Replace(idSQL, "NOT b.deleted", "NOT b.deleted AND b.duplicate_of IS NULL", 1)
	}

	tx, err := e.db.BeginTx(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	for _, q := range []string{
		`SET LOCAL enable_seqscan = off`,
		`SET LOCAL enable_mergejoin = off`,
		`SET LOCAL enable_hashjoin = off`,
		// The title index is a valid ordered alternative on a small table.
		`DROP INDEX book_metadata_title_lower_idx`,
		`ANALYZE books`,
		`ANALYZE book_metadata`,
	} {
		if _, err := tx.ExecContext(e.ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	rows, err := tx.QueryContext(e.ctx, "EXPLAIN "+idSQL, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.String(), dupActiveIdx) {
		t.Errorf("list query plan does not use %s:\n%s", dupActiveIdx, plan.String())
	}
}

// (g): Down refuses while a hidden copy or a dismissal exists and changes
// nothing (A29).
func TestMigrationDuplicatesDownRefuses(t *testing.T) {
	e := newDupMigEnv(t)
	e.up(t, 13)
	e.hide(t, e.books[1], e.books[0])
	if err := e.dismiss(e.books[1], e.books[2]); err != nil {
		t.Fatal(err)
	}
	at13 := schemaSnapshot(t, e.ctx, e.db)

	refused := func(what string) {
		t.Helper()
		err := goose.DownToContext(e.ctx, e.db, "migrations", 12)
		if err == nil {
			t.Fatalf("Down succeeded %s, want a refusal", what)
		}
		if !strings.Contains(err.Error(), "00013 down refused") {
			t.Errorf("Down error %s = %q, want it to say \"00013 down refused\"", what, err)
		}
		if got := schemaSnapshot(t, e.ctx, e.db); got != at13 {
			t.Errorf("schema changed by a refused Down %s\n--- before\n%s\n--- after\n%s", what, at13, got)
		}
		if v, verr := goose.GetDBVersionContext(e.ctx, e.db); verr != nil || v != 13 {
			t.Errorf("db version after refused Down %s = %d (%v), want 13", what, v, verr)
		}
	}

	refused("with a hidden copy and a dismissal")
	if n := e.count(t, `SELECT count(*) FROM books WHERE duplicate_of = $1`, e.books[0]); n != 1 {
		t.Errorf("hidden copies after refused Down = %d, want 1", n)
	}
	if n := e.count(t, `SELECT count(*) FROM book_duplicate_dismissals`); n != 1 {
		t.Errorf("dismissals after refused Down = %d, want 1", n)
	}

	// Each condition refuses on its own.
	e.exec(t, `DELETE FROM book_duplicate_dismissals`)
	refused("with only a hidden copy")
	e.exec(t, `UPDATE books SET duplicate_of = NULL, duplicate_hidden_at = NULL WHERE id = $1`, e.books[1])
	if err := e.dismiss(e.books[1], e.books[2]); err != nil {
		t.Fatal(err)
	}
	refused("with only a dismissal")
}

// (g): Down on a clean database restores the 00012 schema, and Up after Down works.
func TestMigrationDuplicatesDownRestoresAndUpAgain(t *testing.T) {
	e := newDupMigEnv(t)
	at12 := schemaSnapshot(t, e.ctx, e.db)
	booksBefore := e.count(t, `SELECT count(*) FROM books WHERE library_id = $1`, e.lib1)

	e.up(t, 13)
	at13 := schemaSnapshot(t, e.ctx, e.db)
	if at13 == at12 {
		t.Fatal("schema at 00013 equals schema at 00012")
	}

	if err := goose.DownToContext(e.ctx, e.db, "migrations", 12); err != nil {
		t.Fatalf("Down on a clean database: %v", err)
	}
	if def := e.indexDef(t, dupActiveIdx); !strings.Contains(def, "WHERE (NOT deleted)") || strings.Contains(def, "duplicate_of") {
		t.Errorf("%s after Down = %q, want the old predicate NOT deleted", dupActiveIdx, def)
	}
	if got := schemaSnapshot(t, e.ctx, e.db); got != at12 {
		t.Errorf("Down does not restore the 00012 schema\n--- at 00012\n%s\n--- after down\n%s", at12, got)
	}
	if got := e.count(t, `SELECT count(*) FROM books WHERE library_id = $1`, e.lib1); got != booksBefore {
		t.Errorf("books changed by Down: %d, want %d", got, booksBefore)
	}

	e.up(t, 13)
	if got := schemaSnapshot(t, e.ctx, e.db); got != at13 {
		t.Errorf("Up after Down differs from the first Up\n--- first\n%s\n--- second\n%s", at13, got)
	}
}
