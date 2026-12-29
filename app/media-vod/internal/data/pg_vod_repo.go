package data

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
)

// PostgresVodRepo implements biz.VodRepo against the isolated vod PostgreSQL schema.
type PostgresVodRepo struct {
	pool     *pgxpool.Pool
	ownsPool bool
}

var _ biz.VodRepo = (*PostgresVodRepo)(nil)
var _ biz.OptionalVideoSHAStore = (*PostgresVodRepo)(nil)
var _ biz.OptionalVideoFingerprintStore = (*PostgresVodRepo)(nil)
var _ biz.OptionalVideoDeleter = (*PostgresVodRepo)(nil)
var _ biz.UploadSessionGCStore = (*PostgresVodRepo)(nil)
var _ biz.TieredTranscodeStore = (*PostgresVodRepo)(nil)
var _ biz.MultipartSessionStore = (*PostgresVodRepo)(nil)
var _ biz.HQUpgradeReleaseStore = (*PostgresVodRepo)(nil)
var _ biz.StuckVideoReaperStore = (*PostgresVodRepo)(nil)

// NewPostgresVodRepo wraps an existing pgxpool.Pool.
func NewPostgresVodRepo(pool *pgxpool.Pool) *PostgresVodRepo {
	return &PostgresVodRepo{pool: pool}
}

// NewPostgresVodRepoWithDSN connects to PostgreSQL and verifies connectivity.
func NewPostgresVodRepoWithDSN(ctx context.Context, dsn string) (*PostgresVodRepo, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("vod: DATABASE_URL is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("vod: create postgres pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("vod: ping postgres: %w", err)
	}
	return &PostgresVodRepo{pool: pool, ownsPool: true}, nil
}

// Pool returns the underlying connection pool.
func (r *PostgresVodRepo) Pool() *pgxpool.Pool {
	if r == nil {
		return nil
	}
	return r.pool
}

// Close releases the pool when this repo created it.
func (r *PostgresVodRepo) Close() {
	if r == nil || r.pool == nil {
		return
	}
	if r.ownsPool {
		r.pool.Close()
	}
}

const vodVideoColumns = `video_id, owner_uid, title, description, sha256, status, audit_status,
	duration_ms, cover_path, sprite_path, dash_manifest_path, hls_manifest_path,
	drm_enabled, vip_required, watermark_seed, created_at, updated_at`

func (r *PostgresVodRepo) FindReadyBySHA256(ctx context.Context, sha256 string, sizeBytes int64) (*vodv1.VideoAsset, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("vod: postgres pool is not configured")
	}
	if sizeBytes <= 0 {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no ready video for fingerprint and size")
	}
	row := r.pool.QueryRow(ctx,
		`SELECT `+vodVideoColumns+` FROM vod.videos
		 WHERE sha256 = $1 AND status = $2 AND size_bytes = $3
		 LIMIT 1`,
		strings.TrimSpace(sha256), int16(vodv1.VideoStatus_VIDEO_STATUS_READY), sizeBytes,
	)
	asset, err := scanVodVideo(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonVideoNotFound("no ready video for sha256")
		}
		return nil, fmt.Errorf("vod: find ready video by sha256: %w", err)
	}
	if err := r.loadProfiles(ctx, asset); err != nil {
		return nil, err
	}
	return asset, nil
}

// FindInFlightByOwnerSHA256 locates an existing TRANSCODING or AUDITING video
// for the same owner, fingerprint and declared file size so duplicate uploads
// attach to the active pipeline instead of consuming double transcode compute.
func (r *PostgresVodRepo) FindInFlightByOwnerSHA256(ctx context.Context, ownerUID, sha256 string, sizeBytes int64) (*vodv1.VideoAsset, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("vod: postgres pool is not configured")
	}
	ownerUID = strings.TrimSpace(ownerUID)
	sha256 = strings.TrimSpace(sha256)
	if ownerUID == "" || sha256 == "" || sizeBytes <= 0 {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no in-flight video for owner, fingerprint and size")
	}
	row := r.pool.QueryRow(ctx,
		`SELECT `+vodVideoColumns+` FROM vod.videos
		 WHERE owner_uid = $1 AND sha256 = $2 AND size_bytes = $3 AND status IN ($4, $5)
		 ORDER BY updated_at DESC
		 LIMIT 1`,
		ownerUID,
		sha256,
		sizeBytes,
		int16(vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING),
		int16(vodv1.VideoStatus_VIDEO_STATUS_AUDITING),
	)
	asset, err := scanVodVideo(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonVideoNotFound("no in-flight video for sha256")
		}
		return nil, fmt.Errorf("vod: find in-flight video by sha256: %w", err)
	}
	if err := r.loadProfiles(ctx, asset); err != nil {
		return nil, err
	}
	return asset, nil
}

