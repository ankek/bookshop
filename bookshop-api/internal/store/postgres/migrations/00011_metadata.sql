-- +goose Up
-- Metadata M2 (architecture.md §3, data-model.md): the 13th lock group (tags),
-- per-group provenance, the provider match score, tags, provider external ids,
-- pending review proposals and the refresh-run resume ledger. The tasks table
-- has no type CHECK, so METADATA_REFRESH and METADATA_AUTO_ENRICH need no DDL.
ALTER TABLE book_metadata
    ADD COLUMN tags_locked   boolean  NOT NULL DEFAULT false,
    -- Per lock group: "EMBEDDED" | "MANUAL" | "PROVIDER:<id>". A missing key means
    -- EMBEDDED-or-empty, so existing rows (all file-derived) need no backfill.
    ADD COLUMN field_sources jsonb    NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN match_score   smallint CHECK (match_score BETWEEN 0 AND 100);
CREATE INDEX book_metadata_match_score_idx ON book_metadata (match_score) WHERE match_score IS NOT NULL;

CREATE TABLE tags (
    id   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL
);
CREATE UNIQUE INDEX tags_name_lower_key ON tags (lower(name));
CREATE TABLE book_tags (
    book_id bigint NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    tag_id  bigint NOT NULL REFERENCES tags(id)  ON DELETE CASCADE,
    PRIMARY KEY (book_id, tag_id)
);
CREATE INDEX book_tags_tag_idx ON book_tags (tag_id);

CREATE TABLE book_external_ids (
    book_id     bigint NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    provider    text   NOT NULL CONSTRAINT book_external_ids_provider_check
                       CHECK (provider IN ('openlibrary','googlebooks')),
    external_id text   NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (book_id, provider)
);

-- Only PENDING proposals live here. Apply, reject and supersede delete the row
-- (the audit row is the record). Expired rows are filtered on read and deleted
-- at the start of each refresh run.
CREATE TABLE metadata_proposals (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    book_id     bigint   NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    task_id     text     REFERENCES tasks(id) ON DELETE SET NULL,
    provider    text     NOT NULL,
    external_id text     NOT NULL,
    match_score smallint NOT NULL CHECK (match_score BETWEEN 0 AND 100),
    -- {field: {"current": v, "proposed": v, "baseSource": "...", "baseHash": "..."}}
    fields      jsonb    NOT NULL,
    cover_url   text,                       -- provider cover candidate, if any
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL
);
CREATE UNIQUE INDEX metadata_proposals_one_per_book ON metadata_proposals (book_id);
CREATE INDEX metadata_proposals_score_idx ON metadata_proposals (match_score);

CREATE TABLE metadata_refresh_items (
    task_id     text   NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    book_id     bigint NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    outcome     text   NOT NULL DEFAULT 'PENDING' CONSTRAINT metadata_refresh_items_outcome_check
                CHECK (outcome IN ('PENDING','APPLIED','PROPOSED','UNCHANGED','SKIPPED_LOCKED',
                                   'NO_MATCH','PROVIDER_UNAVAILABLE','FAILED')),
    finished_at timestamptz,
    PRIMARY KEY (task_id, book_id)
);
CREATE INDEX metadata_refresh_items_pending ON metadata_refresh_items (task_id, book_id) WHERE outcome = 'PENDING';

-- +goose Down
-- Forward-only in production (DEC-012); Down exists so the migrations job can
-- prove it fully reverses Up.
DROP TABLE metadata_refresh_items;
DROP TABLE metadata_proposals;
DROP TABLE book_external_ids;
DROP TABLE book_tags;
DROP TABLE tags;
DROP INDEX book_metadata_match_score_idx;
ALTER TABLE book_metadata
    DROP COLUMN match_score,
    DROP COLUMN field_sources,
    DROP COLUMN tags_locked;
