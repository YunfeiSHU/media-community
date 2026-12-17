DROP INDEX IF EXISTS vod.idx_vod_videos_stage_ready;

ALTER TABLE vod.videos
    DROP COLUMN IF EXISTS hq_updated_at,
    DROP COLUMN IF EXISTS heat_score,
    DROP COLUMN IF EXISTS transcode_stage;
