CREATE TABLE IF NOT EXISTS billing.wallets (
    user_uid      VARCHAR(64) PRIMARY KEY,
    balance_cents BIGINT NOT NULL DEFAULT 0 CHECK (balance_cents >= 0),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS billing.gift_ledgers (
    ledger_id       VARCHAR(64) PRIMARY KEY,
    idempotency_key VARCHAR(128) NOT NULL UNIQUE,
    room_id         VARCHAR(64) NOT NULL,
    sender_uid      VARCHAR(64) NOT NULL,
    receiver_uid    VARCHAR(64) NOT NULL,
    gift_id         VARCHAR(64) NOT NULL,
    quantity        INT NOT NULL CHECK (quantity > 0),
    total_cents     BIGINT NOT NULL CHECK (total_cents >= 0),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_billing_gift_ledgers_room_created
    ON billing.gift_ledgers (room_id, created_at DESC);

CREATE TABLE IF NOT EXISTS interact.moderation_events (
    id          BIGSERIAL PRIMARY KEY,
    target_type VARCHAR(32) NOT NULL,
    target_id   VARCHAR(128) NOT NULL,
    user_uid    VARCHAR(64) NOT NULL DEFAULT '',
    action      VARCHAR(32) NOT NULL,
    reason      TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_interact_moderation_target
    ON interact.moderation_events (target_type, target_id, created_at DESC);
