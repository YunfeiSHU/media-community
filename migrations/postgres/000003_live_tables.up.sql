CREATE TABLE IF NOT EXISTS live.rooms (
    room_id           VARCHAR(64) PRIMARY KEY,
    anchor_uid        VARCHAR(64) NOT NULL,
    title             VARCHAR(256) NOT NULL,
    stream_key        VARCHAR(128) NOT NULL UNIQUE,
    status            SMALLINT NOT NULL DEFAULT 1,
    srs_app           VARCHAR(64) NOT NULL DEFAULT 'live',
    srs_stream        VARCHAR(128) NOT NULL,
    livekit_room_name VARCHAR(128) NOT NULL DEFAULT '',
    egress_id         VARCHAR(128) NOT NULL DEFAULT '',
    dvr_video_id      VARCHAR(64) NOT NULL DEFAULT '',
    max_mic_slots     INT NOT NULL DEFAULT 8,
    started_at        TIMESTAMPTZ,
    ended_at          TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_live_rooms_anchor ON live.rooms (anchor_uid);
CREATE UNIQUE INDEX IF NOT EXISTS idx_live_rooms_srs_stream ON live.rooms (srs_app, srs_stream);

CREATE TABLE IF NOT EXISTS live.link_mic_sessions (
    id         BIGSERIAL PRIMARY KEY,
    room_id    VARCHAR(64) NOT NULL REFERENCES live.rooms(room_id) ON DELETE CASCADE,
    guest_uid  VARCHAR(64) NOT NULL,
    muted      BOOLEAN NOT NULL DEFAULT FALSE,
    active     BOOLEAN NOT NULL DEFAULT TRUE,
    joined_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    left_at    TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_live_link_mic_room_active
    ON live.link_mic_sessions (room_id, active);

CREATE TABLE IF NOT EXISTS live.dvr_records (
    id           BIGSERIAL PRIMARY KEY,
    room_id      VARCHAR(64) NOT NULL REFERENCES live.rooms(room_id) ON DELETE CASCADE,
    file_path    VARCHAR(512) NOT NULL,
    vod_video_id VARCHAR(64) NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
