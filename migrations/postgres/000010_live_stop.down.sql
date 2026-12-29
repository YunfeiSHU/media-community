ALTER TABLE live.rooms
    DROP COLUMN IF EXISTS stop_pending_until,
    DROP COLUMN IF EXISTS publish_id;
