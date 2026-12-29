package service

import (
	"context"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
)

// BffService adapts HTTP/JSON BFF requests onto biz.BffUsecase.
type BffService struct {
	bffwebv1.UnimplementedBffWebServiceServer
	uc *biz.BffUsecase
}

// NewBffService constructs BffService.
func NewBffService(uc *biz.BffUsecase) *BffService {
	return &BffService{uc: uc}
}

func (s *BffService) CreateVodUpload(ctx context.Context, req *bffwebv1.CreateVodUploadRequest) (*bffwebv1.CreateVodUploadResponse, error) {
	return s.uc.CreateVodUpload(ctx, req)
}

func (s *BffService) CompleteVodUpload(ctx context.Context, req *bffwebv1.CompleteVodUploadRequest) (*bffwebv1.CompleteVodUploadResponse, error) {
	return s.uc.CompleteVodUpload(ctx, req)
}

func (s *BffService) SignVodUploadParts(ctx context.Context, req *bffwebv1.SignVodUploadPartsRequest) (*bffwebv1.SignVodUploadPartsResponse, error) {
	return s.uc.SignVodUploadParts(ctx, req)
}

func (s *BffService) ListVodUploadParts(ctx context.Context, req *bffwebv1.ListVodUploadPartsRequest) (*bffwebv1.ListVodUploadPartsResponse, error) {
	return s.uc.ListVodUploadParts(ctx, req)
}

func (s *BffService) AbortVodUpload(ctx context.Context, req *bffwebv1.AbortVodUploadRequest) (*bffwebv1.AbortVodUploadResponse, error) {
	return s.uc.AbortVodUpload(ctx, req)
}

func (s *BffService) GetVodPlayback(ctx context.Context, req *bffwebv1.GetVodPlaybackRequest) (*bffwebv1.GetVodPlaybackResponse, error) {
	return s.uc.GetVodPlayback(ctx, req)
}

func (s *BffService) ListVodVideos(ctx context.Context, req *bffwebv1.ListVodVideosRequest) (*bffwebv1.ListVodVideosResponse, error) {
	return s.uc.ListVodVideos(ctx, req)
}

func (s *BffService) RecordVodWatchHistory(ctx context.Context, req *bffwebv1.RecordVodWatchHistoryRequest) (*bffwebv1.RecordVodWatchHistoryResponse, error) {
	return s.uc.RecordVodWatchHistory(ctx, req)
}

func (s *BffService) ListVodWatchHistory(ctx context.Context, req *bffwebv1.ListVodWatchHistoryRequest) (*bffwebv1.ListVodWatchHistoryResponse, error) {
	return s.uc.ListVodWatchHistory(ctx, req)
}

func (s *BffService) DeleteVodWatchHistory(ctx context.Context, req *bffwebv1.DeleteVodWatchHistoryRequest) (*bffwebv1.DeleteVodWatchHistoryResponse, error) {
	return s.uc.DeleteVodWatchHistory(ctx, req)
}

func (s *BffService) ClearVodWatchHistory(ctx context.Context, req *bffwebv1.ClearVodWatchHistoryRequest) (*bffwebv1.ClearVodWatchHistoryResponse, error) {
	return s.uc.ClearVodWatchHistory(ctx, req)
}

func (s *BffService) CreateLiveRoom(ctx context.Context, req *bffwebv1.CreateLiveRoomRequest) (*bffwebv1.CreateLiveRoomResponse, error) {
	return s.uc.CreateLiveRoom(ctx, req)
}

func (s *BffService) EnterLiveRoom(ctx context.Context, req *bffwebv1.EnterLiveRoomRequest) (*bffwebv1.EnterLiveRoomResponse, error) {
	return s.uc.EnterLiveRoom(ctx, req)
}

// BuildLiveMasterPlaylist renders the dynamic multi-variant HLS master playlist for a live room.
func (s *BffService) BuildLiveMasterPlaylist(ctx context.Context, roomID string) (string, error) {
	return s.uc.BuildLiveMasterPlaylist(ctx, roomID)
}

// EnsureLiveABR explicitly starts or renews on-demand ABR transcoding for a live room.
func (s *BffService) EnsureLiveABR(ctx context.Context, roomID string) (*biz.LiveABREnsureResult, error) {
	return s.uc.EnsureLiveABR(ctx, roomID)
}

func (s *BffService) StartLinkMic(ctx context.Context, req *bffwebv1.StartLinkMicRequest) (*bffwebv1.StartLinkMicResponse, error) {
	return s.uc.StartLinkMic(ctx, req)
}

