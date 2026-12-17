CREATE TABLE IF NOT EXISTS vod.videos (
    video_id           VARCHAR(64) PRIMARY KEY,
    owner_uid          VARCHAR(64) NOT NULL,
    title              VARCHAR(256) NOT NULL,
    description        TEXT NOT NULL DEFAULT '',
    sha256             VARCHAR(64) NOT NULL,
    status             SMALLINT NOT NULL DEFAULT 1,
    audit_status       SMALLINT NOT NULL DEFAULT 1,
    duration_ms        BIGINT NOT NULL DEFAULT 0,
    cover_path         VARCHAR(512) NOT NULL DEFAULT '',
    sprite_path        VARCHAR(512) NOT NULL DEFAULT '',
    dash_manifest_path VARCHAR(512) NOT NULL DEFAULT '',
    hls_manifest_path  VARCHAR(512) NOT NULL DEFAULT '',
    drm_enabled        BOOLEAN NOT NULL DEFAULT FALSE,
    watermark_seed     VARCHAR(128) NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_vod_videos_sha256_ready
    ON vod.videos (sha256) WHERE status = 4;
CREATE INDEX IF NOT EXISTS idx_vod_videos_owner_created
    ON vod.videos (owner_uid, created_at DESC);

CREATE TABLE IF NOT EXISTS vod.video_profiles (
    id            BIGSERIAL PRIMARY KEY,
    video_id      VARCHAR(64) NOT NULL REFERENCES vod.videos(video_id) ON DELETE CASCADE,
    quality       VARCHAR(32) NOT NULL,
    width         INT NOT NULL,
    height        INT NOT NULL,
    bitrate_kbps  INT NOT NULL,
    codec         SMALLINT NOT NULL,
    playlist_path VARCHAR(512) NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_vod_video_profiles_unique
    ON vod.video_profiles (video_id, quality, codec);

CREATE TABLE IF NOT EXISTS vod.upload_sessions (
    session_id     VARCHAR(64) PRIMARY KEY,
    video_id       VARCHAR(64) NOT NULL REFERENCES vod.videos(video_id) ON DELETE CASCADE,
    owner_uid      VARCHAR(64) NOT NULL,
    raw_object_key VARCHAR(512) NOT NULL,
    size_bytes     BIGINT NOT NULL CHECK (size_bytes >= 0),
    completed      BOOLEAN NOT NULL DEFAULT FALSE,
    expires_at     TIMESTAMPTZ NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
