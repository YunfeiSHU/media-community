package biz_test

import (
	"context"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
)

func newWatchHistoryUsecase() (*biz.VodUsecase, *data.MemoryVodRepo) {
	repo := data.NewMemoryVodRepo()
	uc := biz.NewVodUsecase(repo, data.NewMinioStorageSigner(), data.NewLocalTemporalClient())
	return uc, repo
}

func TestVodUsecase_RecordWatchHistory_ValidationAndProgress(t *testing.T) {
	ctx := context.Background()
	uc, _ := newWatchHistoryUsecase()

	if _, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{VideoId: "   "}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for empty video_id, got %v", err)
	}

	resp, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		VideoId:     " vid_norm ",
		Episode:     0,
		PositionSec: -10,
		DurationSec: -5,
		Title:       "  Demo Movie  ",
		CoverPath:   "  /vod-media/cover.jpg ",
	})
	if err != nil {
		t.Fatalf("RecordWatchHistory failed: %v", err)
	}
	item := resp.GetItem()
	if item.GetUserUid() != "guest" {
		t.Fatalf("user_uid = %q, want guest fallback", item.GetUserUid())
	}
	if item.GetVideoId() != "vid_norm" {
		t.Fatalf("video_id = %q, want trimmed vid_norm", item.GetVideoId())
	}
	if item.GetEpisode() != 1 {
		t.Fatalf("episode = %d, want normalized 1", item.GetEpisode())
	}
	if item.GetPositionSec() != 0 || item.GetDurationSec() != 0 {
		t.Fatalf("negative position/duration should normalize to 0, got %d/%d", item.GetPositionSec(), item.GetDurationSec())
	}
	if item.GetProgressPercent() != 0 || item.GetCompleted() {
		t.Fatalf("zero duration should have 0%% and not completed, got %d completed=%v", item.GetProgressPercent(), item.GetCompleted())
	}
	if item.GetTitle() != "Demo Movie" || item.GetCoverPath() != "/vod-media/cover.jpg" {
		t.Fatalf("unexpected snapshot title/cover: %q / %q", item.GetTitle(), item.GetCoverPath())
	}
	if item.GetWatchedAtUnix() <= 0 {
		t.Fatalf("watched_at_unix should be populated, got %d", item.GetWatchedAtUnix())
	}

	clamped, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_1",
		VideoId:     "vid_clamp",
		Episode:     3,
		PositionSec: 500,
		DurationSec: 100,
	})
	if err != nil {
		t.Fatalf("RecordWatchHistory clamp failed: %v", err)
	}
	if clamped.GetItem().GetPositionSec() != 100 || clamped.GetItem().GetProgressPercent() != 100 || !clamped.GetItem().GetCompleted() {
		t.Fatalf("position should clamp to duration: %+v", clamped.GetItem())
	}

	rounded, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_1",
		VideoId:     "vid_round",
		PositionSec: 2,
		DurationSec: 3,
	})
	if err != nil {
		t.Fatalf("RecordWatchHistory rounding failed: %v", err)
	}
	if rounded.GetItem().GetProgressPercent() != 67 || rounded.GetItem().GetCompleted() {
		t.Fatalf("2/3 should round to 67%% and be unfinished: %+v", rounded.GetItem())
	}

	below, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_1",
		VideoId:     "vid_94",
		PositionSec: 94,
		DurationSec: 100,
	})
	if err != nil || below.GetItem().GetProgressPercent() != 94 || below.GetItem().GetCompleted() {
		t.Fatalf("94%% must stay unfinished: %+v err=%v", below.GetItem(), err)
	}

	atThreshold, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_1",
		VideoId:     "vid_95",
		PositionSec: 95,
		DurationSec: 100,
	})
	if err != nil || atThreshold.GetItem().GetProgressPercent() != 95 || !atThreshold.GetItem().GetCompleted() {
		t.Fatalf("95%% should auto-complete: %+v err=%v", atThreshold.GetItem(), err)
	}
}

