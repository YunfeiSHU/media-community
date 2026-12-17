-- name: CreateVideo :one
INSERT INTO vod.videos (
    video_id, owner_uid, title, description, sha256, status, audit_status, drm_enabled
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetVideoByID :one
SELECT * FROM vod.videos WHERE video_id = $1;

-- name: FindReadyVideoBySHA256 :one
SELECT * FROM vod.videos WHERE sha256 = $1 AND status = 4 LIMIT 1;

-- name: UpdateVideoTranscode :one
UPDATE vod.videos
SET status = $2,
    duration_ms = $3,
    cover_path = $4,
    sprite_path = $5,
    dash_manifest_path = $6,
    hls_manifest_path = $7,
    watermark_seed = $8,
    updated_at = NOW()
WHERE video_id = $1
RETURNING *;
