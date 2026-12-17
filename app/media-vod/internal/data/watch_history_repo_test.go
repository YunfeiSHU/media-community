package data

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

type fakeWatchHistoryScanner struct {
	values []any
}

func (f fakeWatchHistoryScanner) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = f.values[i].(string)
		case *int32:
			*p = int32(f.values[i].(int))
		case *int16:
			*p = int16(f.values[i].(int))
		case *bool:
			*p = f.values[i].(bool)
		case *time.Time:
			*p = f.values[i].(time.Time)
		default:
			return fmt.Errorf("unsupported scan target %T", d)
		}
	}
	return nil
}

func TestScanWatchHistoryItem_MapsFields(t *testing.T) {
	watched := time.Unix(1_700_000_123, 0).UTC()
	item, err := scanWatchHistoryItem(fakeWatchHistoryScanner{values: []any{
		"u_1", "vid_1", 3, 120, 600, 20, false, "片名", "/vod-media/cover.jpg", watched,
	}})
	if err != nil {
		t.Fatalf("scanWatchHistoryItem failed: %v", err)
	}
	if item.GetUserUid() != "u_1" || item.GetVideoId() != "vid_1" || item.GetEpisode() != 3 {
		t.Fatalf("unexpected identity fields: %+v", item)
	}
	if item.GetPositionSec() != 120 || item.GetDurationSec() != 600 || item.GetProgressPercent() != 20 {
		t.Fatalf("unexpected progress fields: %+v", item)
	}
	if item.GetCompleted() || item.GetTitle() != "片名" || item.GetCoverPath() != "/vod-media/cover.jpg" {
		t.Fatalf("unexpected snapshot fields: %+v", item)
	}
	if item.GetWatchedAtUnix() != watched.Unix() {
		t.Fatalf("watched_at_unix = %d, want %d", item.GetWatchedAtUnix(), watched.Unix())
	}
}

func TestMemoryVodRepo_WatchHistoryUpsertListDeleteClear(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:  "vid_lib",
		OwnerUid: "owner",
		Title:    "片库片名",
		CoverUrl: "/vod-media/lib.jpg",
		Status:   vodv1.VideoStatus_VIDEO_STATUS_READY,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}

	first, err := repo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{
		UserUid:         "u_1",
		VideoId:         "vid_a",
		Episode:         1,
		PositionSec:     10,
		DurationSec:     100,
		ProgressPercent: 10,
		Title:           "标题A",
		CoverPath:       "/cover/a.jpg",
	})
	if err != nil {
		t.Fatalf("RecordWatchHistory first failed: %v", err)
	}
	if first.GetWatchedAtUnix() <= 0 {
		t.Fatalf("watched_at_unix should be set")
	}
	time.Sleep(3 * time.Millisecond)
	updated, err := repo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{
		UserUid:         "u_1",
		VideoId:         "vid_a",
		Episode:         2,
		PositionSec:     40,
		DurationSec:     100,
		ProgressPercent: 40,
	})
	if err != nil {
		t.Fatalf("RecordWatchHistory upsert failed: %v", err)
	}
	if updated.GetEpisode() != 2 || updated.GetPositionSec() != 40 || updated.GetProgressPercent() != 40 {
		t.Fatalf("upsert did not overwrite progress: %+v", updated)
	}
	if updated.GetTitle() != "标题A" || updated.GetCoverPath() != "/cover/a.jpg" {
		t.Fatalf("upsert should preserve title/cover snapshot: %+v", updated)
	}

	// Missing snapshot is filled from vod.videos.
	libItem, err := repo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{
		UserUid:         "u_1",
		VideoId:         "vid_lib",
		Episode:         1,
		PositionSec:     95,
		DurationSec:     100,
		ProgressPercent: 95,
		Completed:       true,
	})
	if err != nil {
		t.Fatalf("RecordWatchHistory lib failed: %v", err)
	}
	if libItem.GetTitle() != "片库片名" || libItem.GetCoverPath() != "/vod-media/lib.jpg" {
		t.Fatalf("expected snapshot fill from vod.videos, got %+v", libItem)
	}

	time.Sleep(3 * time.Millisecond)
	if _, err := repo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{
		UserUid:         "u_2",
		VideoId:         "vid_other",
		Episode:         1,
		PositionSec:     5,
		DurationSec:     50,
		ProgressPercent: 10,
		Title:           "另一个用户",
	}); err != nil {
		t.Fatalf("record other user failed: %v", err)
	}

	list, total, err := repo.ListWatchHistory(ctx, "u_1", false, 1, 1)
	if err != nil {
		t.Fatalf("ListWatchHistory failed: %v", err)
	}
	if total != 2 || len(list) != 1 || list[0].GetVideoId() != "vid_lib" {
		t.Fatalf("unexpected page 1: total=%d items=%+v", total, list)
	}
	page2, total2, err := repo.ListWatchHistory(ctx, "u_1", false, 2, 1)
	if err != nil {
		t.Fatalf("ListWatchHistory page 2 failed: %v", err)
	}
	if total2 != 2 || len(page2) != 1 || page2[0].GetVideoId() != "vid_a" {
		t.Fatalf("unexpected page 2: total=%d items=%+v", total2, page2)
	}
	unfinished, totalUnfinished, err := repo.ListWatchHistory(ctx, "u_1", true, 1, 10)
	if err != nil {
		t.Fatalf("ListWatchHistory unfinished failed: %v", err)
	}
	if totalUnfinished != 1 || len(unfinished) != 1 || unfinished[0].GetVideoId() != "vid_a" {
		t.Fatalf("unexpected unfinished filter result: total=%d items=%+v", totalUnfinished, unfinished)
	}

	// Video metadata updates are reflected in list snapshots.
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:  "vid_a",
		OwnerUid: "owner",
		Title:    "最新片名A",
		CoverUrl: "/vod-media/a-new.jpg",
		Status:   vodv1.VideoStatus_VIDEO_STATUS_READY,
	}); err != nil {
		t.Fatalf("update video failed: %v", err)
	}
	listed, _, err := repo.ListWatchHistory(ctx, "u_1", false, 1, 10)
	if err != nil {
		t.Fatalf("ListWatchHistory after video update failed: %v", err)
	}
	foundUpdated := false
	for _, entry := range listed {
		if entry.GetVideoId() == "vid_a" {
			foundUpdated = entry.GetTitle() == "最新片名A" && entry.GetCoverPath() == "/vod-media/a-new.jpg"
		}
	}
	if !foundUpdated {
		t.Fatalf("list should prefer latest vod.videos title/cover: %+v", listed)
	}

	deleted, err := repo.DeleteWatchHistoryItem(ctx, "u_1", "vid_a")
	if err != nil || !deleted {
		t.Fatalf("DeleteWatchHistoryItem = (%v, %v), want true", deleted, err)
	}
	deletedAgain, err := repo.DeleteWatchHistoryItem(ctx, "u_1", "vid_a")
	if err != nil || deletedAgain {
		t.Fatalf("second DeleteWatchHistoryItem = (%v, %v), want false", deletedAgain, err)
	}
	count, err := repo.ClearWatchHistory(ctx, "u_1")
	if err != nil || count != 1 {
		t.Fatalf("ClearWatchHistory = (%d, %v), want 1", count, err)
	}
	remaining, totalAfter, err := repo.ListWatchHistory(ctx, "u_1", false, 1, 10)
	if err != nil || len(remaining) != 0 || totalAfter != 0 {
		t.Fatalf("u_1 should be empty after clear, got %+v total=%d err=%v", remaining, totalAfter, err)
	}
	other, totalOther, err := repo.ListWatchHistory(ctx, "u_2", false, 1, 10)
	if err != nil || totalOther != 1 || len(other) != 1 {
		t.Fatalf("u_2 history must stay intact, got %+v total=%d err=%v", other, totalOther, err)
	}

	if _, err := repo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{VideoId: ""}); err == nil {
		t.Fatalf("expected error for empty video_id")
	}
	if _, err := repo.DeleteWatchHistoryItem(ctx, "u_1", " "); err == nil {
		t.Fatalf("expected error for empty delete video_id")
	}
}

