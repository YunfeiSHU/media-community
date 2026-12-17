package service_test

import (
	"context"
	"testing"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
)

type noopVodTrigger struct{}

func (noopVodTrigger) CreateVodFromDVR(_ context.Context, _, _, _ string) (string, error) {
	return "vid_stub", nil
}

func TestLiveService_ForceCutoff(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	if err := repo.CreateRoom(ctx, &livev1.LiveRoom{
		RoomId:    "room-service-cutoff",
		AnchorUid: "anchor-1",
		Title:     "service cutoff",
		StreamKey: "sk_service",
		Status:    livev1.RoomStatus_ROOM_STATUS_LIVE,
		SrsApp:    "live",
		SrsStream: "room-service-cutoff",
	}); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	uc := biz.NewLiveUsecase(repo, noopVodTrigger{}, nil, nil)
	svc := service.NewLiveService(uc)
	resp, err := svc.ForceCutoff(ctx, &livev1.ForceCutoffRequest{
		RoomId:      "room-service-cutoff",
		Reason:      "service test",
		OperatorUid: "admin-1",
	})
	if err != nil {
		t.Fatalf("service ForceCutoff failed: %v", err)
	}
	if !resp.GetDisconnected() || resp.GetElapsedMs() < 0 {
		t.Fatalf("unexpected ForceCutoff response: %+v", resp)
	}
	room, err := svc.GetRoom(ctx, &livev1.GetRoomRequest{RoomId: "room-service-cutoff"})
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if room.GetRoom().GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
		t.Fatalf("room status = %v, want BANNED", room.GetRoom().GetStatus())
	}
}
