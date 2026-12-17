-- REQ-OPT-5: user VOD watch history snapshots and resume positions.
CREATE TABLE IF NOT EXISTS vod.watch_history (
    user_uid         VARCHAR(64) NOT NULL,
    video_id         VARCHAR(64) NOT NULL,
    episode          INT NOT NULL DEFAULT 1 CHECK (episode >= 1),
    position_sec     INT NOT NULL DEFAULT 0 CHECK (position_sec >= 0),
    duration_sec     INT NOT NULL DEFAULT 0 CHECK (duration_sec >= 0),
    progress_percent SMALLINT NOT NULL DEFAULT 0 CHECK (progress_percent BETWEEN 0 AND 100),
    completed        BOOLEAN NOT NULL DEFAULT FALSE,
    title            VARCHAR(256) NOT NULL DEFAULT '',
    cover_path       VARCHAR(512) NOT NULL DEFAULT '',
    watched_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_uid, video_id)
);

CREATE INDEX IF NOT EXISTS idx_vod_watch_history_user_watched
    ON vod.watch_history (user_uid, watched_at DESC);
