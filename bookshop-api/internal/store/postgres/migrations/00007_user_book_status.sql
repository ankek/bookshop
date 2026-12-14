-- +goose Up
-- Per-user reading status (data-model.md "User book status (new)").
-- Absent row = UNREAD; setting READING|READ upserts; setting UNREAD deletes
-- the row. UNREAD is therefore never stored, and the CHECK enforces that.
CREATE TABLE user_book_status (
    user_id    bigint      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id    bigint      NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    status     text        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, book_id),
    CONSTRAINT user_book_status_status_check CHECK (status IN ('READING', 'READ'))
);

CREATE INDEX user_book_status_user_status_idx ON user_book_status (user_id, status);

-- +goose Down
DROP TABLE user_book_status;
