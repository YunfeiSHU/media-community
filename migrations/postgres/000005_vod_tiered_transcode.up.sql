-- REQ-OPT-3: two-stage heat-driven tiered transcoding state on vod.videos.
ALTER TABLE vod.videos
    ADD COLUMN IF NOT EXISTS transcode_stage SMALLINT NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS heat_score BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS hq_updated_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_vod_videos_stage_ready
    ON vod.videos (transcode_stage, status) WHERE status = 4;
