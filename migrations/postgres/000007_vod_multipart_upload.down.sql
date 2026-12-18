DROP INDEX IF EXISTS vod.idx_vod_upload_sessions_resume;

ALTER TABLE vod.upload_sessions
    DROP COLUMN IF EXISTS sha256,
    DROP COLUMN IF EXISTS total_parts,
    DROP COLUMN IF EXISTS part_size_bytes,
    DROP COLUMN IF EXISTS multipart_upload_id,
    DROP COLUMN IF EXISTS upload_mode;