func (r *PostgresVodRepo) CreateVideo(ctx context.Context, asset *vodv1.VideoAsset) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	if asset == nil || strings.TrimSpace(asset.GetVideoId()) == "" {
		return errors.New("vod: video_id is required")
	}
	createdAt := time.Now()
	if asset.GetCreatedAtUnix() > 0 {
		createdAt = time.Unix(asset.GetCreatedAtUnix(), 0)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("vod: begin create video tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `
		INSERT INTO vod.videos (
			video_id, owner_uid, title, description, sha256, status, audit_status,
			duration_ms, cover_path, sprite_path, dash_manifest_path, hls_manifest_path,
			drm_enabled, vip_required, watermark_seed, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,NOW())`,
		asset.GetVideoId(),
		asset.GetOwnerUid(),
		asset.GetTitle(),
		asset.GetDescription(),
		"",
		int16(asset.GetStatus()),
		int16(asset.GetAuditStatus()),
		asset.GetDurationMs(),
		asset.GetCoverUrl(),
		asset.GetSpriteUrl(),
		asset.GetDashManifestPath(),
		asset.GetHlsManifestPath(),
		asset.GetDrmEnabled(),
		asset.GetVipRequired(),
		asset.GetWatermarkSeed(),
		createdAt,
	)
	if err != nil {
		return fmt.Errorf("vod: create video: %w", err)
	}
	if err := upsertProfiles(ctx, tx, asset.GetVideoId(), asset.GetProfiles(), asset.GetHlsManifestPath()); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("vod: commit create video: %w", err)
	}
	return nil
}

// SetVideoSHA256 persists the SHA256 hash supplied with an upload session.
func (r *PostgresVodRepo) SetVideoSHA256(ctx context.Context, videoID, sha256 string) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	tag, err := r.pool.Exec(ctx,
		`UPDATE vod.videos SET sha256 = $2, updated_at = NOW() WHERE video_id = $1`,
		videoID, strings.TrimSpace(sha256),
	)
	if err != nil {
		return fmt.Errorf("vod: set video sha256: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	return nil
}

// SetVideoFingerprint persists both the fingerprint and declared file size for
// instant-hit deduplication.
func (r *PostgresVodRepo) SetVideoFingerprint(ctx context.Context, videoID, sha256 string, sizeBytes int64) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	tag, err := r.pool.Exec(ctx,
		`UPDATE vod.videos SET sha256 = $2, size_bytes = $3, updated_at = NOW() WHERE video_id = $1`,
		videoID, strings.TrimSpace(sha256), sizeBytes,
	)
	if err != nil {
		return fmt.Errorf("vod: set video fingerprint: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	return nil
}

func (r *PostgresVodRepo) GetVideo(ctx context.Context, videoID string) (*vodv1.VideoAsset, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("vod: postgres pool is not configured")
	}
	row := r.pool.QueryRow(ctx, `SELECT `+vodVideoColumns+` FROM vod.videos WHERE video_id = $1`, videoID)
	asset, err := scanVodVideo(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
		}
		return nil, fmt.Errorf("vod: get video: %w", err)
	}
	if err := r.loadProfiles(ctx, asset); err != nil {
		return nil, err
	}
	return asset, nil
}

func (r *PostgresVodRepo) ListVideos(ctx context.Context, ownerUID string, onlyReady bool, page, pageSize int32) ([]*vodv1.VideoAsset, int64, error) {
	if r == nil || r.pool == nil {
		return nil, 0, errors.New("vod: postgres pool is not configured")
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	where := []string{"1=1"}
	args := make([]any, 0, 4)
	if ownerUID = strings.TrimSpace(ownerUID); ownerUID != "" {
		args = append(args, ownerUID)
		where = append(where, fmt.Sprintf("owner_uid = $%d", len(args)))
	}
	if onlyReady {
		args = append(args, int16(vodv1.VideoStatus_VIDEO_STATUS_READY))
		where = append(where, fmt.Sprintf("status = $%d", len(args)))
	}
	whereSQL := strings.Join(where, " AND ")

	var total int64
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM vod.videos WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("vod: count videos: %w", err)
	}

	limitArg := len(args) + 1
	offsetArg := len(args) + 2
	listArgs := append(append([]any(nil), args...), pageSize, int64(page-1)*int64(pageSize))
	rows, err := r.pool.Query(ctx,
		`SELECT `+vodVideoColumns+` FROM vod.videos WHERE `+whereSQL+
			fmt.Sprintf(" ORDER BY created_at DESC, video_id DESC LIMIT $%d OFFSET $%d", limitArg, offsetArg),
		listArgs...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("vod: list videos: %w", err)
	}
	defer rows.Close()
	items := make([]*vodv1.VideoAsset, 0)
	for rows.Next() {
		asset, err := scanVodVideo(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("vod: scan listed video: %w", err)
		}
		items = append(items, asset)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("vod: iterate videos: %w", err)
	}
	for _, item := range items {
		if err := r.loadProfiles(ctx, item); err != nil {
			return nil, 0, err
		}
	}
	return items, total, nil
}

func (r *PostgresVodRepo) SaveUploadSession(ctx context.Context, videoID, ownerUID, rawKey string, sizeBytes int64, expiresAt time.Time) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	if expiresAt.IsZero() {
		expiresAt = time.Now().Add(15 * time.Minute)
	}
	sessionID := "sess_" + randomIDHex(8)
	_, err := r.pool.Exec(ctx, `
		INSERT INTO vod.upload_sessions (
			session_id, video_id, owner_uid, raw_object_key, size_bytes, completed, expires_at
		) VALUES ($1,$2,$3,$4,$5,FALSE,$6)`,
		sessionID, videoID, ownerUID, rawKey, sizeBytes, expiresAt,
	)
	if err != nil {
		return fmt.Errorf("vod: save upload session: %w", err)
	}
	return nil
}

const vodUploadSessionColumns = `session_id, video_id, owner_uid, raw_object_key, size_bytes,
	completed, expires_at, created_at, upload_mode, multipart_upload_id,
	part_size_bytes, total_parts, sha256`

// SaveMultipartUploadSession persists a multipart upload session including its
// MinIO UploadId, part layout and SHA256 for cross-refresh resume.
func (r *PostgresVodRepo) SaveMultipartUploadSession(ctx context.Context, rec biz.MultipartSessionRecord) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	rec.VideoID = strings.TrimSpace(rec.VideoID)
	if rec.VideoID == "" {
		return errors.New("vod: video_id is required for multipart session")
	}
	if rec.SizeBytes < 0 {
		rec.SizeBytes = 0
	}
	now := time.Now()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.ExpiresAt.IsZero() {
		rec.ExpiresAt = now.Add(24 * time.Hour)
	}
	if strings.TrimSpace(rec.UploadMode) == "" {
		rec.UploadMode = biz.UploadModeMultipart
	}
	sessionID := strings.TrimSpace(rec.SessionID)
	if sessionID == "" {
		sessionID = "sess_" + randomIDHex(8)
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO vod.upload_sessions (
			session_id, video_id, owner_uid, raw_object_key, size_bytes, completed,
			expires_at, created_at, upload_mode, multipart_upload_id,
			part_size_bytes, total_parts, sha256
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		sessionID,
		rec.VideoID,
		rec.OwnerUID,
		rec.RawObjectKey,
		rec.SizeBytes,
		rec.Completed,
		rec.ExpiresAt,
		rec.CreatedAt,
		rec.UploadMode,
		rec.UploadID,
		rec.PartSizeBytes,
		rec.TotalParts,
		rec.SHA256,
	)
	if err != nil {
		return fmt.Errorf("vod: save multipart upload session: %w", err)
	}
	return nil
}

// GetUploadSession returns the latest upload session record for a video.
func (r *PostgresVodRepo) GetUploadSession(ctx context.Context, videoID string) (*biz.MultipartSessionRecord, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("vod: postgres pool is not configured")
	}
	row := r.pool.QueryRow(ctx,
		`SELECT `+vodUploadSessionColumns+` FROM vod.upload_sessions
		 WHERE video_id = $1 ORDER BY created_at DESC LIMIT 1`,
		strings.TrimSpace(videoID),
	)
	rec, err := scanUploadSession(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonVideoNotFound("upload session %s not found", videoID)
		}
		return nil, fmt.Errorf("vod: get upload session: %w", err)
	}
	return rec, nil
}

// FindResumableMultipartSession finds an incomplete, unexpired multipart session
// back by (owner_uid, sha256, size_bytes); it uses the partial resume index.
func (r *PostgresVodRepo) FindResumableMultipartSession(ctx context.Context, ownerUID, sha256 string, sizeBytes int64, now time.Time) (*biz.MultipartSessionRecord, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("vod: postgres pool is not configured")
	}
	if now.IsZero() {
		now = time.Now()
	}
	row := r.pool.QueryRow(ctx,
		`SELECT `+vodUploadSessionColumns+` FROM vod.upload_sessions
		 WHERE owner_uid = $1 AND sha256 = $2 AND size_bytes = $3
		   AND completed = FALSE AND multipart_upload_id <> ''
		   AND upload_mode = $4 AND expires_at > $5
		 ORDER BY created_at DESC LIMIT 1`,
		strings.TrimSpace(ownerUID),
		strings.TrimSpace(sha256),
		sizeBytes,
		biz.UploadModeMultipart,
		now,
	)
	rec, err := scanUploadSession(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonVideoNotFound("no resumable multipart upload session")
		}
		return nil, fmt.Errorf("vod: find resumable multipart session: %w", err)
	}
	return rec, nil
}

// AbortUploadSession deletes the upload session and marks an uploading video FAILED.
func (r *PostgresVodRepo) AbortUploadSession(ctx context.Context, videoID string) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("vod: begin abort upload session tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		UPDATE vod.videos
		SET status = $2, updated_at = NOW()
		WHERE video_id = $1 AND status = $3`,
		videoID,
		int16(vodv1.VideoStatus_VIDEO_STATUS_FAILED),
		int16(vodv1.VideoStatus_VIDEO_STATUS_UPLOADING),
	); err != nil {
		return fmt.Errorf("vod: mark video failed on abort: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM vod.upload_sessions WHERE video_id = $1`, videoID); err != nil {
		return fmt.Errorf("vod: delete aborted upload session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("vod: commit abort upload session: %w", err)
	}
	return nil
}

// DeleteUploadingVideo removes an orphaned UPLOADING video record created by a
// failed CreateUploadSession. The status guard ensures videos already in
// TRANSCODING/AUDITING/READY are never deleted.
func (r *PostgresVodRepo) DeleteUploadingVideo(ctx context.Context, videoID string) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if _, err := r.pool.Exec(ctx,
		`DELETE FROM vod.videos WHERE video_id = $1 AND status = $2`,
		videoID, int16(vodv1.VideoStatus_VIDEO_STATUS_UPLOADING),
	); err != nil {
		return fmt.Errorf("vod: delete uploading video %s: %w", videoID, err)
	}
	return nil
}

func scanUploadSession(row rowScanner) (*biz.MultipartSessionRecord, error) {
	var rec biz.MultipartSessionRecord
	if err := row.Scan(
		&rec.SessionID,
		&rec.VideoID,
		&rec.OwnerUID,
		&rec.RawObjectKey,
		&rec.SizeBytes,
		&rec.Completed,
		&rec.ExpiresAt,
		&rec.CreatedAt,
		&rec.UploadMode,
		&rec.UploadID,
		&rec.PartSizeBytes,
		&rec.TotalParts,
		&rec.SHA256,
	); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (r *PostgresVodRepo) MarkUploadCompleted(ctx context.Context, videoID string) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("vod: begin mark upload completed tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx,
		`UPDATE vod.videos SET status = $2, updated_at = NOW()
		 WHERE video_id = $1 AND status = $3`,
		videoID,
		int16(vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING),
		int16(vodv1.VideoStatus_VIDEO_STATUS_UPLOADING),
	)
	if err != nil {
		return fmt.Errorf("vod: mark video transcoding: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM vod.videos WHERE video_id = $1)`, videoID,
		).Scan(&exists); err != nil {
			return fmt.Errorf("vod: check video existence: %w", err)
		}
		if exists {
			return commonv1.ErrorErrorReasonInvalidArgument("video is not in UPLOADING state")
		}
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE vod.upload_sessions SET completed = TRUE WHERE video_id = $1`, videoID,
	); err != nil {
		return fmt.Errorf("vod: mark upload session completed: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("vod: commit mark upload completed: %w", err)
	}
	return nil
}

// CleanupExpiredUploadSessions deletes expired, incomplete upload sessions only
// when the associated video is still UPLOADING. Active transcoding/auditing or
// already READY videos are never touched.
func (r *PostgresVodRepo) CleanupExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("vod: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if before.IsZero() {
		before = time.Now()
	}
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM vod.upload_sessions AS us
		USING vod.videos AS v
		WHERE us.video_id = v.video_id
			AND us.completed = FALSE
			AND us.expires_at < $1
			AND v.status = $2`,
		before,
		int16(vodv1.VideoStatus_VIDEO_STATUS_UPLOADING),
	)
	if err != nil {
		return 0, fmt.Errorf("vod: cleanup expired upload sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (r *PostgresVodRepo) UpdateTranscodeResult(ctx context.Context, req *vodv1.UpdateTranscodeResultRequest) (*vodv1.VideoAsset, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("vod: postgres pool is not configured")
	}
	if req == nil || strings.TrimSpace(req.GetVideoId()) == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("vod: begin update transcode tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentStatus int16
	if err := tx.QueryRow(ctx,
		`SELECT status FROM vod.videos WHERE video_id = $1 FOR UPDATE`,
		req.GetVideoId(),
	).Scan(&currentStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonVideoNotFound("video %s not found", req.GetVideoId())
		}
		return nil, fmt.Errorf("vod: lock video for transcode result: %w", err)
	}

	stage := strings.ToLower(strings.TrimSpace(req.GetStage()))
	if stage == "hq" && (currentStatus != int16(vodv1.VideoStatus_VIDEO_STATUS_READY) || !req.GetSuccess()) {
		log.Printf("vod transcode: ignoring HQ callback for video %s (status=%d success=%v)",
			req.GetVideoId(), currentStatus, req.GetSuccess())
		_ = tx.Rollback(ctx)
		return r.GetVideo(ctx, req.GetVideoId())
	}

	if !req.GetSuccess() {
		tag, err := tx.Exec(ctx, `
			UPDATE vod.videos
			SET status = $2, updated_at = NOW()
			WHERE video_id = $1`,
			req.GetVideoId(), int16(vodv1.VideoStatus_VIDEO_STATUS_FAILED),
		)
		if err != nil {
			return nil, fmt.Errorf("vod: mark transcode failed: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil, commonv1.ErrorErrorReasonVideoNotFound("video %s not found", req.GetVideoId())
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("vod: commit transcode failure: %w", err)
		}
		return r.GetVideo(ctx, req.GetVideoId())
	}

	// Seamless stage-2 upgrade callback: the video is already READY and live.
	// Keep it READY, merge the newly produced HQ profiles instead of replacing
	// the existing fast-publish profiles, and advance transcode_stage to HQ_READY.
	if currentStatus == int16(vodv1.VideoStatus_VIDEO_STATUS_READY) {
		if _, err := tx.Exec(ctx, `
			UPDATE vod.videos
			SET transcode_stage = $2,
				hq_updated_at = NOW(),
				hls_manifest_path = CASE WHEN $3 <> '' THEN $3 ELSE hls_manifest_path END,
				dash_manifest_path = CASE WHEN $4 <> '' THEN $4 ELSE dash_manifest_path END,
				updated_at = NOW()
			WHERE video_id = $1`,
			req.GetVideoId(),
			biz.TranscodeStageHQReady,
			req.GetHlsManifestPath(),
			req.GetDashManifestPath(),
		); err != nil {
			return nil, fmt.Errorf("vod: mark hq transcode ready: %w", err)
		}
		if err := upsertProfiles(ctx, tx, req.GetVideoId(), req.GetProfiles(), req.GetHlsManifestPath()); err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("vod: commit hq transcode result: %w", err)
		}
		return r.GetVideo(ctx, req.GetVideoId())
	}

	if currentStatus != int16(vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING) &&
		currentStatus != int16(vodv1.VideoStatus_VIDEO_STATUS_AUDITING) {
		return nil, commonv1.ErrorErrorReasonInvalidArgument(
			"video %s cannot accept transcode success in current status", req.GetVideoId())
	}

	tag, err := tx.Exec(ctx, `
		UPDATE vod.videos
		SET status = $2,
			duration_ms = $3,
			cover_path = $4,
			sprite_path = $5,
			dash_manifest_path = $6,
			hls_manifest_path = $7,
			drm_enabled = $8,
			watermark_seed = $9,
			updated_at = NOW()
		WHERE video_id = $1 AND status IN ($10, $11)`,
		req.GetVideoId(),
		int16(vodv1.VideoStatus_VIDEO_STATUS_AUDITING),
		req.GetDurationMs(),
		req.GetCoverPath(),
		req.GetSpritePath(),
		req.GetDashManifestPath(),
		req.GetHlsManifestPath(),
		req.GetDrmEnabled(),
		req.GetWatermarkSeed(),
		int16(vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING),
		int16(vodv1.VideoStatus_VIDEO_STATUS_AUDITING),
	)
	if err != nil {
		return nil, fmt.Errorf("vod: update transcode result: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument(
			"video %s is no longer in TRANSCODING or AUDITING status", req.GetVideoId())
	}
	if _, err := tx.Exec(ctx, `DELETE FROM vod.video_profiles WHERE video_id = $1`, req.GetVideoId()); err != nil {
		return nil, fmt.Errorf("vod: clear video profiles: %w", err)
	}
	if err := upsertProfiles(ctx, tx, req.GetVideoId(), req.GetProfiles(), req.GetHlsManifestPath()); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("vod: commit transcode result: %w", err)
	}
	return r.GetVideo(ctx, req.GetVideoId())
}

// ClaimHQUpgrade atomically claims a READY, FAST_ONLY video for HQ upgrading.
func (r *PostgresVodRepo) ClaimHQUpgrade(ctx context.Context, videoID string, heatScore int64) (*biz.HeatUpgradeCandidate, bool, error) {
	if r == nil || r.pool == nil {
		return nil, false, errors.New("vod: postgres pool is not configured")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return nil, false, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	var candidate biz.HeatUpgradeCandidate
	err := r.pool.QueryRow(ctx, `
		UPDATE vod.videos AS v
		SET transcode_stage = $2, heat_score = $3, updated_at = NOW()
		WHERE v.video_id = $1
			AND v.status = $4
			AND v.transcode_stage = $5
		RETURNING v.video_id,
			COALESCE((
				SELECT us.raw_object_key
				FROM vod.upload_sessions AS us
				WHERE us.video_id = v.video_id
				ORDER BY us.created_at DESC
				LIMIT 1
			), ''),
			v.drm_enabled`,
		videoID,
		biz.TranscodeStageHQQueued,
		heatScore,
		int16(vodv1.VideoStatus_VIDEO_STATUS_READY),
		biz.TranscodeStageFastOnly,
	).Scan(&candidate.VideoID, &candidate.RawObjectKey, &candidate.EnableDRM)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("vod: claim hq upgrade %s: %w", videoID, err)
	}
	candidate.HeatScore = heatScore
	return &candidate, true, nil
}

// ReleaseHQUpgradeClaim rolls an undispatched HQ_QUEUED claim back to FAST_ONLY.
func (r *PostgresVodRepo) ReleaseHQUpgradeClaim(ctx context.Context, videoID string) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if _, err := r.pool.Exec(ctx, `
		UPDATE vod.videos
		SET transcode_stage = $3, updated_at = NOW()
		WHERE video_id = $1 AND transcode_stage = $2`,
		videoID,
		biz.TranscodeStageHQQueued,
		biz.TranscodeStageFastOnly,
	); err != nil {
		return fmt.Errorf("vod: release hq upgrade claim %s: %w", videoID, err)
	}
	return nil
}

