-- +goose Up
-- OPDS readers now authenticate with the account's own username and password
-- (spec 007, FR-2/FR-4), so per-device app passwords are gone. The table and
-- every stored secret hash are dropped; nothing references it.
DROP TABLE IF EXISTS app_passwords;

-- +goose Down
-- Recreates the 00010 shape, empty: dropped secrets cannot be restored.
CREATE TABLE app_passwords (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id      bigint      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope        text        NOT NULL,
    label        text        NOT NULL,
    secret_hash  bytea       NOT NULL,
    secret_hint  text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    CONSTRAINT app_passwords_scope_check CHECK (scope IN ('OPDS')),
    CONSTRAINT app_passwords_label_check CHECK (char_length(label) BETWEEN 1 AND 64),
    CONSTRAINT app_passwords_secret_hash_check CHECK (octet_length(secret_hash) = 32),
    CONSTRAINT app_passwords_secret_hash_key UNIQUE (secret_hash)
);

CREATE INDEX app_passwords_user_idx ON app_passwords (user_id, scope);
