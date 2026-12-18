-- REQ-7.1: S3/MinIO multipart upload session persistence for VOD.
ALTER TABLE vod.upload_sessions
    ADD COLUMN IF NOT EXISTS upload_mode VARCHAR(16) NOT NULL DEFAULT 'single',
    ADD COLUMN IF NOT EXISTS multipart_upload_id VARCHAR(256) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS part_size_bytes BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS total_parts INT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS sha256 VARCHAR(64) NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_vod_upload_sessions_resume
    ON vod.upload_sessions (owner_uid, sha256, size_bytes)
    WHERE completed = FALSE AND multipart_upload_id <> '';
