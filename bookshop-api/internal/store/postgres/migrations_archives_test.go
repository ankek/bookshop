package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// Migration 00012 (ZIP archive support) tests, written test-first (T001): they
// fail until 00012_archives.sql exists. Covered: FR-001, FR-002, FR-003, FR-005,
// SC-009, NFR-012. See specs/005-zip-archive-support/data-model.md ("Down").

const archMigLibPrefix = "arch-mig-"

type archMigEnv struct {
	ctx context.Context
	db  *sql.DB
	// lib1 holds the seeded loose rows; lib2 is a second, empty library.
	lib1, lib2 int64
	// books seeded at 00011, in seed order.
	books []int64
}

// newArchMigEnv puts the shared test database at version 00011, seeds one
// library pair, three books and three loose book_files rows, and registers
// cleanup that removes the seed and leaves the database fully migrated.
func newArchMigEnv(t *testing.T) *archMigEnv {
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
		// Cascades to books, book_files and library_archives at every version.
		if _, err := db.ExecContext(context.Background(),
			`DELETE FROM libraries WHERE name LIKE $1`, archMigLibPrefix+"%"); err != nil {
			t.Errorf("purge seeded libraries: %v", err)
		}
	}

	// Make sure the tables exist, remove leftovers (so a Down guard cannot trip
	// on them), then step back to exactly 00011.
	if err := goose.UpToContext(ctx, db, "migrations", 11); err != nil {
		t.Fatalf("up to 00011: %v", err)
	}
	purge()
	if err := goose.DownToContext(ctx, db, "migrations", 11); err != nil {
		t.Fatalf("down to 00011: %v", err)
	}

	// Registered after the purge so it runs first in LIFO order: remove the
	// seed, then restore the latest schema for the rest of the package.
	t.Cleanup(func() {
		purge()
		if err := goose.UpContext(context.Background(), db, "migrations"); err != nil {
			t.Errorf("restore latest schema: %v", err)
		}
	})

	e := &archMigEnv{ctx: ctx, db: db}
	e.lib1 = e.insertLibrary(t, archMigLibPrefix+"one")
	e.lib2 = e.insertLibrary(t, archMigLibPrefix+"two")
	for i, sub := range []string{"seed/a.epub", "seed/b.pdf", "seed/c.epub"} {
		var bookID int64
		if err := db.QueryRowContext(ctx,
			`INSERT INTO books (library_id) VALUES ($1) RETURNING id`, e.lib1).Scan(&bookID); err != nil {
			t.Fatalf("seed book %d: %v", i, err)
		}
		e.books = append(e.books, bookID)
		ft := "EPUB"
		if strings.HasSuffix(sub, ".pdf") {
			ft = "PDF"
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, size_bytes)
			VALUES ($1, $2, $3, $4, $5)`, bookID, sub, sub[strings.LastIndex(sub, "/")+1:], ft, 100+i); err != nil {
			t.Fatalf("seed loose file %s: %v", sub, err)
		}
	}
	return e
}

func (e *archMigEnv) insertLibrary(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRowContext(e.ctx,
		`INSERT INTO libraries (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatalf("insert library %s: %v", name, err)
	}
	return id
}

func (e *archMigEnv) upTo12(t *testing.T) {
	t.Helper()
	if err := goose.UpToContext(e.ctx, e.db, "migrations", 12); err != nil {
		t.Fatalf("apply 00012: %v", err)
	}
}

func (e *archMigEnv) newBook(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRowContext(e.ctx,
		`INSERT INTO books (library_id) VALUES ($1) RETURNING id`, e.lib2).Scan(&id); err != nil {
		t.Fatalf("insert book: %v", err)
	}
	return id
}

// insertFile inserts a book_files row; entry == nil is a loose file.
func (e *archMigEnv) insertFile(bookID int64, sub string, entry *string) error {
	_, err := e.db.ExecContext(e.ctx, `INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, archive_entry)
		VALUES ($1, $2, 'f', 'EPUB', $3)`, bookID, sub, entry)
	return err
}

