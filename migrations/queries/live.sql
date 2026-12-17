-- name: CreateLiveRoom :one
INSERT INTO live.rooms (
    room_id, anchor_uid, title, stream_key, status, srs_app, srs_stream, max_mic_slots
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetLiveRoom :one
SELECT * FROM live.rooms WHERE room_id = $1;

-- name: GetLiveRoomByStream :one
SELECT * FROM live.rooms WHERE srs_app = $1 AND srs_stream = $2;

-- name: UpdateLiveRoomStatus :one
UPDATE live.rooms
SET status = $2,
    updated_at = NOW()
WHERE room_id = $1
RETURNING *;
