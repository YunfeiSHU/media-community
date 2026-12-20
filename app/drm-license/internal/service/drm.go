package service

import (
	"context"

	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/biz"
)

// DrmService adapts DrmService gRPC/HTTP requests to the DRM usecase.
type DrmService struct {
	drmv1.UnimplementedDrmServiceServer
	uc *biz.DrmUsecase
}

// NewDrmService constructs a DrmService.
func NewDrmService(uc *biz.DrmUsecase) *DrmService {
	return &DrmService{uc: uc}
}

// IssuePlayToken issues a short-lived one-time PlayToken and watermark config.
func (s *DrmService) IssuePlayToken(ctx context.Context, req *drmv1.IssuePlayTokenRequest) (*drmv1.IssuePlayTokenResponse, error) {
	return s.uc.IssuePlayToken(ctx, req)
}

// AcquireLicense burns the PlayToken and proxies the license request to KMS.
func (s *DrmService) AcquireLicense(ctx context.Context, req *drmv1.AcquireLicenseRequest) (*drmv1.AcquireLicenseResponse, error) {
	return s.uc.AcquireLicense(ctx, req)
}

// AcquireClearKeyLicense returns a W3C ClearKey JWK license for a video.
func (s *DrmService) AcquireClearKeyLicense(ctx context.Context, videoID, playToken string, requestedKIDs []string) ([]byte, error) {
	return s.uc.AcquireClearKeyLicense(ctx, videoID, playToken, requestedKIDs)
}