func TestVodUsecase_WatchHistoryUpsertListFilterDeleteClear(t *testing.T) {
	ctx := context.Background()
	uc, repo := newWatchHistoryUsecase()

	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:  "vid_lib",
		OwnerUid: "owner",
		Title:    "片库原始标题",
		CoverUrl: "/vod-media/original.jpg",
		Status:   vodv1.VideoStatus_VIDEO_STATUS_READY,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}

	// Snapshot fallback from vod.videos when request omits title/cover.
	libResp, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_a",
		VideoId:     "vid_lib",
		Episode:     2,
		PositionSec: 30,
		DurationSec: 100,
	})
	if err != nil {
		t.Fatalf("record library fallback failed: %v", err)
	}
	if libResp.GetItem().GetTitle() != "片库原始标题" || libResp.GetItem().GetCoverPath() != "/vod-media/original.jpg" {
		t.Fatalf("expected snapshot filled from vod.videos, got %+v", libResp.GetItem())
	}

	// Upsert same (user, video) preserves existing non-empty snapshot.
	first, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_a",
		VideoId:     "vid_one",
		Episode:     1,
		PositionSec: 10,
		DurationSec: 100,
		Title:       "已保存片名",
		CoverPath:   "/vod-media/one.jpg",
	})
	if err != nil {
		t.Fatalf("record first failed: %v", err)
	}
	time.Sleep(3 * time.Millisecond)
	second, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_a",
		VideoId:     "vid_one",
		Episode:     2,
		PositionSec: 60,
		DurationSec: 100,
	})
	if err != nil {
		t.Fatalf("upsert second failed: %v", err)
	}
	if second.GetItem().GetEpisode() != 2 || second.GetItem().GetPositionSec() != 60 || second.GetItem().GetProgressPercent() != 60 {
		t.Fatalf("upsert did not overwrite progress: %+v", second.GetItem())
	}
	if second.GetItem().GetTitle() != "已保存片名" || second.GetItem().GetCoverPath() != "/vod-media/one.jpg" {
		t.Fatalf("upsert should preserve snapshot title/cover: %+v", second.GetItem())
	}
	if second.GetItem().GetWatchedAtUnix() < first.GetItem().GetWatchedAtUnix() {
		t.Fatalf("watched_at should not move backwards")
	}

	// Another video + completed video (for filter test) + another user isolation.
	time.Sleep(3 * time.Millisecond)
	if _, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_a",
		VideoId:     "vid_done",
		Episode:     1,
		PositionSec: 99,
		DurationSec: 100,
		Title:       "看完的片",
	}); err != nil {
		t.Fatalf("record done failed: %v", err)
	}
	time.Sleep(3 * time.Millisecond)
	if _, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     "u_b",
		VideoId:     "vid_other",
		Episode:     1,
		PositionSec: 20,
		DurationSec: 100,
		Title:       "别人的片",
	}); err != nil {
		t.Fatalf("record other user failed: %v", err)
	}

	// Latest video metadata is preferred in list responses.
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:  "vid_one",
		OwnerUid: "owner",
		Title:    "更新后的片名",
		CoverUrl: "/vod-media/new.jpg",
		Status:   vodv1.VideoStatus_VIDEO_STATUS_READY,
	}); err != nil {
		t.Fatalf("Replace video failed: %v", err)
	}

	list, err := uc.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{
		UserUid: "u_a",
		Page:    &commonv1.PageRequest{Page: 1, PageSize: 2},
	})
	if err != nil {
		t.Fatalf("ListWatchHistory failed: %v", err)
	}
	if list.GetPage().GetTotal() != 3 || len(list.GetItems()) != 2 {
		t.Fatalf("unexpected page total/size: %+v", list.GetPage())
	}
	// Most recent first: vid_done, vid_one, vid_lib.
	if list.GetItems()[0].GetVideoId() != "vid_done" || list.GetItems()[1].GetVideoId() != "vid_one" {
		t.Fatalf("unexpected desc order: %s, %s", list.GetItems()[0].GetVideoId(), list.GetItems()[1].GetVideoId())
	}
	if list.GetItems()[1].GetTitle() != "更新后的片名" || list.GetItems()[1].GetCoverPath() != "/vod-media/new.jpg" {
		t.Fatalf("expected latest video metadata in list: %+v", list.GetItems()[1])
	}

	// Second page returns remaining item.
	page2, err := uc.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{
		UserUid: "u_a",
		Page:    &commonv1.PageRequest{Page: 2, PageSize: 2},
	})
	if err != nil {
		t.Fatalf("ListWatchHistory page 2 failed: %v", err)
	}
	if len(page2.GetItems()) != 1 || page2.GetItems()[0].GetVideoId() != "vid_lib" {
		t.Fatalf("unexpected page 2 items: %+v", page2.GetItems())
	}

	unfinished, err := uc.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{
		UserUid:        "u_a",
		OnlyUnfinished: true,
	})
	if err != nil {
		t.Fatalf("ListWatchHistory unfinished failed: %v", err)
	}
	if unfinished.GetPage().GetTotal() != 2 {
		t.Fatalf("unfinished total = %d, want 2", unfinished.GetPage().GetTotal())
	}
	for _, item := range unfinished.GetItems() {
		if item.GetCompleted() {
			t.Fatalf("only_unfinished returned completed item: %+v", item)
		}
	}

	// Delete item reports real state.
	delResp, err := uc.DeleteWatchHistoryItem(ctx, &vodv1.DeleteWatchHistoryItemRequest{UserUid: "u_a", VideoId: "vid_one"})
	if err != nil || !delResp.GetDeleted() {
		t.Fatalf("delete existing item = (%+v, %v), want deleted", delResp, err)
	}
	delAgain, err := uc.DeleteWatchHistoryItem(ctx, &vodv1.DeleteWatchHistoryItemRequest{UserUid: "u_a", VideoId: "vid_one"})
	if err != nil || delAgain.GetDeleted() {
		t.Fatalf("delete missing item = (%+v, %v), want false", delAgain, err)
	}
	if _, err := uc.DeleteWatchHistoryItem(ctx, &vodv1.DeleteWatchHistoryItemRequest{UserUid: "u_a", VideoId: " "}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for empty delete video_id, got %v", err)
	}

	// Clear only affects the requested user.
	clearResp, err := uc.ClearWatchHistory(ctx, &vodv1.ClearWatchHistoryRequest{UserUid: "u_a"})
	if err != nil || clearResp.GetDeletedCount() != 2 {
		t.Fatalf("clear = (%+v, %v), want deleted_count 2", clearResp, err)
	}
	afterClear, err := uc.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{UserUid: "u_a"})
	if err != nil || len(afterClear.GetItems()) != 0 || afterClear.GetPage().GetTotal() != 0 {
		t.Fatalf("u_a history should be empty after clear: %+v err=%v", afterClear, err)
	}
	otherUser, err := uc.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{UserUid: "u_b"})
	if err != nil || len(otherUser.GetItems()) != 1 || otherUser.GetItems()[0].GetVideoId() != "vid_other" {
		t.Fatalf("clear leaked across users: %+v err=%v", otherUser, err)
	}

	// Empty user_uid falls back to guest for list/clear too.
	if _, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{VideoId: "vid_guest", PositionSec: 5, DurationSec: 50}); err != nil {
		t.Fatalf("record guest failed: %v", err)
	}
	guestList, err := uc.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{})
	if err != nil || len(guestList.GetItems()) != 1 || guestList.GetItems()[0].GetUserUid() != "guest" {
		t.Fatalf("expected default guest history, got %+v err=%v", guestList, err)
	}
	guestClear, err := uc.ClearWatchHistory(ctx, &vodv1.ClearWatchHistoryRequest{})
	if err != nil || guestClear.GetDeletedCount() != 1 {
		t.Fatalf("guest clear = (%+v, %v), want 1", guestClear, err)
	}
}