// MarkHQReady advances a video to the HQ_READY transcode stage.
func (r *PostgresVodRepo) MarkHQReady(ctx context.Context, videoID string) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE vod.videos
		SET transcode_stage = $2, hq_updated_at = NOW(), updated_at = NOW()
		WHERE video_id = $1`,
		videoID,
		biz.TranscodeStageHQReady,
	)
	if err != nil {
		return fmt.Errorf("vod: mark hq ready %s: %w", videoID, err)
	}
	if tag.RowsAffected() == 0 {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	return nil
}

// ReleaseHQUpgrade rolls back an HQ_QUEUED video to FAST_ONLY, or permanently
// marks it HQ_UNAVAILABLE. It never changes the video's playback status.
func (r *PostgresVodRepo) ReleaseHQUpgrade(ctx context.Context, videoID string, permanent bool, reason string) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("vod: postgres pool is not configured")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return false, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	targetStage := biz.TranscodeStageFastOnly
	if permanent {
		targetStage = biz.TranscodeStageHQUnavailable
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE vod.videos
		SET transcode_stage = $2, updated_at = NOW()
		WHERE video_id = $1 AND transcode_stage = $3`,
		videoID, targetStage, biz.TranscodeStageHQQueued,
	)
	if err != nil {
		return false, fmt.Errorf("vod: release hq upgrade %s: %w", videoID, err)
	}
	released := tag.RowsAffected() > 0
	if released {
		if permanent {
			log.Printf("vod audit: video %s marked HQ_UNAVAILABLE (reason=%q)", videoID, reason)
		} else {
			log.Printf("vod audit: video %s HQ_QUEUED rolled back to FAST_ONLY (reason=%q)", videoID, reason)
		}
	}
	return released, nil
}

