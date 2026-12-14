-- +goose Up
-- Hide duplicate books (architecture.md §3, data-model.md; one-way door, DEC-118).
-- A hidden copy names its keeper in books.duplicate_of; no backfill, every existing
-- row stays NULL (FR-001, FR-004). Same-library, keeper-active and no-chain
-- invariants are enforced by the store transaction, not by SQL (FR-002).
ALTER TABLE books
    ADD COLUMN duplicate_of        bigint REFERENCES books(id) ON DELETE SET NULL,
    ADD COLUMN duplicate_hidden_at timestamptz,
    ADD CONSTRAINT books_duplicate_of_not_self CHECK (duplicate_of IS NULL OR duplicate_of <> id);

CREATE INDEX books_duplicate_of_idx ON books (duplicate_of) WHERE duplicate_of IS NOT NULL;

-- Rebuilt with the extra predicate, spelled like activeBookPred so the planner keeps
-- using it. Not CONCURRENTLY: goose runs this in a transaction and the rebuild is
-- well under a second at 50k rows (R-4).
DROP INDEX books_library_active_idx;
CREATE INDEX books_library_active_idx ON books (library_id)
    WHERE NOT deleted AND duplicate_of IS NULL;

-- "Not a duplicate" decisions, pair-ordered so each pair is stored once (FR-003).
CREATE TABLE book_duplicate_dismissals (
    book_a     bigint      NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    book_b     bigint      NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    library_id bigint      NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    created_by bigint      REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (book_a, book_b),
    CONSTRAINT book_duplicate_dismissals_order CHECK (book_a < book_b)
);
CREATE INDEX book_duplicate_dismissals_library_idx ON book_duplicate_dismissals (library_id);

-- +goose Down
-- Forward-only in production (DEC-012); Down is for local development. Dropping the
-- columns would silently lose hidden-copy state, so refuse with a clear error.
-- The index rebuild below is not CONCURRENTLY (goose transaction, R-4).
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM books WHERE duplicate_of IS NOT NULL)
     OR EXISTS (SELECT 1 FROM book_duplicate_dismissals) THEN
    RAISE EXCEPTION '00013 down refused: hidden copies or dismissals exist; unhide and undismiss them first';
  END IF;
END $$;
-- +goose StatementEnd
DROP INDEX book_duplicate_dismissals_library_idx;
DROP TABLE book_duplicate_dismissals;
DROP INDEX books_duplicate_of_idx;
ALTER TABLE books DROP CONSTRAINT books_duplicate_of_not_self;
DROP INDEX books_library_active_idx;
ALTER TABLE books DROP COLUMN duplicate_hidden_at, DROP COLUMN duplicate_of;
CREATE INDEX books_library_active_idx ON books (library_id) WHERE NOT deleted;
