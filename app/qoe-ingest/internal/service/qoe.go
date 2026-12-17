package service

import (
	"context"

	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
)

// QoeService adapts gRPC/HTTP requests to the QoE usecase without business logic.
type QoeService struct {
	qoev1.UnimplementedQoeServiceServer
	uc *biz.QoeUsecase
}

// NewQoeService constructs a QoeService.
func NewQoeService(uc *biz.QoeUsecase) *QoeService {
	return &QoeService{uc: uc}
}

// ReportQoeBatch ingests a batch of QoE events.
func (s *QoeService) ReportQoeBatch(
	ctx context.Context,
	req *qoev1.ReportQoeBatchRequest,
) (*qoev1.ReportQoeBatchResponse, error) {
	return s.uc.ReportQoeBatch(ctx, req)
}
