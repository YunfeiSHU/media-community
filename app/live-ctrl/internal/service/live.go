package service

import (
	"context"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
)

// LiveService implements gRPC & SRS/LiveKit internal webhook endpoints.
type LiveService struct {
	livev1.UnimplementedLiveServiceServer
	uc *biz.LiveUsecase
}

// NewLiveService constructs LiveService.
func NewLiveService(uc *biz.LiveUsecase) *LiveService {
	return &LiveService{uc: uc}
}

func (s *LiveService) CreateRoom(ctx context.Context, req *livev1.CreateRoomRequest) (*livev1.CreateRoomResponse, error) {
	return s.uc.CreateRoom(ctx, req)
}

func (s *LiveService) GetRoom(ctx context.Context, req *livev1.GetRoomRequest) (*livev1.GetRoomResponse, error) {
	room, err := s.uc.GetRoom(ctx, req.GetRoomId())
	if err != nil {
		return nil, err
	}
	return &livev1.GetRoomResponse{Room: room}, nil
}

func (s *LiveService) OnSrsPublish(ctx context.Context, req *livev1.OnSrsPublishRequest) (*livev1.OnSrsPublishResponse, error) {
	return s.uc.OnSrsPublish(ctx, req)
}

func (s *LiveService) OnSrsUnpublish(ctx context.Context, req *livev1.OnSrsUnpublishRequest) (*livev1.OnSrsUnpublishResponse, error) {
	return s.uc.OnSrsUnpublish(ctx, req)
}

func (s *LiveService) OnSrsDvr(ctx context.Context, req *livev1.OnSrsDvrRequest) (*livev1.OnSrsDvrResponse, error) {
	return s.uc.OnSrsDvr(ctx, req)
}

// EnsureLiveABR triggers or renews on-demand ABR transcoding for a live room.
func (s *LiveService) EnsureLiveABR(ctx context.Context, req *livev1.EnsureLiveABRRequest) (*livev1.EnsureLiveABRResponse, error) {
	return s.uc.EnsureLiveABR(ctx, req)
}

func (s *LiveService) StartLinkMic(ctx context.Context, req *livev1.StartLinkMicRequest) (*livev1.StartLinkMicResponse, error) {
	return s.uc.StartLinkMic(ctx, req)
}

func (s *LiveService) JoinLinkMic(ctx context.Context, req *livev1.JoinLinkMicRequest) (*livev1.JoinLinkMicResponse, error) {
	return s.uc.JoinLinkMic(ctx, req)
}

func (s *LiveService) LeaveLinkMic(ctx context.Context, req *livev1.LeaveLinkMicRequest) (*livev1.LeaveLinkMicResponse, error) {
	return s.uc.LeaveLinkMic(ctx, req)
}

func (s *LiveService) OnLiveKitWebhook(ctx context.Context, req *livev1.OnLiveKitWebhookRequest) (*livev1.OnLiveKitWebhookResponse, error) {
	return s.uc.OnLiveKitWebhook(ctx, req)
}

// ForceCutoff forcibly bans a high-risk room and disconnects publishers/egress
// within the 3-second compliance deadline.
func (s *LiveService) ForceCutoff(ctx context.Context, req *livev1.ForceCutoffRequest) (*livev1.ForceCutoffResponse, error) {
	return s.uc.ForceCutoff(ctx, req)
}

func (s *LiveService) StopPublish(ctx context.Context, req *livev1.StopPublishRequest) (*livev1.StopPublishResponse, error) {
	return s.uc.StopPublish(ctx, req)
}
