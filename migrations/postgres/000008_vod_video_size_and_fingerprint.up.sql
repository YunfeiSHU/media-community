-- REQ-8.1 / BUG-006: widen fingerprint columns for s1:/fb: prefixes (67 chars)
-- on both vod.videos and vod.upload_sessions, and store the declared upload
-- size on vod.videos for instant-hit validation.
ALTER TABLE vod.videos
    ALTER COLUMN sha256 TYPE VARCHAR(96),
    ADD COLUMN IF NOT EXISTS size_bytes BIGINT NOT NULL DEFAULT 0;

ALTER TABLE vod.upload_sessions
    ALTER COLUMN sha256 TYPE VARCHAR(96);
