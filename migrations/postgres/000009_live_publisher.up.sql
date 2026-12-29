ALTER TABLE live.rooms ADD COLUMN IF NOT EXISTS active_client_id text NOT NULL DEFAULT '';