func collectReturnedVideoIDs(rows pgx.Rows) ([]string, error) {
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var videoID string
		if err := rows.Scan(&videoID); err != nil {
			return nil, fmt.Errorf("vod: scan returned video_id: %w", err)
		}
		ids = append(ids, videoID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vod: iterate returned video_ids: %w", err)
	}
	return ids, nil
}

// ReapStuckTranscodingVideos marks videos stuck in TRANSCODING before the
// cutoff as FAILED. The update is idempotent and records an audit log line.
func (r *PostgresVodRepo) ReapStuckTranscodingVideos(ctx context.Context, before time.Time) (int64, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("vod: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if before.IsZero() {
		before = time.Now()
	}
	rows, err := r.pool.Query(ctx, `
		UPDATE vod.videos
		SET status = $2, updated_at = NOW()
		WHERE status = $1 AND updated_at < $3
		RETURNING video_id`,
		int16(vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING),
		int16(vodv1.VideoStatus_VIDEO_STATUS_FAILED),
		before,
	)
	if err != nil {
		return 0, fmt.Errorf("vod: reap stuck transcoding videos: %w", err)
	}
	ids, err := collectReturnedVideoIDs(rows)
	if err != nil {
		return 0, err
	}
	for _, videoID := range ids {
		log.Printf("vod audit: reaped stuck TRANSCODING video %s as FAILED (threshold %s)",
			videoID, before.UTC().Format(time.RFC3339))
	}
	return int64(len(ids)), nil
}

