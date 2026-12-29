ALTER TABLE billing.gift_ledgers
    ADD COLUMN IF NOT EXISTS unit_price_cents BIGINT NOT NULL DEFAULT 0 CHECK (unit_price_cents >= 0),
    ADD COLUMN IF NOT EXISTS catalog_version  BIGINT NOT NULL DEFAULT 1 CHECK (catalog_version >= 0);
