DROP INDEX IF EXISTS live.idx_live_pk_sessions_rooms_status;
DROP TABLE IF EXISTS live.pk_sessions;
DROP INDEX IF EXISTS live.idx_live_linkmic_app_room_status;
DROP INDEX IF EXISTS live.idx_live_linkmic_app_pending;
DROP TABLE IF EXISTS live.link_mic_applications;
ALTER TABLE live.rooms
    DROP COLUMN IF EXISTS linkmic_layout,
    DROP COLUMN IF EXISTS mix_srs_stream,
    DROP COLUMN IF EXISTS linkmic_enabled;
