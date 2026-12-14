-- +goose Up
-- Per-device app passwords for Basic-auth clients such as OPDS readers
-- (data-model.md "app_passwords"). Only the SHA-256 of the normalized secret
-- is stored; the secret itself is shown once at creation. scope is extended
-- additively for later client protocols.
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

-- +goose Down
DROP TABLE app_passwords;
