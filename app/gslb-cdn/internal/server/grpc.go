package server

import (
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/grpc"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/app/gslb-cdn/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// GRPCApp wraps the Kratos gRPC server for wire injection.
type GRPCApp struct {
	GRPC *grpc.Server
}

// NewGRPCApp builds the Kratos gRPC server for gslb-cdn.
func NewGRPCApp(addr string, gslbSvc *service.GslbService) *GRPCApp {
	return &GRPCApp{GRPC: NewGRPCServer(addr, gslbSvc)}
}

// NewGRPCServer builds the Kratos gRPC server for gslb-cdn.
func NewGRPCServer(addr string, gslbSvc *service.GslbService) *grpc.Server {
	srv := grpc.NewServer(
		grpc.Address(addr),
		grpc.Timeout(500*time.Millisecond),
		grpc.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	gslbv1.RegisterGslbServiceServer(srv, gslbSvc)
	return srv
}
