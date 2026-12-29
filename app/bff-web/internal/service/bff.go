package service

import (
	"context"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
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
func (s *BffService) EnsureLiveABR(ctx context.Context, req *bffwebv1.EnsureLiveABRRequest) (*bffwebv1.EnsureLiveABRResponse, error) {
	result, err := s.uc.EnsureLiveABR(ctx, req.GetRoomId())
	if err != nil {
		return nil, err
	}
	readyQualities := result.ReadyQualities
	if readyQualities == nil {
		readyQualities = []string{}
	}
	profiles := make([]*bffwebv1.LiveABRProfile, 0, len(result.Profiles))
	for _, profile := range result.Profiles {
		if profile == nil {
			continue
		}
		codec := "H264"
		if profile.GetCodec() == commonv1.VideoCodec_VIDEO_CODEC_H265 {
			codec = "H265"
		}
		profiles = append(profiles, &bffwebv1.LiveABRProfile{
			Quality:      profile.GetQuality(),
			Width:        profile.GetWidth(),
			Height:       profile.GetHeight(),
			BitrateKbps:  profile.GetBitrateKbps(),
			Codec:        codec,
			PlaylistPath: profile.GetPlaylistPath(),
		})
	}
	return &bffwebv1.EnsureLiveABRResponse{
		Mode:              result.Mode,
		TranscodingActive: result.TranscodingActive,
		SrsApp:            result.SrsApp,
		MasterStream:      result.MasterStream,
		ReadyQualities:    readyQualities,
		Profiles:          profiles,
	}, nil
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
func (s *BffService) LeaveLinkMic(ctx context.Context, req *bffwebv1.LeaveLinkMicRequest) (*bffwebv1.LeaveLinkMicResponse, error) {
	resp, err := s.uc.LeaveLinkMic(ctx, req.GetRoomId(), req.GetTargetUid(), req.GetMuteOnly())
	if err != nil {
		return nil, err
	}
	activeMicUIDs := resp.GetActiveMicUids()
	if activeMicUIDs == nil {
		activeMicUIDs = []string{}
	}
	return &bffwebv1.LeaveLinkMicResponse{
		Status:        resp.GetStatus(),
		ActiveMicUids: activeMicUIDs,
	}, nil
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

func (s *BffService) GetStudioSnapshot(ctx context.Context, req *bffwebv1.GetStudioSnapshotRequest) (*bffwebv1.GetStudioSnapshotResponse, error) {
	return s.uc.GetStudioSnapshot(ctx, req)
}

func (s *BffService) GetStudioQuality(ctx context.Context, req *bffwebv1.GetStudioQualityRequest) (*bffwebv1.GetStudioQualityResponse, error) {
	return s.uc.GetStudioQuality(ctx, req)
}

func (s *BffService) StopStudioPublish(ctx context.Context, req *bffwebv1.StopStudioPublishRequest) (*bffwebv1.StopStudioPublishResponse, error) {
	return s.uc.StopStudioPublish(ctx, req)
}
