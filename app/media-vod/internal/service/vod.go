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
