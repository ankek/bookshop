-- +goose Up
-- DRM-protected files are detected at scan time and surfaced as a badge.
-- Existing rows predate detection, so they default to false; a later rescan
-- sets the flag. The file's saved format (file_type) is untouched.
ALTER TABLE book_files ADD COLUMN drm_protected boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE book_files DROP COLUMN IF EXISTS drm_protected;
