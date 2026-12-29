ALTER TABLE live.rooms
    ADD COLUMN IF NOT EXISTS linkmic_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS mix_srs_stream  VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS linkmic_layout  VARCHAR(32) NOT NULL DEFAULT 'grid';

CREATE TABLE IF NOT EXISTS live.link_mic_applications (
    application_id VARCHAR(64) PRIMARY KEY,
    room_id        VARCHAR(64) NOT NULL REFERENCES live.rooms(room_id) ON DELETE CASCADE,
    applicant_uid  VARCHAR(64) NOT NULL,
    status         VARCHAR(24) NOT NULL DEFAULT 'PENDING',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    decided_at     TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_live_linkmic_app_pending
    ON live.link_mic_applications (room_id, applicant_uid)
    WHERE status = 'PENDING';

CREATE INDEX IF NOT EXISTS idx_live_linkmic_app_room_status
    ON live.link_mic_applications (room_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS live.pk_sessions (
    pk_id            VARCHAR(64) PRIMARY KEY,
    home_room_id     VARCHAR(64) NOT NULL REFERENCES live.rooms(room_id) ON DELETE CASCADE,
    away_room_id     VARCHAR(64) NOT NULL,
    home_anchor_uid  VARCHAR(64) NOT NULL,
    away_anchor_uid  VARCHAR(64) NOT NULL,
    status           VARCHAR(24) NOT NULL DEFAULT 'INVITED',
    duration_sec     INT NOT NULL DEFAULT 300 CHECK (duration_sec > 0),
    started_at       TIMESTAMPTZ,
    ends_at          TIMESTAMPTZ,
    home_score_cents BIGINT NOT NULL DEFAULT 0 CHECK (home_score_cents >= 0),
    away_score_cents BIGINT NOT NULL DEFAULT 0 CHECK (away_score_cents >= 0),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_live_pk_sessions_rooms_status
    ON live.pk_sessions (home_room_id, away_room_id, status);
