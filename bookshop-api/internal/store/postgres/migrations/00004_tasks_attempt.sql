-- +goose Up
-- Task retry bookkeeping for the River-backed runner. Both columns are
-- internal: they are never exposed on the wire.
ALTER TABLE tasks
    ADD COLUMN attempt integer NOT NULL DEFAULT 1,
    ADD COLUMN job_id  bigint;

-- +goose Down
ALTER TABLE tasks
    DROP COLUMN job_id,
    DROP COLUMN attempt;
