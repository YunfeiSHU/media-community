ALTER TABLE billing.gift_ledgers
    DROP COLUMN IF EXISTS catalog_version,
    DROP COLUMN IF EXISTS unit_price_cents;
