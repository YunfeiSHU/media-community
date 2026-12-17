package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
)

var _ biz.WatchHistoryStore = (*PostgresVodRepo)(nil)

const upsertWatchHistorySQL = `
INSERT INTO vod.watch_history AS h (
	user_uid, video_id, episode, position_sec, duration_sec, progress_percent,
	completed, title, cover_path, watched_at, updated_at
) VALUES (
	$1::text, $2::text, $3, $4, $5, $6, $7,
	CASE
		WHEN $8::text <> '' THEN $8::text
		ELSE COALESCE((SELECT v.title FROM vod.videos AS v WHERE v.video_id = $2::text), '')
	END,
	CASE
		WHEN $9::text <> '' THEN $9::text
		ELSE COALESCE((SELECT v.cover_path FROM vod.videos AS v WHERE v.video_id = $2::text), '')
	END,
	NOW(), NOW()
)
ON CONFLICT (user_uid, video_id) DO UPDATE SET
	episode = EXCLUDED.episode,
	position_sec = EXCLUDED.position_sec,
	duration_sec = EXCLUDED.duration_sec,
	progress_percent = EXCLUDED.progress_percent,
	completed = EXCLUDED.completed,
	title = CASE
		WHEN $8::text <> '' THEN $8::text
		WHEN h.title <> '' THEN h.title
		ELSE EXCLUDED.title
	END,
	cover_path = CASE
		WHEN $9::text <> '' THEN $9::text
		WHEN h.cover_path <> '' THEN h.cover_path
		ELSE EXCLUDED.cover_path
	END,
	watched_at = NOW(),
	updated_at = NOW()
RETURNING user_uid, video_id, episode, position_sec, duration_sec, progress_percent,
	completed, title, cover_path, watched_at`

// RecordWatchHistory idempotently upserts a user's watch progress snapshot.
func (r *PostgresVodRepo) RecordWatchHistory(ctx context.Context, item *vodv1.WatchHistoryItem) (*vodv1.WatchHistoryItem, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("vod: postgres pool is not configured")
	}
	if item == nil || strings.TrimSpace(item.GetVideoId()) == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	userUID := strings.TrimSpace(item.GetUserUid())
	if userUID == "" {
		userUID = "guest"
	}
	row := r.pool.QueryRow(ctx, upsertWatchHistorySQL,
		userUID,
		strings.TrimSpace(item.GetVideoId()),
		item.GetEpisode(),
		item.GetPositionSec(),
		item.GetDurationSec(),
		item.GetProgressPercent(),
		item.GetCompleted(),
		strings.TrimSpace(item.GetTitle()),
		strings.TrimSpace(item.GetCoverPath()),
	)
	stored, err := scanWatchHistoryItem(row)
	if err != nil {
		return nil, fmt.Errorf("vod: record watch history: %w", err)
	}
	return stored, nil
}

// ListWatchHistory returns paginated history with latest video metadata fallback.
func (r *PostgresVodRepo) ListWatchHistory(ctx context.Context, userUID string, onlyUnfinished bool, page, pageSize int32) ([]*vodv1.WatchHistoryItem, int64, error) {
	if r == nil || r.pool == nil {
		return nil, 0, errors.New("vod: postgres pool is not configured")
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	userUID = strings.TrimSpace(userUID)
	if userUID == "" {
		userUID = "guest"
	}
	where := []string{"h.user_uid = $1"}
	args := []any{userUID}
	if onlyUnfinished {
		where = append(where, "h.completed = FALSE")
	}
	whereSQL := strings.Join(where, " AND ")

	var total int64
	if err := r.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM vod.watch_history AS h WHERE `+whereSQL,
		args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("vod: count watch history: %w", err)
	}

	limitArg := len(args) + 1
	offsetArg := len(args) + 2
	listArgs := append(append([]any(nil), args...), pageSize, int64(page-1)*int64(pageSize))
	rows, err := r.pool.Query(ctx, `
		SELECT h.user_uid, h.video_id, h.episode, h.position_sec, h.duration_sec,
			h.progress_percent, h.completed,
			COALESCE(NULLIF(v.title, ''), h.title),
			COALESCE(NULLIF(v.cover_path, ''), h.cover_path),
			h.watched_at
		FROM vod.watch_history AS h
		LEFT JOIN vod.videos AS v ON v.video_id = h.video_id
		WHERE `+whereSQL+
		fmt.Sprintf(" ORDER BY h.watched_at DESC, h.video_id ASC LIMIT $%d OFFSET $%d", limitArg, offsetArg),
		listArgs...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("vod: list watch history: %w", err)
	}
	defer rows.Close()

	items := make([]*vodv1.WatchHistoryItem, 0)
	for rows.Next() {
		item, scanErr := scanWatchHistoryItem(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("vod: scan watch history: %w", scanErr)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("vod: iterate watch history: %w", err)
	}
	return items, total, nil
}

// DeleteWatchHistoryItem removes a single entry and reports whether it existed.
func (r *PostgresVodRepo) DeleteWatchHistoryItem(ctx context.Context, userUID, videoID string) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("vod: postgres pool is not configured")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return false, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	userUID = strings.TrimSpace(userUID)
	if userUID == "" {
		userUID = "guest"
	}
	tag, err := r.pool.Exec(ctx,
		`DELETE FROM vod.watch_history WHERE user_uid = $1 AND video_id = $2`,
		userUID, videoID,
	)
	if err != nil {
		return false, fmt.Errorf("vod: delete watch history item: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ClearWatchHistory removes every entry for a user and returns the deleted count.
func (r *PostgresVodRepo) ClearWatchHistory(ctx context.Context, userUID string) (int64, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("vod: postgres pool is not configured")
	}
	userUID = strings.TrimSpace(userUID)
	if userUID == "" {
		userUID = "guest"
	}
	tag, err := r.pool.Exec(ctx,
		`DELETE FROM vod.watch_history WHERE user_uid = $1`,
		userUID,
	)
	if err != nil {
		return 0, fmt.Errorf("vod: clear watch history: %w", err)
	}
	return tag.RowsAffected(), nil
}

func scanWatchHistoryItem(row rowScanner) (*vodv1.WatchHistoryItem, error) {
	var (
		item      vodv1.WatchHistoryItem
		progress  int16
		watchedAt time.Time
	)
	if err := row.Scan(
		&item.UserUid,
		&item.VideoId,
		&item.Episode,
		&item.PositionSec,
		&item.DurationSec,
		&progress,
		&item.Completed,
		&item.Title,
		&item.CoverPath,
		&watchedAt,
	); err != nil {
		return nil, err
	}
	item.ProgressPercent = int32(progress)
	if !watchedAt.IsZero() {
		item.WatchedAtUnix = watchedAt.Unix()
	}
	return &item, nil
}
