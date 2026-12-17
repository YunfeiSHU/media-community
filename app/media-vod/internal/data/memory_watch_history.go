package data

import (
	"context"
	"sort"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"google.golang.org/protobuf/proto"
)

var _ biz.WatchHistoryStore = (*MemoryVodRepo)(nil)

func watchHistoryKey(userUID, videoID string) string {
	return userUID + "\x00" + videoID
}

// RecordWatchHistory idempotently upserts watch progress for the in-memory repo.
func (r *MemoryVodRepo) RecordWatchHistory(_ context.Context, item *vodv1.WatchHistoryItem) (*vodv1.WatchHistoryItem, error) {
	if item == nil || strings.TrimSpace(item.GetVideoId()) == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	userUID := strings.TrimSpace(item.GetUserUid())
	if userUID == "" {
		userUID = "guest"
	}
	videoID := strings.TrimSpace(item.GetVideoId())

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.watchHistory == nil {
		r.watchHistory = make(map[string]*memoryWatchHistory)
	}

	next := proto.Clone(item).(*vodv1.WatchHistoryItem)
	next.UserUid = userUID
	next.VideoId = videoID
	key := watchHistoryKey(userUID, videoID)
	if existing, ok := r.watchHistory[key]; ok && existing != nil && existing.item != nil {
		if next.Title == "" {
			next.Title = existing.item.GetTitle()
		}
		if next.CoverPath == "" {
			next.CoverPath = existing.item.GetCoverPath()
		}
	}
	if next.Title == "" || next.CoverPath == "" {
		if video, ok := r.videos[videoID]; ok && video != nil {
			if next.Title == "" {
				next.Title = video.GetTitle()
			}
			if next.CoverPath == "" {
				next.CoverPath = video.GetCoverUrl()
			}
		}
	}
	now := time.Now()
	next.WatchedAtUnix = now.Unix()
	r.watchSeq++
	r.watchHistory[key] = &memoryWatchHistory{item: next, watchedAt: now, seq: r.watchSeq}
	return proto.Clone(next).(*vodv1.WatchHistoryItem), nil
}

// ListWatchHistory returns history ordered by most recent watch time descending.
func (r *MemoryVodRepo) ListWatchHistory(_ context.Context, userUID string, onlyUnfinished bool, page, pageSize int32) ([]*vodv1.WatchHistoryItem, int64, error) {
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

	r.mu.RLock()
	defer r.mu.RUnlock()

	type historyRow struct {
		item      *vodv1.WatchHistoryItem
		watchedAt time.Time
		seq       uint64
	}
	rows := make([]historyRow, 0)
	for _, entry := range r.watchHistory {
		if entry == nil || entry.item == nil {
			continue
		}
		if entry.item.GetUserUid() != userUID {
			continue
		}
		if onlyUnfinished && entry.item.GetCompleted() {
			continue
		}
		clone := proto.Clone(entry.item).(*vodv1.WatchHistoryItem)
		if video, ok := r.videos[clone.GetVideoId()]; ok && video != nil {
			if title := video.GetTitle(); title != "" {
				clone.Title = title
			}
			if cover := video.GetCoverUrl(); cover != "" {
				clone.CoverPath = cover
			}
		}
		rows = append(rows, historyRow{item: clone, watchedAt: entry.watchedAt, seq: entry.seq})
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].watchedAt.Equal(rows[j].watchedAt) {
			return rows[i].watchedAt.After(rows[j].watchedAt)
		}
		if rows[i].seq != rows[j].seq {
			return rows[i].seq > rows[j].seq
		}
		return rows[i].item.GetVideoId() < rows[j].item.GetVideoId()
	})

	total := int64(len(rows))
	start := int64(page-1) * int64(pageSize)
	if start >= total {
		return []*vodv1.WatchHistoryItem{}, total, nil
	}
	end := start + int64(pageSize)
	if end > total {
		end = total
	}
	items := make([]*vodv1.WatchHistoryItem, 0, int(end-start))
	for _, row := range rows[int(start):int(end)] {
		items = append(items, row.item)
	}
	return items, total, nil
}

// DeleteWatchHistoryItem removes a single entry and reports whether it existed.
func (r *MemoryVodRepo) DeleteWatchHistoryItem(_ context.Context, userUID, videoID string) (bool, error) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return false, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	userUID = strings.TrimSpace(userUID)
	if userUID == "" {
		userUID = "guest"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := watchHistoryKey(userUID, videoID)
	if _, ok := r.watchHistory[key]; !ok {
		return false, nil
	}
	delete(r.watchHistory, key)
	return true, nil
}

// ClearWatchHistory removes every entry for a user and returns the deleted count.
func (r *MemoryVodRepo) ClearWatchHistory(_ context.Context, userUID string) (int64, error) {
	userUID = strings.TrimSpace(userUID)
	if userUID == "" {
		userUID = "guest"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	for key, entry := range r.watchHistory {
		if entry == nil || entry.item == nil {
			continue
		}
		if entry.item.GetUserUid() != userUID {
			continue
		}
		delete(r.watchHistory, key)
		count++
	}
	return count, nil
}
