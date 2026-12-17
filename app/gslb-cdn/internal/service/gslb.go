package service

import (
	"context"

	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
)

// GslbService adapts gRPC requests to biz.GslbUsecase without business logic.
type GslbService struct {
	gslbv1.UnimplementedGslbServiceServer
	uc *biz.GslbUsecase
}

// NewGslbService constructs GslbService.
func NewGslbService(uc *biz.GslbUsecase) *GslbService {
	return &GslbService{uc: uc}
}

// DispatchStream returns signed primary/backup CDN lines for the client.
func (s *GslbService) DispatchStream(ctx context.Context, req *gslbv1.DispatchStreamRequest) (*gslbv1.DispatchStreamResponse, error) {
	return s.uc.DispatchStream(ctx, req)
}

// UpdateCdnHealth ingests QoE health signals and applies immediate de-weighting.
func (s *GslbService) UpdateCdnHealth(ctx context.Context, req *gslbv1.UpdateCdnHealthRequest) (*gslbv1.UpdateCdnHealthResponse, error) {
	return s.uc.UpdateCdnHealth(ctx, req)
}
