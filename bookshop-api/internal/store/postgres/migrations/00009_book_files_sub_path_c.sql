-- +goose Up
-- Directory-prefix lookups (watcher KnownUnder, A75) range-scan file_sub_path in
-- byte order: file_sub_path COLLATE "C" >= 'dir/' AND < 'dir0'. The UNIQUE
-- index uses the database collation and cannot serve that range, so this one
-- is declared with the C collation.
CREATE INDEX book_files_sub_path_c_idx ON book_files (file_sub_path COLLATE "C");

-- +goose Down
DROP INDEX IF EXISTS book_files_sub_path_c_idx;
