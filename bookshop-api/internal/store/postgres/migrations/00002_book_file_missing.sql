-- +goose Up
-- Files that vanish are marked missing, not deleted.
--
-- The baseline deleted the row, which broke the restore path it was written to
-- support: with the row gone, a file that comes back has nothing linking it to
-- the book it belonged to, so the scanner creates a duplicate and the book's
-- history is lost. "Files that reappear are restored with their history
-- intact" (input.md §2B) requires the file's identity to outlive its absence.
--
-- A row is deleted only when the user explicitly deletes the book and its
-- files; absence from disk is never itself a deletion.
ALTER TABLE book_files ADD COLUMN missing boolean NOT NULL DEFAULT false;

-- Every read path filters on NOT missing, so the index carries the predicate.
CREATE INDEX book_files_present_idx ON book_files (book_id) WHERE NOT missing;

-- +goose Down
DROP INDEX IF EXISTS book_files_present_idx;
ALTER TABLE book_files DROP COLUMN IF EXISTS missing;
