package server

import (
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/grpc"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/app/interact/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// ServerConfig configures interact network bindings.
type ServerConfig struct {
	GRPCAddr string
}

// Servers bundles interact's internal gRPC server and background flush server.
type Servers struct {
	GRPC       *grpc.Server
	Aggregator *biz.LikeAggregator
}

// NewServers builds the gRPC server and exposes the like aggregator for
// graceful shutdown registration in kratos.App.
func NewServers(cfg ServerConfig, svc *service.InteractService, aggregator *biz.LikeAggregator) *Servers {
	gsrv := grpc.NewServer(
		grpc.Address(cfg.GRPCAddr),
		grpc.Timeout(1500*time.Millisecond),
		grpc.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	interactv1.RegisterInteractServiceServer(gsrv, svc)
	return &Servers{GRPC: gsrv, Aggregator: aggregator}
}
