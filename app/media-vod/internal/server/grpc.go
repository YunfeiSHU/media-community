package server

import (
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/grpc"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// GRPCApp wraps Kratos gRPC server for wire injection.
type GRPCApp struct {
	GRPC          *grpc.Server
	Reaper        *UploadSessionReaper
	HeatScheduler *HeatEscalationScheduler
}

// NewGRPCApp builds the Kratos gRPC server for media-vod.
func NewGRPCApp(addr string, vodSvc *service.VodService) *GRPCApp {
	return &GRPCApp{GRPC: NewGRPCServer(addr, vodSvc)}
}

// NewGRPCServer builds the Kratos gRPC server for media-vod.
func NewGRPCServer(addr string, vodSvc *service.VodService) *grpc.Server {
	srv := grpc.NewServer(
		grpc.Address(addr),
		grpc.Timeout(500*time.Millisecond),
		grpc.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	vodv1.RegisterVodServiceServer(srv, vodSvc)
	return srv
}
