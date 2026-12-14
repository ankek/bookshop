-- +goose Up
-- ZIP archive support (architecture.md §3, data-model.md). Entry identity is an
-- explicit archive_entry column plus a small library_archives state table, with
-- no FK between them.

-- Per-library opt-in. Existing libraries keep ignoring zips after the upgrade (Q40).
ALTER TABLE libraries ADD COLUMN scan_archives boolean NOT NULL DEFAULT false;

-- Entry identity (Q1). file_sub_path keeps meaning "a real, confined file" (the zip);
-- archive_entry is the normalized UTF-8, '/'-separated path inside it.
ALTER TABLE book_files ADD COLUMN archive_entry text;
ALTER TABLE book_files ADD CONSTRAINT book_files_archive_entry_check
    CHECK (archive_entry IS NULL
           OR (archive_entry <> '' AND octet_length(archive_entry) <= 1024
               AND left(archive_entry, 1) <> '/' AND strpos(archive_entry, '\') = 0));

-- Uniqueness (Q2): one loose row per path, one row per (zip, entry).
ALTER TABLE book_files DROP CONSTRAINT book_files_file_sub_path_key;   -- baseline UNIQUE (00001:187)
CREATE UNIQUE INDEX book_files_loose_key ON book_files (file_sub_path)
    WHERE archive_entry IS NULL;
CREATE UNIQUE INDEX book_files_entry_key ON book_files (file_sub_path, archive_entry)
    WHERE archive_entry IS NOT NULL;
-- Plain lookup by file_sub_path (any row kind): neither partial index can serve a
-- query without an archive_entry predicate, and the baseline's index is gone.
CREATE INDEX book_files_sub_path_idx ON book_files (file_sub_path);

-- Archive-level state (Q3). No FK from book_files: a stale or missing row here can never
-- cascade into file rows.
CREATE TABLE library_archives (
    library_id      bigint      NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    sub_path        text        NOT NULL,              -- relative to LIBRARY_ROOT, the zip
    size_bytes      bigint      NOT NULL,
    modified_at     timestamptz NOT NULL,
    index_signature text        NOT NULL DEFAULT '',   -- A2: allowed formats + indexer version
    kind            text        NOT NULL DEFAULT 'CONTAINER'
        CONSTRAINT library_archives_kind_check CHECK (kind IN ('CONTAINER', 'COMIC')),
    status          text        NOT NULL DEFAULT 'OK'
        CONSTRAINT library_archives_status_check CHECK (status IN ('OK', 'UNREADABLE')),
    error_code      text
        CONSTRAINT library_archives_error_code_check
        CHECK (error_code IN ('CORRUPT', 'TOO_MANY_ENTRIES', 'TIMEOUT', 'IO_ERROR')),
    entry_count     integer     NOT NULL DEFAULT 0,    -- book entries indexed
    skipped_count   integer     NOT NULL DEFAULT 0,
    encrypted_count integer     NOT NULL DEFAULT 0,
    last_scanned_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (library_id, sub_path),
    CONSTRAINT library_archives_status_code_check
        CHECK ((status = 'OK') = (error_code IS NULL))
);
-- Health lists only problem archives (Q42).
CREATE INDEX library_archives_problem_idx ON library_archives (library_id, sub_path)
    WHERE status <> 'OK' OR skipped_count > 0 OR encrypted_count > 0;

-- +goose Down
-- Forward-only in production (DEC-012); Down is for local development. Re-adding
-- UNIQUE (file_sub_path) is lossy once entry rows exist (many rows share one
-- file_sub_path), so refuse with a clear error instead of failing midway.
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM book_files WHERE archive_entry IS NOT NULL) THEN
    RAISE EXCEPTION '00012 down refused: % archive entry rows exist; hide or purge them first',
      (SELECT count(*) FROM book_files WHERE archive_entry IS NOT NULL);
  END IF;
END $$;
-- +goose StatementEnd
DROP INDEX library_archives_problem_idx;
DROP TABLE library_archives;
DROP INDEX book_files_sub_path_idx;
DROP INDEX book_files_entry_key;
DROP INDEX book_files_loose_key;
ALTER TABLE book_files ADD CONSTRAINT book_files_file_sub_path_key UNIQUE (file_sub_path);
ALTER TABLE book_files DROP CONSTRAINT book_files_archive_entry_check;
ALTER TABLE book_files DROP COLUMN archive_entry;
ALTER TABLE libraries DROP COLUMN scan_archives;
