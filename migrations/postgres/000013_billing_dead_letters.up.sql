CREATE TABLE IF NOT EXISTS billing.ledger_dead_letters (
    id              BIGSERIAL PRIMARY KEY,
    ledger_id       VARCHAR(64) NOT NULL,
    idempotency_key VARCHAR(128) NOT NULL UNIQUE,
    reason          VARCHAR(128) NOT NULL,
    payload_json    JSONB NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_billing_dead_letters_created
    ON billing.ledger_dead_letters (created_at DESC);
