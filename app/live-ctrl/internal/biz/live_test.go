package biz_test

import (
	"context"
	"testing"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
)

type stubVodTrigger struct {
	called int
	last   string
}

func (s *stubVodTrigger) CreateVodFromDVR(_ context.Context, _, _, filePath string) (string, error) {
	s.called++
	s.last = filePath
	return "vid_dvr_001", nil
}

func TestLiveUsecase_PublishAuthUnpublishAndDVR(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	vodTrig := &stubVodTrigger{}
	uc := biz.NewLiveUsecase(repo, vodTrig, data.NewSRSStreamController(), nil)

	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-1",
		Title:       "Go Live Stream",
		MaxMicSlots: 6,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	rm := created.GetRoom()

	// Reject wrong stream key
	badPub, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:    rm.GetSrsApp(),
		Stream: rm.GetSrsStream(),
		Param:  "?key=wrong_key",
	})
	if err != nil || badPub.GetCode() == 0 {
		t.Fatalf("expected non-zero rejection for bad key, got %+v err=%v", badPub, err)
	}

	// Accept valid stream key
	goodPub, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      rm.GetSrsApp(),
		Stream:   rm.GetSrsStream(),
		ClientId: "srs-client-9",
		Param:    "?key=" + rm.GetStreamKey(),
	})
	if err != nil || goodPub.GetCode() != 0 {
		t.Fatalf("expected code 0 for valid key, got %+v err=%v", goodPub, err)
	}
	got, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if got.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("expected LIVE status, got %v", got.GetStatus())
	}

	// DVR recording converts to VOD
	dvrResp, err := uc.OnSrsDvr(ctx, &livev1.OnSrsDvrRequest{
		App:    rm.GetSrsApp(),
		Stream: rm.GetSrsStream(),
		File:   "/data/dvr/room1.mp4",
	})
	if err != nil || dvrResp.GetCode() != 0 || vodTrig.called != 1 {
		t.Fatalf("DVR conversion failed: resp=%+v called=%d err=%v", dvrResp, vodTrig.called, err)
	}
	gotAfterDVR, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if gotAfterDVR.GetDvrVideoId() != "vid_dvr_001" {
		t.Fatalf("expected dvr_video_id vid_dvr_001, got %s", gotAfterDVR.GetDvrVideoId())
	}

	// Unpublish transitions back to IDLE
	_, err = uc.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{
		App:    rm.GetSrsApp(),
		Stream: rm.GetSrsStream(),
	})
	if err != nil {
		t.Fatalf("OnSrsUnpublish failed: %v", err)
	}
	gotIdle, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if gotIdle.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("expected IDLE after unpublish, got %v", gotIdle.GetStatus())
	}
}
