-- +goose Up
-- BookShop consolidated baseline schema.
--
-- Gate G2 (input.md §5). New installations begin from ONE consolidated
-- baseline. The Java app's 131 accumulated Flyway migrations are NOT ported;
-- they stay in the old repository as documentation (input.md §4, PERSISTENCE).
--
-- Two rules run through this file:
--
--   1. Enumerations are TEXT with a CHECK constraint, never a Postgres ENUM.
--      This schema gains enumeration values constantly — metadata providers,
--      audit actions, rule fields — and ALTER TYPE ... ADD VALUE cannot run in
--      a transaction alongside other DDL.
--
--   2. MariaDB compared strings case-insensitively; PostgreSQL does not.
--      Identity columns use citext. Every other formerly-case-insensitive
--      comparison is made explicitly so, with a matching functional index.
--      This is a correctness requirement, not an optimization
--      (input.md §3, §4; api-structure.md §9).

CREATE EXTENSION IF NOT EXISTS citext;

-- ---------------------------------------------------------------------------
-- Users, permissions, library assignment
-- ---------------------------------------------------------------------------

CREATE TABLE users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- citext: a mixed-case login must succeed, as it did under MariaDB.
    username      citext      NOT NULL UNIQUE,
    email         citext      UNIQUE,
    password_hash text        NOT NULL,
    admin         boolean     NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- Permissions as rows rather than 27 columns: adding a capability is an INSERT,
-- not a migration.
CREATE TABLE user_permissions (
    user_id    bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    permission text   NOT NULL,
    PRIMARY KEY (user_id, permission)
);

CREATE TABLE libraries (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name                text        NOT NULL,
    organization_mode   text        NOT NULL DEFAULT 'AUTO_DETECT'
        CONSTRAINT libraries_organization_mode_check
        CHECK (organization_mode IN ('BOOK_PER_FILE', 'BOOK_PER_FOLDER', 'AUTO_DETECT')),
    allowed_formats     text[]      NOT NULL DEFAULT ARRAY['EPUB','PDF','CBX']::text[],
    format_priority     text[]      NOT NULL DEFAULT ARRAY['EPUB','PDF']::text[],
    watch               boolean     NOT NULL DEFAULT false,
    file_naming_pattern text,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

-- Library names compare case-insensitively, matching MariaDB, so "Fiction" and
-- "fiction" collide rather than creating two libraries over the same folder.
CREATE UNIQUE INDEX libraries_name_lower_key ON libraries (lower(name));

CREATE TABLE library_paths (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    library_id bigint NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    -- Relative to LIBRARY_ROOT, never absolute: changing the mount point must
    -- not require rewriting every row (reverse-engineering.md §12.4).
    path       text   NOT NULL,
    UNIQUE (library_id, path)
);

CREATE TABLE user_libraries (
    user_id    bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    library_id bigint NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, library_id)
);

-- ---------------------------------------------------------------------------
-- Books
-- ---------------------------------------------------------------------------

