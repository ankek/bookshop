package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// WatchSnapshotCursor streams a library's indexed files ordered by
// file_sub_path in byte order (COLLATE "C"), one row at a time, so the poll
// watcher can merge-diff it against a sorted filesystem walk without ever
// holding the whole index in memory (T045, A21).
//
// A cursor holds one pooled connection inside a read-only transaction until
// Close. Use it from a single goroutine.
type WatchSnapshotCursor struct {
	tx   pgx.Tx
	rows pgx.Rows

	subPath string
	size    int64
	modUnix int64
	missing bool
	err     error
	done    bool
}

// watchRowsSQL is the watcher's view of a library, one row per watched path
// ($1 = library id): every loose book_files row (archive_entry IS NULL, soft-
// deleted books included) plus one row per CONTAINER zip taken from
// library_archives (size and mtime of the zip itself, whatever its entries or
// its status: an UNREADABLE zip has no entry rows but is still on disk). Entry
// rows are never emitted. A COMIC zip is represented by its loose CBX row, so
// its COMIC archive row is excluded to avoid emitting the path twice (A26).
const watchRowsSQL = `
	SELECT bf.file_sub_path AS sub_path, bf.size_bytes, bf.modified_at, bf.missing
	  FROM book_files bf JOIN books b ON b.id = bf.book_id
	 WHERE b.library_id = $1 AND bf.archive_entry IS NULL
	UNION ALL
	SELECT la.sub_path, la.size_bytes, la.modified_at, false
	  FROM library_archives la
	 WHERE la.library_id = $1 AND la.kind = 'CONTAINER'`