func (e *archMigEnv) mustInsertFile(t *testing.T, bookID int64, sub string, entry *string) {
	t.Helper()
	if err := e.insertFile(bookID, sub, entry); err != nil {
		t.Fatalf("insert (%q, %v): %v", sub, deref(entry), err)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

//go:fix inline
func strp(s string) *string { return new(s) }

func (e *archMigEnv) exists(t *testing.T, q string, args ...any) bool {
	t.Helper()
	var ok bool
	if err := e.db.QueryRowContext(e.ctx, `SELECT EXISTS (`+q+`)`, args...).Scan(&ok); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return ok
}

func (e *archMigEnv) constraintExists(t *testing.T, table, name string) bool {
	t.Helper()
	return e.exists(t, `SELECT 1 FROM pg_constraint
		WHERE conrelid = ('public.' || $1)::regclass AND conname = $2`, table, name)
}

func (e *archMigEnv) indexDef(t *testing.T, name string) string {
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

func (e *archMigEnv) seedRows(t *testing.T) string {
	t.Helper()
	// Scoped to the seeded library: other tests share the DB and may leave rows.
	rows, err := e.db.QueryContext(e.ctx, `SELECT bf.id, bf.book_id, bf.file_sub_path
		FROM book_files bf JOIN books b ON b.id = bf.book_id
		WHERE b.library_id = $1 ORDER BY bf.id`, e.lib1)
	if err != nil {
		t.Fatalf("read book_files: %v", err)
	}
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		var id, bid int64
		var sub string
		if err := rows.Scan(&id, &bid, &sub); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, "%d|%d|%s\n", id, bid, sub)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

// wantPgError asserts err is a Postgres error with the given SQLSTATE and
// constraint (or unique index) name.
func wantPgError(t *testing.T, what string, err error, code, constraint string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: accepted, want rejection (%s %s)", what, code, constraint)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("%s: error is not a Postgres error: %v", what, err)
	}
	if pgErr.Code != code || pgErr.ConstraintName != constraint {
		t.Fatalf("%s: got %s on %q, want %s on %q (%v)", what, pgErr.Code, pgErr.ConstraintName, code, constraint, err)
	}
}

const (
	pgCheckViolation  = "23514"
	pgUniqueViolation = "23505"
)

// (a), (b), (c): the baseline constraint is replaced by two partial unique
// indexes, and existing data is untouched with the safe defaults (FR-001,
// FR-003, FR-005, SC-009).
func TestMigrationArchivesUpPreservesData(t *testing.T) {
	e := newArchMigEnv(t)

	// (a) The baseline's implicit constraint name is what the migration drops;
	// a renamed baseline constraint must fail here, not leave two rules.
	if !e.constraintExists(t, "book_files", "book_files_file_sub_path_key") {
		t.Fatal("baseline constraint book_files_file_sub_path_key missing at 00011")
	}
	before := e.seedRows(t)
	if strings.Count(before, "\n") != 3 {
		t.Fatalf("seed rows = %q, want 3", before)
	}

	e.upTo12(t)

	if e.constraintExists(t, "book_files", "book_files_file_sub_path_key") {
		t.Error("book_files_file_sub_path_key still exists after 00012")
	}

	// (b) Partial unique indexes.
	loose := e.indexDef(t, "book_files_loose_key")
	if !strings.Contains(loose, "UNIQUE INDEX") || !strings.Contains(loose, "(file_sub_path)") ||
		!strings.Contains(loose, "archive_entry IS NULL") {
		t.Errorf("book_files_loose_key = %q, want a partial unique index on (file_sub_path) WHERE archive_entry IS NULL", loose)
	}
	entry := e.indexDef(t, "book_files_entry_key")
	if !strings.Contains(entry, "UNIQUE INDEX") || !strings.Contains(entry, "(file_sub_path, archive_entry)") ||
		!strings.Contains(entry, "archive_entry IS NOT NULL") {
		t.Errorf("book_files_entry_key = %q, want a partial unique index on (file_sub_path, archive_entry) WHERE archive_entry IS NOT NULL", entry)
	}

	// (c) Existing rows: untouched, ids and counts unchanged, archive_entry NULL.
	if after := e.seedRows(t); after != before {
		t.Errorf("book_files rows changed by 00012\n--- before\n%s--- after\n%s", before, after)
	}
	var nonNull int
	if err := e.db.QueryRowContext(e.ctx,
		`SELECT count(*) FROM book_files WHERE archive_entry IS NOT NULL`).Scan(&nonNull); err != nil {
		t.Fatalf("count archive_entry: %v", err)
	}
	if nonNull != 0 {
		t.Errorf("%d existing rows have archive_entry set, want 0", nonNull)
	}
	var libs, scanOn int
	if err := e.db.QueryRowContext(e.ctx, `SELECT count(*), count(*) FILTER (WHERE scan_archives)
		FROM libraries`).Scan(&libs, &scanOn); err != nil {
		t.Fatalf("read libraries.scan_archives: %v", err)
	}
	if libs < 2 || scanOn != 0 {
		t.Errorf("libraries = %d, with scan_archives = %d; want every library false", libs, scanOn)
	}
	var books int
	if err := e.db.QueryRowContext(e.ctx, `SELECT count(*) FROM books WHERE library_id = $1`, e.lib1).Scan(&books); err != nil {
		t.Fatal(err)
	}
	if books != len(e.books) {
		t.Errorf("books in seeded library = %d, want %d", books, len(e.books))
	}
}

// (d): the archive_entry CHECK.
func TestMigrationArchivesEntryCheck(t *testing.T) {
	e := newArchMigEnv(t)
	e.upTo12(t)
	bid := e.newBook(t)

	long := strings.Repeat("a", 1025)
	for _, tc := range []struct{ name, entry string }{
		{"empty", ""},
		{"leading slash", "/a.epub"},
		{"backslash", `dir\a.epub`},
		{"1025 bytes", long},
	} {
		err := e.insertFile(bid, "check/z.zip", new(tc.entry))
		wantPgError(t, "entry "+tc.name, err, pgCheckViolation, "book_files_archive_entry_check")
	}

	// Boundary and ordinary values are accepted: exactly 1024 bytes, and a
	// multi-byte name that is short in characters but long in bytes is judged
	// by octet_length.
	e.mustInsertFile(t, bid, "check/z.zip", new(strings.Repeat("a", 1024)))
	e.mustInsertFile(t, bid, "check/z.zip", new("dir/book.epub"))
	if err := e.insertFile(bid, "check/z.zip", new(strings.Repeat("я", 513))); err == nil {
		t.Error("513 two-byte characters (1026 bytes) accepted, want rejection")
	}
}

// (e): the uniqueness rules.
func TestMigrationArchivesUniqueness(t *testing.T) {
	e := newArchMigEnv(t)
	e.upTo12(t)
	bid := e.newBook(t)

	// Two loose rows with one path are rejected (the seed already has seed/a.epub).
	wantPgError(t, "duplicate loose path", e.insertFile(bid, "seed/a.epub", nil),
		pgUniqueViolation, "book_files_loose_key")

	// A loose row plus an entry row with the same path is allowed.
	e.mustInsertFile(t, bid, "seed/a.epub", new("inner.epub"))

	// A duplicate (zip, entry) is rejected.
	wantPgError(t, "duplicate (zip, entry)", e.insertFile(bid, "seed/a.epub", new("inner.epub")),
		pgUniqueViolation, "book_files_entry_key")

	// Another entry in the same zip is allowed, and one entry name in two zips is allowed.
	e.mustInsertFile(t, bid, "seed/a.epub", new("other.epub"))
	e.mustInsertFile(t, bid, "zips/one.zip", new("shared.epub"))
	e.mustInsertFile(t, bid, "zips/two.zip", new("shared.epub"))

	// A loose row can still be added next to entries of a different zip.
	e.mustInsertFile(t, bid, "zips/loose.epub", nil)
	wantPgError(t, "duplicate loose path after entries", e.insertFile(bid, "zips/loose.epub", nil),
		pgUniqueViolation, "book_files_loose_key")
}

// (f): library_archives and its CHECK constraints and partial index.
func TestMigrationArchivesLibraryArchivesChecks(t *testing.T) {
	e := newArchMigEnv(t)
	e.upTo12(t)

	if !e.exists(t, `SELECT 1 FROM information_schema.tables
		WHERE table_schema = 'public' AND table_name = 'library_archives'`) {
		t.Fatal("table library_archives missing after 00012")
	}
	for _, name := range []string{
		"library_archives_kind_check", "library_archives_status_check",
		"library_archives_error_code_check", "library_archives_status_code_check",
	} {
		if !e.constraintExists(t, "library_archives", name) {
			t.Errorf("constraint %s missing", name)
		}
	}
	idx := e.indexDef(t, "library_archives_problem_idx")
	if idx == "" {
		t.Fatal("index library_archives_problem_idx missing")
	}
	for _, frag := range []string{"(library_id, sub_path)", "status", "skipped_count", "encrypted_count"} {
		if !strings.Contains(idx, frag) {
			t.Errorf("library_archives_problem_idx = %q, want it to contain %q", idx, frag)
		}
	}

	ins := func(sub, kind, status string, code any) error {
		_, err := e.db.ExecContext(e.ctx, `INSERT INTO library_archives
			(library_id, sub_path, size_bytes, modified_at, kind, status, error_code)
			VALUES ($1, $2, 1, now(), $3, $4, $5)`, e.lib2, sub, kind, status, code)
		return err
	}

	// Defaults and the happy paths.
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO library_archives (library_id, sub_path, size_bytes, modified_at)
		VALUES ($1, 'defaults.zip', 1, now())`, e.lib2); err != nil {
		t.Fatalf("insert with defaults: %v", err)
	}
	var kind, status string
	var code sql.NullString
	var entries, skipped, enc int
	var sig string
	if err := e.db.QueryRowContext(e.ctx, `SELECT kind, status, error_code, entry_count, skipped_count,
		encrypted_count, index_signature FROM library_archives WHERE sub_path = 'defaults.zip'`).
		Scan(&kind, &status, &code, &entries, &skipped, &enc, &sig); err != nil {
		t.Fatal(err)
	}
	if kind != "CONTAINER" || status != "OK" || code.Valid || entries != 0 || skipped != 0 || enc != 0 || sig != "" {
		t.Errorf("defaults = %s %s %v %d %d %d %q", kind, status, code, entries, skipped, enc, sig)
	}
	if err := ins("comic.zip", "COMIC", "OK", nil); err != nil {
		t.Fatalf("COMIC/OK: %v", err)
	}
	for i, c := range []string{"CORRUPT", "TOO_MANY_ENTRIES", "TIMEOUT", "IO_ERROR"} {
		if err := ins(fmt.Sprintf("bad%d.zip", i), "CONTAINER", "UNREADABLE", c); err != nil {
			t.Fatalf("UNREADABLE/%s: %v", c, err)
		}
	}

	// Rejections.
	wantPgError(t, "unknown kind", ins("k.zip", "OTHER", "OK", nil), pgCheckViolation, "library_archives_kind_check")
	wantPgError(t, "unknown status", ins("s.zip", "CONTAINER", "BROKEN", nil), pgCheckViolation, "library_archives_status_check")
	wantPgError(t, "unknown error code", ins("c.zip", "CONTAINER", "UNREADABLE", "NOPE"), pgCheckViolation, "library_archives_error_code_check")
	// (status = 'OK') = (error_code IS NULL), both ways.
	wantPgError(t, "OK with an error code", ins("ok-code.zip", "CONTAINER", "OK", "CORRUPT"), pgCheckViolation, "library_archives_status_code_check")
	wantPgError(t, "UNREADABLE without an error code", ins("un-nocode.zip", "CONTAINER", "UNREADABLE", nil), pgCheckViolation, "library_archives_status_code_check")

	// Primary key is (library_id, sub_path); deleting the library cascades.
	if err := ins("comic.zip", "COMIC", "OK", nil); err == nil {
		t.Error("duplicate (library_id, sub_path) accepted")
	}
	if _, err := e.db.ExecContext(e.ctx, `DELETE FROM libraries WHERE id = $1`, e.lib2); err != nil {
		t.Fatalf("delete library: %v", err)
	}
	if e.exists(t, `SELECT 1 FROM library_archives WHERE library_id = $1`, e.lib2) {
		t.Error("library_archives rows survived deleting their library")
	}
}

// (g): both ON CONFLICT forms work and a lookup by file_sub_path uses an index.
func TestMigrationArchivesUpsertTargets(t *testing.T) {
	e := newArchMigEnv(t)
	e.upTo12(t)
	bid := e.newBook(t)

	loose := `INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, size_bytes)
		VALUES ($1, $2, 'f', 'EPUB', $3)
		ON CONFLICT (file_sub_path) WHERE archive_entry IS NULL DO UPDATE SET size_bytes = EXCLUDED.size_bytes`
	for _, size := range []int64{1, 2} {
		if _, err := e.db.ExecContext(e.ctx, loose, bid, "upsert/loose.epub", size); err != nil {
			t.Fatalf("loose upsert (size %d): %v", size, err)
		}
	}
	var n int
	var size int64
	if err := e.db.QueryRowContext(e.ctx, `SELECT count(*), max(size_bytes) FROM book_files
		WHERE file_sub_path = 'upsert/loose.epub'`).Scan(&n, &size); err != nil {
		t.Fatal(err)
	}
	if n != 1 || size != 2 {
		t.Errorf("loose upsert left %d rows with size %d, want 1 row of size 2", n, size)
	}

	entry := `INSERT INTO book_files (book_id, file_sub_path, file_name, file_type, size_bytes, archive_entry)
		VALUES ($1, $2, 'f', 'EPUB', $3, $4)
		ON CONFLICT (file_sub_path, archive_entry) WHERE archive_entry IS NOT NULL DO UPDATE SET size_bytes = EXCLUDED.size_bytes`
	for _, size := range []int64{10, 20} {
		if _, err := e.db.ExecContext(e.ctx, entry, bid, "upsert/z.zip", size, "in/a.epub"); err != nil {
			t.Fatalf("entry upsert (size %d): %v", size, err)
		}
	}
	if err := e.db.QueryRowContext(e.ctx, `SELECT count(*), max(size_bytes) FROM book_files
		WHERE file_sub_path = 'upsert/z.zip' AND archive_entry = 'in/a.epub'`).Scan(&n, &size); err != nil {
		t.Fatal(err)
	}
	if n != 1 || size != 20 {
		t.Errorf("entry upsert left %d rows with size %d, want 1 row of size 20", n, size)
	}

	// A lookup by file_sub_path must be index-backed (the baseline constraint's
	// index is gone, so the partial/other indexes have to serve it). Sequential
	// scans are disabled on one connection so a tiny table cannot excuse a
	// missing index.
	conn, err := e.db.Conn(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(e.ctx, `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`EXPLAIN SELECT id FROM book_files WHERE file_sub_path = 'upsert/loose.epub' AND archive_entry IS NULL`,
		`EXPLAIN SELECT id FROM book_files WHERE file_sub_path = 'upsert/z.zip'`,
	} {
		rows, err := conn.QueryContext(e.ctx, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		rows.Close()
		if strings.Contains(plan.String(), "Seq Scan") || !strings.Contains(plan.String(), "Index") {
			t.Errorf("%s\nplan does not use an index:\n%s", q, plan.String())
		}
	}
}

// (h): Down refuses, with a clear error and no change, once an entry row exists.
func TestMigrationArchivesDownRefusesWithEntries(t *testing.T) {
	e := newArchMigEnv(t)
	e.upTo12(t)
	bid := e.newBook(t)
	e.mustInsertFile(t, bid, "down/z.zip", new("in/a.epub"))
	e.mustInsertFile(t, bid, "down/z.zip", new("in/b.epub"))
	at12 := schemaSnapshot(t, e.ctx, e.db)
	rowsBefore := e.seedRows(t)

	err := goose.DownToContext(e.ctx, e.db, "migrations", 11)
	if err == nil {
		t.Fatal("Down succeeded with archive entry rows present, want a refusal")
	}
	if !strings.Contains(err.Error(), "00012 down refused") || !strings.Contains(err.Error(), "archive entry rows") {
		t.Errorf("Down error = %q, want it to say \"00012 down refused\" and mention archive entry rows", err)
	}

	// Nothing changed: schema, version, rows.
	if got := schemaSnapshot(t, e.ctx, e.db); got != at12 {
		t.Errorf("schema changed by a refused Down\n--- before\n%s\n--- after\n%s", at12, got)
	}
	if v, verr := goose.GetDBVersionContext(e.ctx, e.db); verr != nil || v != 12 {
		t.Errorf("db version after refused Down = %d (%v), want 12", v, verr)
	}
	if got := e.seedRows(t); got != rowsBefore {
		t.Errorf("book_files rows changed by a refused Down\n--- before\n%s--- after\n%s", rowsBefore, got)
	}
	var entries int
	if err := e.db.QueryRowContext(e.ctx,
		`SELECT count(*) FROM book_files WHERE archive_entry IS NOT NULL`).Scan(&entries); err != nil {
		t.Fatalf("archive_entry column unreadable after refused Down: %v", err)
	}
	if entries != 2 {
		t.Errorf("entry rows after refused Down = %d, want 2", entries)
	}
}

// (h): Down on a loose-only database restores the 00011 schema (including the
// original constraint name), and Up after Down works.
func TestMigrationArchivesDownRestoresAndUpAgain(t *testing.T) {
	e := newArchMigEnv(t)
	at11 := schemaSnapshot(t, e.ctx, e.db)
	rowsBefore := e.seedRows(t)

	e.upTo12(t)
	at12 := schemaSnapshot(t, e.ctx, e.db)
	if at12 == at11 {
		t.Fatal("schema at 00012 equals schema at 00011")
	}
	// An archive row and a loose row added at 00012 must not block Down.
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO library_archives (library_id, sub_path, size_bytes, modified_at)
		VALUES ($1, 'x.zip', 1, now())`, e.lib2); err != nil {
		t.Fatal(err)
	}

	if err := goose.DownToContext(e.ctx, e.db, "migrations", 11); err != nil {
		t.Fatalf("Down on a loose-only database: %v", err)
	}
	if !e.constraintExists(t, "book_files", "book_files_file_sub_path_key") {
		t.Error("book_files_file_sub_path_key not restored under its original name")
	}
	var contype string
	if err := e.db.QueryRowContext(e.ctx, `SELECT contype::text FROM pg_constraint
		WHERE conrelid = 'public.book_files'::regclass AND conname = 'book_files_file_sub_path_key'`).Scan(&contype); err != nil || contype != "u" {
		t.Errorf("restored constraint type = %q (%v), want unique", contype, err)
	}
	if got := schemaSnapshot(t, e.ctx, e.db); got != at11 {
		t.Errorf("Down does not restore the 00011 schema\n--- at 00011\n%s\n--- after down\n%s", at11, got)
	}
	if got := e.seedRows(t); got != rowsBefore {
		t.Errorf("loose rows changed by Down\n--- before\n%s--- after\n%s", rowsBefore, got)
	}

	e.upTo12(t)
	if got := schemaSnapshot(t, e.ctx, e.db); got != at12 {
		t.Errorf("Up after Down differs from the first Up\n--- first\n%s\n--- second\n%s", at12, got)
	}
}
