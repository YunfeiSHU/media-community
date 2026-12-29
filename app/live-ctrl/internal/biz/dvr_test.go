package biz_test

import (
	"context"
	"sync/atomic"
	"testing"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
)

type countingVodTrigger struct {
	calls atomic.Int32
}

func (c *countingVodTrigger) CreateVodFromDVR(_ context.Context, _, _, _ string) (string, error) {
	c.calls.Add(1)
	return "vid_dvr_dedup_1", nil
}

func TestOnSrsDvr_DeduplicatesPerRoomAndFile(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	trigger := &countingVodTrigger{}
	uc := biz.NewLiveUsecase(repo, trigger, nil, nil)

	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid: "anchor-dvr",
		Title:     "DVR 去重测试",
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	room := created.GetRoom()

	req := &livev1.OnSrsDvrRequest{
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
		File:   "./objs/nginx/html/dvr/live/" + room.GetRoomId() + "/1700000001.mp4",
	}
	resp1, err := uc.OnSrsDvr(ctx, req)
	if err != nil || resp1.GetCode() != 0 || resp1.GetMessage() != "ok" {
		t.Fatalf("first OnSrsDvr = (%+v, %v), want code=0 ok", resp1, err)
	}
	resp2, err := uc.OnSrsDvr(ctx, req)
	if err != nil || resp2.GetCode() != 0 || resp2.GetMessage() != "duplicate" {
		t.Fatalf("second OnSrsDvr = (%+v, %v), want code=0 duplicate", resp2, err)
	}
	if trigger.calls.Load() != 1 {
		t.Fatalf("CreateVodFromDVR calls = %d, want 1", trigger.calls.Load())
	}
}