func (s *BffService) StopLinkMic(ctx context.Context, req *bffwebv1.StopLinkMicRequest) (*bffwebv1.StopLinkMicResponse, error) {
	return s.uc.StopLinkMic(ctx, req)
}

func (s *BffService) ApplyLinkMic(ctx context.Context, req *bffwebv1.ApplyLinkMicRequest) (*bffwebv1.ApplyLinkMicResponse, error) {
	return s.uc.ApplyLinkMic(ctx, req)
}

func (s *BffService) ListLinkMicApplications(ctx context.Context, req *bffwebv1.ListLinkMicApplicationsRequest) (*bffwebv1.ListLinkMicApplicationsResponse, error) {
	return s.uc.ListLinkMicApplications(ctx, req)
}

func (s *BffService) ApproveLinkMic(ctx context.Context, req *bffwebv1.ApproveLinkMicRequest) (*bffwebv1.ApproveLinkMicResponse, error) {
	return s.uc.ApproveLinkMic(ctx, req)
}

func (s *BffService) RejectLinkMic(ctx context.Context, req *bffwebv1.RejectLinkMicRequest) (*bffwebv1.RejectLinkMicResponse, error) {
	return s.uc.RejectLinkMic(ctx, req)
}

func (s *BffService) JoinLinkMic(ctx context.Context, req *bffwebv1.JoinLinkMicRequest) (*bffwebv1.JoinLinkMicResponse, error) {
	return s.uc.JoinLinkMic(ctx, req)
}

func (s *BffService) StartPkBattle(ctx context.Context, req *bffwebv1.StartPkBattleRequest) (*bffwebv1.StartPkBattleResponse, error) {
	return s.uc.StartPkBattle(ctx, req)
}

func (s *BffService) AcceptPkBattle(ctx context.Context, req *bffwebv1.AcceptPkBattleRequest) (*bffwebv1.AcceptPkBattleResponse, error) {
	return s.uc.AcceptPkBattle(ctx, req)
}

func (s *BffService) EndPkBattle(ctx context.Context, req *bffwebv1.EndPkBattleRequest) (*bffwebv1.EndPkBattleResponse, error) {
	return s.uc.EndPkBattle(ctx, req)
}

func (s *BffService) GetActivePkSession(ctx context.Context, req *bffwebv1.GetActivePkSessionRequest) (*bffwebv1.GetActivePkSessionResponse, error) {
	return s.uc.GetActivePkSession(ctx, req)
}

// LeaveLinkMic thinly forwards a self-leave, anchor kick, or mute request.
func (s *BffService) LeaveLinkMic(ctx context.Context, roomID, targetUID string, muteOnly bool) (*livev1.LeaveLinkMicResponse, error) {
	return s.uc.LeaveLinkMic(ctx, roomID, targetUID, muteOnly)
}

func (s *BffService) SendDanmaku(ctx context.Context, req *bffwebv1.SendDanmakuRequest) (*bffwebv1.SendDanmakuResponse, error) {
	return s.uc.SendDanmaku(ctx, req)
}

func (s *BffService) SendGift(ctx context.Context, req *bffwebv1.SendGiftRequest) (*bffwebv1.SendGiftResponse, error) {
	return s.uc.SendGift(ctx, req)
}

func (s *BffService) SendLike(ctx context.Context, req *bffwebv1.SendLikeRequest) (*bffwebv1.SendLikeResponse, error) {
	return s.uc.SendLike(ctx, req)
}

func (s *BffService) GetWalletBalance(ctx context.Context, req *bffwebv1.GetWalletBalanceRequest) (*bffwebv1.GetWalletBalanceResponse, error) {
	return s.uc.GetWalletBalance(ctx, req)
}

func (s *BffService) RechargeWallet(ctx context.Context, req *bffwebv1.RechargeWalletRequest) (*bffwebv1.RechargeWalletResponse, error) {
	return s.uc.RechargeWallet(ctx, req)
}

func (s *BffService) GetRoomContributions(ctx context.Context, req *bffwebv1.GetRoomContributionsRequest) (*bffwebv1.GetRoomContributionsResponse, error) {
	return s.uc.GetRoomContributions(ctx, req)
}

func (s *BffService) Studio(ctx context.Context, id string, quality bool) (any, error) {
	return s.uc.Studio(ctx, id, quality)
}

func (s *BffService) StopPublish(ctx context.Context, id, version string) (*livev1.StopPublishResponse, error) {
	return s.uc.StopPublish(ctx, id, version)
}