// OpenWatchSnapshot starts streaming (file_sub_path, size, mtime, missing) for
// every file recorded for the library, including files of soft-deleted books.
//
// The statement timeout is lifted for this transaction: the consumer walks a
// filesystem while the result set is open, which on a slow NAS can outlast the
// pool-wide timeout and would abort the stream mid-diff.
func (s *LibraryStore) OpenWatchSnapshot(ctx context.Context, libraryID int64) (*WatchSnapshotCursor, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("watch snapshot: begin: %w", err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = 0`); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("watch snapshot: timeout: %w", err)
	}
	rows, err := tx.Query(ctx,
		`SELECT sub_path, size_bytes, floor(extract(epoch FROM modified_at))::bigint, missing
		   FROM (`+watchRowsSQL+`) w
		  ORDER BY sub_path COLLATE "C"`, libraryID)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("watch snapshot: query: %w", err)
	}
	return &WatchSnapshotCursor{tx: tx, rows: rows}, nil
}

// Next advances to the next row, reporting false at the end or on error.
func (c *WatchSnapshotCursor) Next() bool {
	if c.done {
		return false
	}
	if !c.rows.Next() {
		c.done = true
		c.err = c.rows.Err()
		return false
	}
	if err := c.rows.Scan(&c.subPath, &c.size, &c.modUnix, &c.missing); err != nil {
		c.done, c.err = true, fmt.Errorf("watch snapshot: scan: %w", err)
		return false
	}
	return true
}

// SubPath is the current row's file_sub_path.
func (c *WatchSnapshotCursor) SubPath() string { return c.subPath }

// Size is the current row's size in bytes.
func (c *WatchSnapshotCursor) Size() int64 { return c.size }

// ModUnix is the current row's modification time in whole Unix seconds.
func (c *WatchSnapshotCursor) ModUnix() int64 { return c.modUnix }

// Missing reports whether the current row is flagged missing.
func (c *WatchSnapshotCursor) Missing() bool { return c.missing }

// Err returns the error that ended iteration, if any.
func (c *WatchSnapshotCursor) Err() error { return c.err }

// Close releases the connection. Safe to call more than once.
func (c *WatchSnapshotCursor) Close() error {
	if c.tx == nil {
		return nil
	}
	c.rows.Close()
	// Read-only: rollback is the cheap, correct end.
	err := c.tx.Rollback(context.Background())
	c.tx = nil
	return err
}

// KnownUnder returns the indexed, present (not missing) file sub-paths strictly
// under the directory sub-path subPrefix of the library, matching on "/"
// boundaries: "Inbox/Sub" matches "Inbox/Sub/a.epub" but neither
// "Inbox/Subway/a.epub" nor the file "Inbox/Sub" itself (A75).
//
// It is the watcher's ManagerConfig.KnownUnder. The "/"-boundary prefix match
// is written as a byte-order range, which needs no LIKE escaping and is served
// by book_files_sub_path_c_idx.
func (s *LibraryStore) KnownUnder(ctx context.Context, libraryID int64, subPrefix string) ([]string, error) {
	prefix := strings.Trim(strings.ReplaceAll(subPrefix, "\\", "/"), "/")
	if prefix == "" {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT bf.file_sub_path
		   FROM book_files bf JOIN books b ON b.id = bf.book_id
		  WHERE b.library_id = $1 AND NOT bf.missing
		    AND bf.file_sub_path COLLATE "C" >= $2::text || '/'
		    AND bf.file_sub_path COLLATE "C" <  $2::text || '0'
		  ORDER BY bf.file_sub_path COLLATE "C"`, libraryID, prefix)
	if err != nil {
		return nil, fmt.Errorf("known under: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("known under: scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// KnownAmong returns those of subPaths that are indexed, present files of the
// library. It is the watcher's ManagerConfig.KnownAmong: the Guard counts a
// deletion only if the index held the file (A142).
func (s *LibraryStore) KnownAmong(ctx context.Context, libraryID int64, subPaths []string) ([]string, error) {
	if len(subPaths) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT bf.file_sub_path
		   FROM book_files bf JOIN books b ON b.id = bf.book_id
		  WHERE b.library_id = $1 AND NOT bf.missing
		    AND bf.file_sub_path = ANY($2::text[])`, libraryID, subPaths)
	if err != nil {
		return nil, fmt.Errorf("known among: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("known among: scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// KnownFileCount counts the library's indexed files that are present (not
// flagged missing): the denominator of the watcher's 25% rule.
func (s *LibraryStore) KnownFileCount(ctx context.Context, libraryID int64) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM book_files bf JOIN books b ON b.id = bf.book_id
		  WHERE b.library_id = $1 AND NOT bf.missing`, libraryID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("known file count: %w", err)
	}
	return n, nil
}

// StreamKnownFiles calls remember(subPath, size, mtime) for every present
// indexed file of the library, so the debouncer can match deletions to
// creations (mtime is the indexed modified_at, whole seconds). It carries the
// same rows as OpenWatchSnapshot: one per zip path, never one per entry; a
// loose row flagged missing is skipped.
func (s *LibraryStore) StreamKnownFiles(ctx context.Context, libraryID int64, remember func(subPath string, size int64, mtime time.Time)) error {
	rows, err := s.pool.Query(ctx,
		`SELECT sub_path, size_bytes, modified_at FROM (`+watchRowsSQL+`) w WHERE NOT missing`, libraryID)
	if err != nil {
		return fmt.Errorf("stream known files: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			p     string
			size  int64
			mtime time.Time
		)
		if err := rows.Scan(&p, &size, &mtime); err != nil {
			return fmt.Errorf("stream known files: scan: %w", err)
		}
		remember(p, size, mtime)
	}
	return rows.Err()
}

// All lists every library regardless of user assignment (the watcher watches
// all libraries).
func (s *LibraryStore) All(ctx context.Context) ([]*domain.Library, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+libraryColumns+` FROM libraries l ORDER BY l.id`)
	if err != nil {
		return nil, fmt.Errorf("list all libraries: %w", err)
	}
	defer rows.Close()
	libs, err := scanLibraries(rows)
	if err != nil {
		return nil, err
	}
	return libs, s.attachPaths(ctx, libs)
}
