package server

import (
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/grpc"
	"github.com/go-kratos/kratos/v2/transport/http"
	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// ServerConfig configures drm-license network bindings.
type ServerConfig struct {
	GRPCAddr string
	HTTPAddr string
}

// Servers bundles drm-license's gRPC and HTTP servers.
type Servers struct {
	GRPC *grpc.Server
	HTTP *http.Server
}

// NewServers builds the dual-protocol gRPC + HTTP (/drm/v1/license) servers.
func NewServers(cfg ServerConfig, svc *service.DrmService) *Servers {
	gsrv := grpc.NewServer(
		grpc.Address(cfg.GRPCAddr),
		grpc.Timeout(500*time.Millisecond),
		grpc.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	drmv1.RegisterDrmServiceServer(gsrv, svc)

	hsrv := http.NewServer(
		http.Address(cfg.HTTPAddr),
		http.Timeout(1500*time.Millisecond),
		http.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	drmv1.RegisterDrmServiceHTTPServer(hsrv, svc)

	return &Servers{GRPC: gsrv, HTTP: hsrv}
}
