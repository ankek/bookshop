-- +goose Up
-- Tamper-evident audit log (data-model.md "Audit entry and checkpoint").
-- Rows are chained: row_hash = SHA-256(prev_hash || canonical_row). The first
-- row (or the first after a full purge) chains onto 32 zero bytes (or the
-- latest checkpoint anchor). `action` is free text by design; its vocabulary
-- lives in Go constants (internal/audit/actions.go).
CREATE TABLE audit_log (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- Microsecond precision (timestamptz) is what the canonical encoding hashes.
    occurred_at timestamptz NOT NULL DEFAULT now(),
    action      text        NOT NULL,
    -- No FK: audit rows must outlive deleted users.
    actor_id    bigint,
    -- Username snapshot, or 'anonymous' / 'system'.
    actor       text        NOT NULL,
    remote_addr text        NOT NULL DEFAULT '',
    -- Never contains secrets (FR-A-08).
    details     jsonb       NOT NULL DEFAULT '{}'::jsonb,
    prev_hash   bytea       NOT NULL,
    row_hash    bytea       NOT NULL,
    CONSTRAINT audit_log_prev_hash_len CHECK (octet_length(prev_hash) = 32),
    CONSTRAINT audit_log_row_hash_len  CHECK (octet_length(row_hash) = 32)
);

CREATE INDEX audit_log_occurred_at_idx        ON audit_log (occurred_at DESC);
CREATE INDEX audit_log_action_occurred_at_idx ON audit_log (action, occurred_at DESC);
CREATE INDEX audit_log_actor_occurred_at_idx  ON audit_log (lower(actor), occurred_at DESC);

-- One row per retention purge; anchor_hash is the row_hash of the last deleted
-- row, so the surviving chain stays verifiable.
CREATE TABLE audit_checkpoints (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    purged_through_id bigint      NOT NULL,
    anchor_hash       bytea       NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT audit_checkpoints_anchor_hash_len CHECK (octet_length(anchor_hash) = 32)
);

-- +goose Down
DROP TABLE audit_checkpoints;
DROP TABLE audit_log;
