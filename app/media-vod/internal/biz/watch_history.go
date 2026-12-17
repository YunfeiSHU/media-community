package biz

import (
	"context"
	"math"
	"strings"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

const (
	defaultWatchHistoryUserUID = "guest"
	watchCompletedPercent      = 95
)

// WatchHistoryStore is an optional extension implemented by durable repos that
// persist per-user VOD watch history and resume positions.
type WatchHistoryStore interface {
	RecordWatchHistory(ctx context.Context, item *vodv1.WatchHistoryItem) (*vodv1.WatchHistoryItem, error)
	ListWatchHistory(ctx context.Context, userUID string, onlyUnfinished bool, page, pageSize int32) ([]*vodv1.WatchHistoryItem, int64, error)
	DeleteWatchHistoryItem(ctx context.Context, userUID, videoID string) (bool, error)
	ClearWatchHistory(ctx context.Context, userUID string) (int64, error)
}

func normalizeWatchHistoryUserUID(uid string) string {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return defaultWatchHistoryUserUID
	}
	return uid
}

func computeWatchProgress(positionSec, durationSec int32) (int32, int32, bool) {
	if positionSec < 0 {
		positionSec = 0
	}
	if durationSec < 0 {
		durationSec = 0
	}
	if durationSec > 0 && positionSec > durationSec {
		positionSec = durationSec
	}
	if durationSec == 0 {
		return positionSec, 0, false
	}
	percent := int32(math.Round(float64(positionSec) * 100 / float64(durationSec)))
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	return positionSec, percent, percent >= watchCompletedPercent
}

func (uc *VodUsecase) watchHistoryStore() (WatchHistoryStore, error) {
	if uc == nil || uc.repo == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("watch history store is not configured")
	}
	store, ok := uc.repo.(WatchHistoryStore)
	if !ok || store == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("watch history store is not configured")
	}
	return store, nil
}

// RecordWatchHistory validates/normalizes watch progress and upserts the item.
func (uc *VodUsecase) RecordWatchHistory(ctx context.Context, req *vodv1.RecordWatchHistoryRequest) (*vodv1.RecordWatchHistoryResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	store, err := uc.watchHistoryStore()
	if err != nil {
		return nil, err
	}

	episode := req.GetEpisode()
	if episode <= 0 {
		episode = 1
	}
	positionSec := req.GetPositionSec()
	if positionSec < 0 {
		positionSec = 0
	}
	durationSec := req.GetDurationSec()
	if durationSec < 0 {
		durationSec = 0
	}
	positionSec, progressPercent, completed := computeWatchProgress(positionSec, durationSec)

	item := &vodv1.WatchHistoryItem{
		UserUid:         normalizeWatchHistoryUserUID(req.GetUserUid()),
		VideoId:         videoID,
		Episode:         episode,
		PositionSec:     positionSec,
		DurationSec:     durationSec,
		ProgressPercent: progressPercent,
		Completed:       completed,
		Title:           strings.TrimSpace(req.GetTitle()),
		CoverPath:       strings.TrimSpace(req.GetCoverPath()),
	}
	stored, err := store.RecordWatchHistory(ctx, item)
	if err != nil {
		return nil, err
	}
	return &vodv1.RecordWatchHistoryResponse{Item: stored}, nil
}

// ListWatchHistory returns a user's watch history ordered by most recent watch.
func (uc *VodUsecase) ListWatchHistory(ctx context.Context, req *vodv1.ListWatchHistoryRequest) (*vodv1.ListWatchHistoryResponse, error) {
	store, err := uc.watchHistoryStore()
	if err != nil {
		return nil, err
	}
	page := int32(1)
	pageSize := int32(20)
	if req.GetPage() != nil {
		if req.GetPage().GetPage() > 0 {
			page = req.GetPage().GetPage()
		}
		if req.GetPage().GetPageSize() > 0 && req.GetPage().GetPageSize() <= 100 {
			pageSize = req.GetPage().GetPageSize()
		}
	}
	items, total, err := store.ListWatchHistory(
		ctx,
		normalizeWatchHistoryUserUID(req.GetUserUid()),
		req.GetOnlyUnfinished(),
		page,
		pageSize,
	)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []*vodv1.WatchHistoryItem{}
	}
	return &vodv1.ListWatchHistoryResponse{
		Items: items,
		Page: &commonv1.PageResponse{
			Page:     page,
			PageSize: pageSize,
			Total:    total,
		},
	}, nil
}

// DeleteWatchHistoryItem deletes a single video entry for a user.
func (uc *VodUsecase) DeleteWatchHistoryItem(ctx context.Context, req *vodv1.DeleteWatchHistoryItemRequest) (*vodv1.DeleteWatchHistoryItemResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	store, err := uc.watchHistoryStore()
	if err != nil {
		return nil, err
	}
	deleted, err := store.DeleteWatchHistoryItem(ctx, normalizeWatchHistoryUserUID(req.GetUserUid()), videoID)
	if err != nil {
		return nil, err
	}
	return &vodv1.DeleteWatchHistoryItemResponse{Deleted: deleted}, nil
}

// ClearWatchHistory deletes every watch history entry for a user.
func (uc *VodUsecase) ClearWatchHistory(ctx context.Context, req *vodv1.ClearWatchHistoryRequest) (*vodv1.ClearWatchHistoryResponse, error) {
	store, err := uc.watchHistoryStore()
	if err != nil {
		return nil, err
	}
	deletedCount, err := store.ClearWatchHistory(ctx, normalizeWatchHistoryUserUID(req.GetUserUid()))
	if err != nil {
		return nil, err
	}
	return &vodv1.ClearWatchHistoryResponse{DeletedCount: deletedCount}, nil
}
