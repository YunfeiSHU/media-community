package server

import (
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/grpc"
	"github.com/go-kratos/kratos/v2/transport/http"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// ServerConfig configures qoe-ingest network bindings.
type ServerConfig struct {
	GRPCAddr string
	HTTPAddr string
}

// Servers bundles qoe-ingest's gRPC and HTTP servers.
type Servers struct {
	GRPC *grpc.Server
	HTTP *http.Server
}

// NewServers builds the dual-protocol gRPC + HTTP (/qoe/v1/report) servers.
func NewServers(cfg ServerConfig, svc *service.QoeService) *Servers {
	gsrv := grpc.NewServer(
		grpc.Address(cfg.GRPCAddr),
		grpc.Timeout(500*time.Millisecond),
		grpc.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	qoev1.RegisterQoeServiceServer(gsrv, svc)

	hsrv := http.NewServer(
		http.Address(cfg.HTTPAddr),
		http.Timeout(1500*time.Millisecond),
		http.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	qoev1.RegisterQoeServiceHTTPServer(hsrv, svc)
	hsrv.Route("/").GET("/healthz", func(ctx http.Context) error { return ctx.String(200, "ok") })
	hsrv.Route("/").GET("/livez", func(ctx http.Context) error { return ctx.String(200, "ok") })

	return &Servers{GRPC: gsrv, HTTP: hsrv}
}