type repoWithoutWatchHistory struct {
	biz.VodRepo
}

func TestVodUsecase_WatchHistoryRequiresStore(t *testing.T) {
	ctx := context.Background()
	uc := biz.NewVodUsecase(
		repoWithoutWatchHistory{VodRepo: data.NewMemoryVodRepo()},
		data.NewMinioStorageSigner(),
		data.NewLocalTemporalClient(),
	)
	if _, err := uc.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{VideoId: "vid_1"}); err == nil {
		t.Fatalf("expected error when repo lacks WatchHistoryStore")
	}
	if _, err := uc.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{}); err == nil {
		t.Fatalf("expected error when repo lacks WatchHistoryStore")
	}
	if _, err := uc.DeleteWatchHistoryItem(ctx, &vodv1.DeleteWatchHistoryItemRequest{VideoId: "vid_1"}); err == nil {
		t.Fatalf("expected error when repo lacks WatchHistoryStore")
	}
	if _, err := uc.ClearWatchHistory(ctx, &vodv1.ClearWatchHistoryRequest{}); err == nil {
		t.Fatalf("expected error when repo lacks WatchHistoryStore")
	}

	empty := &biz.VodUsecase{}
	if _, err := empty.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{}); err == nil {
		t.Fatalf("expected error for empty usecase")
	}
}