func TestMemoryVodRepo_WatchHistoryConcurrent(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	const workers = 12
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			videoID := fmt.Sprintf("vid_concurrent_%02d", i%4)
			for round := 0; round < 10; round++ {
				if _, err := repo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{
					UserUid:         "u_race",
					VideoId:         videoID,
					Episode:         1,
					PositionSec:     int32(round * 5),
					DurationSec:     100,
					ProgressPercent: int32(round * 5),
					Title:           "并发片",
				}); err != nil {
					t.Errorf("concurrent record failed: %v", err)
					return
				}
				if _, _, err := repo.ListWatchHistory(ctx, "u_race", false, 1, 10); err != nil {
					t.Errorf("concurrent list failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	items, total, err := repo.ListWatchHistory(ctx, "u_race", false, 1, 10)
	if err != nil {
		t.Fatalf("ListWatchHistory failed: %v", err)
	}
	if total != 4 || len(items) != 4 {
		t.Fatalf("expected 4 unique concurrent upserts, got total=%d len=%d", total, len(items))
	}
	// Concurrent delete/clear remains race-free.
	var delWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		i := i
		delWG.Add(1)
		go func() {
			defer delWG.Done()
			videoID := fmt.Sprintf("vid_concurrent_%02d", i%4)
			_, _ = repo.DeleteWatchHistoryItem(ctx, "u_race", videoID)
			if i%5 == 0 {
				_, _ = repo.ClearWatchHistory(ctx, "u_race")
			}
		}()
	}
	delWG.Wait()
	_, finalTotal, err := repo.ListWatchHistory(ctx, "u_race", false, 1, 10)
	if err != nil {
		t.Fatalf("final list failed: %v", err)
	}
	if finalTotal < 0 || finalTotal > 4 {
		t.Fatalf("unexpected final total %d", finalTotal)
	}
}

func TestPostgresVodRepo_WatchHistoryRequiresPool(t *testing.T) {
	ctx := context.Background()
	var nilRepo *PostgresVodRepo
	if _, err := nilRepo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{VideoId: "vid"}); err == nil {
		t.Fatalf("expected error for nil repo")
	}
	if _, _, err := nilRepo.ListWatchHistory(ctx, "guest", false, 1, 20); err == nil {
		t.Fatalf("expected error for nil repo list")
	}
	if _, err := nilRepo.DeleteWatchHistoryItem(ctx, "guest", "vid"); err == nil {
		t.Fatalf("expected error for nil repo delete")
	}
	if _, err := nilRepo.ClearWatchHistory(ctx, "guest"); err == nil {
		t.Fatalf("expected error for nil repo clear")
	}

	repo := NewPostgresVodRepo(nil)
	if _, err := repo.RecordWatchHistory(ctx, &vodv1.WatchHistoryItem{VideoId: "vid"}); err == nil {
		t.Fatalf("expected error for nil pool record")
	}
	if _, _, err := repo.ListWatchHistory(ctx, "guest", false, 1, 20); err == nil {
		t.Fatalf("expected error for nil pool list")
	}
	if _, err := repo.DeleteWatchHistoryItem(ctx, "guest", "vid"); err == nil {
		t.Fatalf("expected error for nil pool delete")
	}
	if _, err := repo.ClearWatchHistory(ctx, "guest"); err == nil {
		t.Fatalf("expected error for nil pool clear")
	}
}
