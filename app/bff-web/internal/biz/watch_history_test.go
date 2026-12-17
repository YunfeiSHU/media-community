package biz_test

import (
	"context"
	"errors"
	"testing"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
)

func TestBffUsecase_WatchHistoryWebForwardsCallerUID(t *testing.T) {
	vodClient := &stubVodClient{
		recordHistoryResp: &vodv1.RecordWatchHistoryResponse{
			Item: &vodv1.WatchHistoryItem{
				UserUid:         "u-88",
				VideoId:         "vid_1",
				Episode:         2,
				PositionSec:     120,
				DurationSec:     600,
				ProgressPercent: 20,
				Title:           "影片",
				CoverPath:       "/vod-media/cover.jpg",
				WatchedAtUnix:   1_700_000_000,
			},
		},
		listHistoryResp: &vodv1.ListWatchHistoryResponse{
			Items: []*vodv1.WatchHistoryItem{{VideoId: "vid_1", Title: "影片"}},
			Page:  &commonv1.PageResponse{Page: 2, PageSize: 10, Total: 21},
		},
		deleteHistoryResp: &vodv1.DeleteWatchHistoryItemResponse{Deleted: true},
		clearHistoryResp:  &vodv1.ClearWatchHistoryResponse{DeletedCount: 3},
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-88"})

	recordResp, err := uc.RecordVodWatchHistory(ctx, &bffwebv1.RecordVodWatchHistoryRequest{
		VideoId:     "vid_1",
		Episode:     2,
		PositionSec: 120,
		DurationSec: 600,
		Title:       "影片",
		CoverPath:   "/vod-media/cover.jpg",
	})
	if err != nil {
		t.Fatalf("RecordVodWatchHistory failed: %v", err)
	}
	if recordResp.GetItem().GetUserUid() != "u-88" || recordResp.GetItem().GetVideoId() != "vid_1" {
		t.Fatalf("unexpected record response: %+v", recordResp.GetItem())
	}
	recordReq := vodClient.lastRecordHistoryReq
	if recordReq.GetUserUid() != "u-88" || recordReq.GetVideoId() != "vid_1" || recordReq.GetEpisode() != 2 ||
		recordReq.GetPositionSec() != 120 || recordReq.GetDurationSec() != 600 ||
		recordReq.GetTitle() != "影片" || recordReq.GetCoverPath() != "/vod-media/cover.jpg" {
		t.Fatalf("record request fields not forwarded: %+v", recordReq)
	}
	if !vodClient.historyDeadlineSeen {
		t.Fatalf("expected downstream context deadline boundary")
	}

	listResp, err := uc.ListVodWatchHistory(ctx, &bffwebv1.ListVodWatchHistoryRequest{
		Page:           &commonv1.PageRequest{Page: 2, PageSize: 10},
		OnlyUnfinished: true,
	})
	if err != nil {
		t.Fatalf("ListVodWatchHistory failed: %v", err)
	}
	if len(listResp.GetItems()) != 1 || listResp.GetItems()[0].GetVideoId() != "vid_1" {
		t.Fatalf("unexpected list response: %+v", listResp)
	}
	if listResp.GetPage().GetTotal() != 21 || listResp.GetPage().GetPage() != 2 {
		t.Fatalf("page not forwarded: %+v", listResp.GetPage())
	}
	listReq := vodClient.lastListHistoryReq
	if listReq.GetUserUid() != "u-88" || listReq.GetOnlyUnfinished() != true ||
		listReq.GetPage().GetPage() != 2 || listReq.GetPage().GetPageSize() != 10 {
		t.Fatalf("list request fields not forwarded: %+v", listReq)
	}

	deleteResp, err := uc.DeleteVodWatchHistory(ctx, &bffwebv1.DeleteVodWatchHistoryRequest{VideoId: "vid_1"})
	if err != nil || !deleteResp.GetDeleted() {
		t.Fatalf("DeleteVodWatchHistory = (%+v, %v), want deleted", deleteResp, err)
	}
	if vodClient.lastDeleteHistoryReq.GetUserUid() != "u-88" || vodClient.lastDeleteHistoryReq.GetVideoId() != "vid_1" {
		t.Fatalf("delete request not forwarded: %+v", vodClient.lastDeleteHistoryReq)
	}

	clearResp, err := uc.ClearVodWatchHistory(ctx, &bffwebv1.ClearVodWatchHistoryRequest{})
	if err != nil || clearResp.GetDeletedCount() != 3 {
		t.Fatalf("ClearVodWatchHistory = (%+v, %v), want count 3", clearResp, err)
	}
	if vodClient.lastClearHistoryReq.GetUserUid() != "u-88" {
		t.Fatalf("clear request user not forwarded: %+v", vodClient.lastClearHistoryReq)
	}
}

func TestBffUsecase_WatchHistoryGuestFallbackAndValidation(t *testing.T) {
	vodClient := &stubVodClient{}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := context.Background()

	if _, err := uc.RecordVodWatchHistory(ctx, &bffwebv1.RecordVodWatchHistoryRequest{VideoId: "vid_guest"}); err != nil {
		t.Fatalf("guest record failed: %v", err)
	}
	if vodClient.lastRecordHistoryReq.GetUserUid() != "guest" {
		t.Fatalf("unauthenticated record user_uid = %q, want guest", vodClient.lastRecordHistoryReq.GetUserUid())
	}
	if _, err := uc.ListVodWatchHistory(ctx, &bffwebv1.ListVodWatchHistoryRequest{}); err != nil {
		t.Fatalf("guest list failed: %v", err)
	}
	if vodClient.lastListHistoryReq.GetUserUid() != "guest" {
		t.Fatalf("unauthenticated list user_uid = %q, want guest", vodClient.lastListHistoryReq.GetUserUid())
	}

	callsBefore := vodClient.historyCalls
	if _, err := uc.RecordVodWatchHistory(ctx, &bffwebv1.RecordVodWatchHistoryRequest{}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for empty record video_id, got %v", err)
	}
	if _, err := uc.DeleteVodWatchHistory(ctx, &bffwebv1.DeleteVodWatchHistoryRequest{VideoId: "  "}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for empty delete video_id, got %v", err)
	}
	if vodClient.historyCalls != callsBefore {
		t.Fatalf("validation errors must not call downstream")
	}
}

func TestBffUsecase_WatchHistoryPropagatesErrors(t *testing.T) {
	downstreamErr := errors.New("vod unavailable")
	vodClient := &stubVodClient{historyErr: downstreamErr}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := context.Background()

	if _, err := uc.RecordVodWatchHistory(ctx, &bffwebv1.RecordVodWatchHistoryRequest{VideoId: "vid_1"}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected downstream error, got %v", err)
	}
	if _, err := uc.ListVodWatchHistory(ctx, &bffwebv1.ListVodWatchHistoryRequest{}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected downstream error, got %v", err)
	}
	if _, err := uc.DeleteVodWatchHistory(ctx, &bffwebv1.DeleteVodWatchHistoryRequest{VideoId: "vid_1"}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected downstream error, got %v", err)
	}
	if _, err := uc.ClearVodWatchHistory(ctx, &bffwebv1.ClearVodWatchHistoryRequest{}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected downstream error, got %v", err)
	}

	noVod := biz.NewBffUsecase(biz.DownstreamClients{})
	if _, err := noVod.ListVodWatchHistory(ctx, &bffwebv1.ListVodWatchHistoryRequest{}); err == nil {
		t.Fatalf("expected error when vod client is nil")
	}
}