// ReconcileStuckHQUpgrades rolls videos stuck in HQ_QUEUED before the cutoff
// back to FAST_ONLY. The update is idempotent and records an audit log line.
func (r *PostgresVodRepo) ReconcileStuckHQUpgrades(ctx context.Context, before time.Time) (int64, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("vod: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if before.IsZero() {
		before = time.Now()
	}
	rows, err := r.pool.Query(ctx, `
		UPDATE vod.videos
		SET transcode_stage = $2, updated_at = NOW()
		WHERE transcode_stage = $1 AND updated_at < $3
		RETURNING video_id`,
		biz.TranscodeStageHQQueued,
		biz.TranscodeStageFastOnly,
		before,
	)
	if err != nil {
		return 0, fmt.Errorf("vod: reconcile stuck hq upgrades: %w", err)
	}
	ids, err := collectReturnedVideoIDs(rows)
	if err != nil {
		return 0, err
	}
	for _, videoID := range ids {
		log.Printf("vod audit: reconciled stuck HQ_QUEUED video %s back to FAST_ONLY (threshold %s)",
			videoID, before.UTC().Format(time.RFC3339))
	}
	return int64(len(ids)), nil
}

func (r *PostgresVodRepo) UpdateAuditStatus(ctx context.Context, videoID string, audit commonv1.MediaAuditStatus, status vodv1.VideoStatus) error {
	if r == nil || r.pool == nil {
		return errors.New("vod: postgres pool is not configured")
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE vod.videos
		SET audit_status = $2, status = $3, updated_at = NOW()
		WHERE video_id = $1`,
		videoID, int16(audit), int16(status),
	)
	if err != nil {
		return fmt.Errorf("vod: update audit status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanVodVideo(row rowScanner) (*vodv1.VideoAsset, error) {
	var (
		asset       vodv1.VideoAsset
		sha256      string
		status      int16
		auditStatus int16
		createdAt   time.Time
		updatedAt   time.Time
	)
	err := row.Scan(
		&asset.VideoId,
		&asset.OwnerUid,
		&asset.Title,
		&asset.Description,
		&sha256,
		&status,
		&auditStatus,
		&asset.DurationMs,
		&asset.CoverUrl,
		&asset.SpriteUrl,
		&asset.DashManifestPath,
		&asset.HlsManifestPath,
		&asset.DrmEnabled,
		&asset.VipRequired,
		&asset.WatermarkSeed,
		&createdAt,
		&updatedAt,
	)
	if err != nil {
		return nil, err
	}
	asset.Status = vodv1.VideoStatus(status)
	asset.AuditStatus = commonv1.MediaAuditStatus(auditStatus)
	if !createdAt.IsZero() {
		asset.CreatedAtUnix = createdAt.Unix()
	}
	_ = sha256
	_ = updatedAt
	return &asset, nil
}

func (r *PostgresVodRepo) loadProfiles(ctx context.Context, asset *vodv1.VideoAsset) error {
	if asset == nil {
		return nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT quality, width, height, bitrate_kbps, codec, playlist_path
		FROM vod.video_profiles
		WHERE video_id = $1
		ORDER BY id ASC`, asset.GetVideoId())
	if err != nil {
		return fmt.Errorf("vod: query video profiles: %w", err)
	}
	defer rows.Close()
	profiles := make([]*commonv1.MediaProfile, 0)
	for rows.Next() {
		var (
			p            commonv1.MediaProfile
			codec        int16
			playlistPath string
		)
		if err := rows.Scan(&p.Quality, &p.Width, &p.Height, &p.BitrateKbps, &codec, &playlistPath); err != nil {
			return fmt.Errorf("vod: scan video profile: %w", err)
		}
		p.Codec = commonv1.VideoCodec(codec)
		p.PlaylistPath = playlistPath
		profiles = append(profiles, &p)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("vod: iterate video profiles: %w", err)
	}
	asset.Profiles = profiles
	return nil
}

func upsertProfiles(ctx context.Context, tx pgx.Tx, videoID string, profiles []*commonv1.MediaProfile, fallbackPlaylist string) error {
	for _, profile := range profiles {
		if profile == nil {
			continue
		}
		playlistPath := strings.TrimSpace(profile.GetPlaylistPath())
		if playlistPath == "" {
			playlistPath = fallbackPlaylist
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO vod.video_profiles (
				video_id, quality, width, height, bitrate_kbps, codec, playlist_path
			) VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (video_id, quality, codec) DO UPDATE SET
				width = EXCLUDED.width,
				height = EXCLUDED.height,
				bitrate_kbps = EXCLUDED.bitrate_kbps,
				playlist_path = EXCLUDED.playlist_path`,
			videoID,
			profile.GetQuality(),
			profile.GetWidth(),
			profile.GetHeight(),
			profile.GetBitrateKbps(),
			int16(profile.GetCodec()),
			playlistPath,
		)
		if err != nil {
			return fmt.Errorf("vod: upsert video profile %s: %w", profile.GetQuality(), err)
		}
	}
	return nil
}

func randomIDHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
