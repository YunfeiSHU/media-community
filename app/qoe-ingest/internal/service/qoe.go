package service

import (
	"context"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"time"

	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
)

// QoeService adapts gRPC/HTTP requests to the QoE usecase without business logic.
type QoeService struct {
	qoev1.UnimplementedQoeServiceServer
	uc     *biz.QoeUsecase
	reader QualityReader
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

type QualityReader interface {
	ReadRoomQuality(context.Context, string, int64, int64) (*qoev1.RoomQualityResponse, error)
}

func (s *QoeService) WithQualityReader(r QualityReader) *QoeService { s.reader = r; return s }

func (s *QoeService) RoomQuality(ctx context.Context, req *qoev1.RoomQualityRequest) (*qoev1.RoomQualityResponse, error) {
	if s.reader == nil {
		return nil, status.Error(codes.Unavailable, "quality storage unavailable")
	}
	if req.GetRoomId() == "" || len(req.RoomId) > 128 {
		return nil, status.Error(codes.InvalidArgument, "invalid room")
	}
	now := time.Now()
	return s.reader.ReadRoomQuality(ctx, "live:"+req.RoomId, max(req.SinceMs, now.Add(-3*time.Minute).UnixMilli()), now.UnixMilli())
}