CREATE TABLE books (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    library_id bigint      NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    -- Soft delete: a book whose files vanished is hidden and retained, so
    -- restoring the file restores the book with its history.
    deleted    boolean     NOT NULL DEFAULT false,
    deleted_at timestamptz,
    added_at   timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Partial index for the pervasive not-deleted predicate (input.md §4).
CREATE INDEX books_library_active_idx ON books (library_id) WHERE NOT deleted;

CREATE TABLE book_metadata (
    book_id        bigint PRIMARY KEY REFERENCES books(id) ON DELETE CASCADE,
    title          text NOT NULL,
    subtitle       text,
    description    text,
    publisher      text,
    published_date date,
    series_name    text,
    series_number  numeric(10,2),
    series_total   integer,
    isbn10         text,
    isbn13         text,
    page_count     integer,
    language       text,
    cover_updated_at timestamptz,

    -- Per-field locks. Automated enrichment skips locked fields and a book with
    -- every field locked is skipped entirely. Unused by the thin MVP, present
    -- from the start because retrofitting them across 40 fields is far worse
    -- than carrying them unused (reverse-engineering.md §5).
    title_locked        boolean NOT NULL DEFAULT false,
    subtitle_locked     boolean NOT NULL DEFAULT false,
    description_locked  boolean NOT NULL DEFAULT false,
    publisher_locked    boolean NOT NULL DEFAULT false,
    published_date_locked boolean NOT NULL DEFAULT false,
    series_locked       boolean NOT NULL DEFAULT false,
    isbn_locked         boolean NOT NULL DEFAULT false,
    page_count_locked   boolean NOT NULL DEFAULT false,
    language_locked     boolean NOT NULL DEFAULT false,
    cover_locked        boolean NOT NULL DEFAULT false,
    authors_locked      boolean NOT NULL DEFAULT false,
    categories_locked   boolean NOT NULL DEFAULT false,

    -- Generated full-text vector, replacing the Java app's denormalized
    -- searchText column and its substring scans (input.md §4).
    search_vector tsvector GENERATED ALWAYS AS (
        setweight(to_tsvector('simple', coalesce(title, '')),    'A') ||
        setweight(to_tsvector('simple', coalesce(subtitle, '')), 'B') ||
        setweight(to_tsvector('simple', coalesce(series_name, '')), 'B') ||
        setweight(to_tsvector('simple', coalesce(publisher, '')), 'C')
    ) STORED
);

CREATE INDEX book_metadata_search_idx ON book_metadata USING GIN (search_vector);
CREATE INDEX book_metadata_title_lower_idx ON book_metadata (lower(title));
-- Series matching is case-insensitive, as it was under MariaDB. Without this
-- index every user's existing rule-based shelf would quietly return different
-- rows (input.md §3).
CREATE INDEX book_metadata_series_lower_idx ON book_metadata (lower(series_name))
    WHERE series_name IS NOT NULL;

CREATE TABLE authors (
    id   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL
);
CREATE UNIQUE INDEX authors_name_lower_key ON authors (lower(name));

CREATE TABLE book_authors (
    book_id   bigint NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    author_id bigint NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    position  integer NOT NULL DEFAULT 0,
    PRIMARY KEY (book_id, author_id)
);
CREATE INDEX book_authors_author_idx ON book_authors (author_id);

CREATE TABLE categories (
    id   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL
);
CREATE UNIQUE INDEX categories_name_lower_key ON categories (lower(name));

CREATE TABLE book_categories (
    book_id     bigint NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    category_id bigint NOT NULL REFERENCES categories(id) ON DELETE CASCADE,
    PRIMARY KEY (book_id, category_id)
);

CREATE TABLE book_files (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    book_id       bigint      NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    -- Relative to LIBRARY_ROOT.
    file_sub_path text        NOT NULL,
    file_name     text        NOT NULL,
    file_type     text        NOT NULL
        CONSTRAINT book_files_file_type_check
        CHECK (file_type IN ('PDF','EPUB','CBX','FB2','MOBI','AZW3','AUDIOBOOK')),
    size_bytes    bigint      NOT NULL DEFAULT 0,
    file_hash     text        NOT NULL DEFAULT '',
    modified_at   timestamptz NOT NULL DEFAULT now(),
    added_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (file_sub_path)
);

CREATE INDEX book_files_book_idx ON book_files (book_id);
-- The scanner groups by lower-cased base name under AUTO_DETECT.
CREATE INDEX book_files_sub_path_lower_idx ON book_files (lower(file_sub_path));

-- Covers live on disk under DATA_DIR, not in the database; this table records
-- only the pointer and the hash used to detect a changed cover.
CREATE TABLE book_covers (
    book_id    bigint PRIMARY KEY REFERENCES books(id) ON DELETE CASCADE,
    cover_hash text        NOT NULL,
    width      integer     NOT NULL DEFAULT 0,
    height     integer     NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- ---------------------------------------------------------------------------
-- Auth
-- ---------------------------------------------------------------------------

-- The JWT signing secret is generated and persisted on first run, never
-- shipped as a default (input.md §4, SECURITY).
CREATE TABLE jwt_secret (
    id         integer PRIMARY KEY DEFAULT 1 CONSTRAINT jwt_secret_singleton CHECK (id = 1),
    secret     bytea       NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE refresh_tokens (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    bigint      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- The token is stored hashed: a database read must not yield usable
    -- credentials.
    token_hash bytea       NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX refresh_tokens_user_active_idx ON refresh_tokens (user_id)
    WHERE revoked_at IS NULL;

-- ---------------------------------------------------------------------------
-- Settings and tasks
-- ---------------------------------------------------------------------------

CREATE TABLE app_settings (
    key        text PRIMARY KEY,
    value      jsonb       NOT NULL,
    public     boolean     NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tasks (
    id           text PRIMARY KEY,
    type         text        NOT NULL,
    status       text        NOT NULL
        CONSTRAINT tasks_status_check
        CHECK (status IN ('QUEUED','RUNNING','COMPLETED','FAILED','CANCELLED')),
    library_id   bigint REFERENCES libraries(id) ON DELETE SET NULL,
    processed    bigint      NOT NULL DEFAULT 0,
    total        bigint      NOT NULL DEFAULT 0,
    current_file text        NOT NULL DEFAULT '',
    error        text,
    started_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz
);

CREATE INDEX tasks_started_idx ON tasks (started_at DESC);
-- One run per job type at a time (input.md §3). Enforced by the database so a
-- race between two API calls cannot start two scans.
CREATE UNIQUE INDEX tasks_one_active_per_type_idx ON tasks (type)
    WHERE status IN ('QUEUED', 'RUNNING');

-- +goose Down
DROP TABLE IF EXISTS tasks, app_settings, refresh_tokens, jwt_secret,
    book_covers, book_files, book_categories, categories, book_authors, authors,
    book_metadata, books, user_libraries, library_paths, libraries,
    user_permissions, users CASCADE;
