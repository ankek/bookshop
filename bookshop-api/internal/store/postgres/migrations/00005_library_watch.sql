-- +goose Up
-- Per-library filesystem watch strategy (data-model.md "Library (extended)").
-- watch (boolean) stays the on/off switch; these two columns say how.
ALTER TABLE libraries
    ADD COLUMN watch_mode text NOT NULL DEFAULT 'AUTO',
    ADD COLUMN poll_interval_seconds integer NOT NULL DEFAULT 300,
    ADD CONSTRAINT libraries_watch_mode_check CHECK (watch_mode IN ('AUTO', 'POLL')),
    ADD CONSTRAINT libraries_poll_interval_check CHECK (poll_interval_seconds >= 60);

-- +goose Down
ALTER TABLE libraries
    DROP CONSTRAINT libraries_poll_interval_check,
    DROP CONSTRAINT libraries_watch_mode_check,
    DROP COLUMN poll_interval_seconds,
    DROP COLUMN watch_mode;
