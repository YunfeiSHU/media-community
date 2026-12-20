-- REQ-8.1 / BUG-006: widen fingerprint column for s1:/fb: prefixes and store
-- the declared upload size for instant-hit validation.
ALTER TABLE vod.videos
    ALTER COLUMN sha256 TYPE VARCHAR(96),
    ADD COLUMN IF NOT EXISTS size_bytes BIGINT NOT NULL DEFAULT 0;
