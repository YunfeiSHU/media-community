ALTER TABLE qoe_player_metrics
    ADD COLUMN IF NOT EXISTS event_id String DEFAULT '',
    ADD COLUMN IF NOT EXISTS kind LowCardinality(String) DEFAULT '',
    ADD COLUMN IF NOT EXISTS play_ms Int64 DEFAULT 0;
