package service

import (
	"context"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
)

// VodService adapts gRPC requests to biz.VodUsecase without business logic.
type VodService struct {
	vodv1.UnimplementedVodServiceServer
	uc *biz.VodUsecase
}

// NewVodService constructs VodService.
func NewVodService(uc *biz.VodUsecase) *VodService {
	return &VodService{uc: uc}
}

func (s *VodService) CreateUploadSession(ctx context.Context, req *vodv1.CreateUploadSessionRequest) (*vodv1.CreateUploadSessionResponse, error) {
	return s.uc.CreateUploadSession(ctx, req)
}

func (s *VodService) CompleteUpload(ctx context.Context, req *vodv1.CompleteUploadRequest) (*vodv1.CompleteUploadResponse, error) {
	return s.uc.CompleteUpload(ctx, req)
}

func (s *VodService) SignUploadParts(ctx context.Context, req *vodv1.SignUploadPartsRequest) (*vodv1.SignUploadPartsResponse, error) {
	return s.uc.SignUploadParts(ctx, req)
}

func (s *VodService) ListUploadParts(ctx context.Context, req *vodv1.ListUploadPartsRequest) (*vodv1.ListUploadPartsResponse, error) {
	return s.uc.ListUploadParts(ctx, req)
}

func (s *VodService) AbortUpload(ctx context.Context, req *vodv1.AbortUploadRequest) (*vodv1.AbortUploadResponse, error) {
	return s.uc.AbortUpload(ctx, req)
}

func (s *VodService) GetVideo(ctx context.Context, req *vodv1.GetVideoRequest) (*vodv1.GetVideoResponse, error) {
	v, err := s.uc.GetVideo(ctx, req.GetVideoId())
	if err != nil {
		return nil, err
	}
	return &vodv1.GetVideoResponse{Video: v}, nil
}

func (s *VodService) ListVideos(ctx context.Context, req *vodv1.ListVideosRequest) (*vodv1.ListVideosResponse, error) {
	return s.uc.ListVideos(ctx, req)
}

func (s *VodService) UpdateTranscodeResult(ctx context.Context, req *vodv1.UpdateTranscodeResultRequest) (*vodv1.UpdateTranscodeResultResponse, error) {
	status, err := s.uc.UpdateTranscodeResult(ctx, req)
	if err != nil {
		return nil, err
	}
	return &vodv1.UpdateTranscodeResultResponse{Status: status}, nil
}

func (s *VodService) ApplyModerationResult(ctx context.Context, req *vodv1.ApplyModerationResultRequest) (*vodv1.ApplyModerationResultResponse, error) {
	status, err := s.uc.ApplyModerationResult(ctx, req)
	if err != nil {
		return nil, err
	}
	return &vodv1.ApplyModerationResultResponse{Status: status}, nil
}

func (s *VodService) RecordWatchHistory(ctx context.Context, req *vodv1.RecordWatchHistoryRequest) (*vodv1.RecordWatchHistoryResponse, error) {
	return s.uc.RecordWatchHistory(ctx, req)
}

func (s *VodService) ListWatchHistory(ctx context.Context, req *vodv1.ListWatchHistoryRequest) (*vodv1.ListWatchHistoryResponse, error) {
	return s.uc.ListWatchHistory(ctx, req)
}

func (s *VodService) DeleteWatchHistoryItem(ctx context.Context, req *vodv1.DeleteWatchHistoryItemRequest) (*vodv1.DeleteWatchHistoryItemResponse, error) {
	return s.uc.DeleteWatchHistoryItem(ctx, req)
}

func (s *VodService) ClearWatchHistory(ctx context.Context, req *vodv1.ClearWatchHistoryRequest) (*vodv1.ClearWatchHistoryResponse, error) {
	return s.uc.ClearWatchHistory(ctx, req)
}
