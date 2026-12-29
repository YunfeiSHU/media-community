package server

import (
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/go-kratos/kratos/v2/transport/grpc"
	"github.com/go-kratos/kratos/v2/transport/http"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// ServerConfig configures live-ctrl network bindings.
type ServerConfig struct {
	GRPCAddr    string
	WebhookAddr string
	WebhookAuth WebhookAuthConfig
}

// Servers bundles live-ctrl's internal gRPC server and internal-only webhook HTTP server.
type Servers struct {
	GRPC              *grpc.Server
	WebhookHTTP       *http.Server
	ABRReaper         *LiveABRReaper
	Reconciler        *RoomStateReconciler
	ModerationScanner *LiveModerationScanner
}

// AllServers returns every transport.Server that should be registered on the
// Kratos application, preserving nil-safe registration for optional workers.
func (s *Servers) AllServers() []transport.Server {
	if s == nil {
		return nil
	}
	out := make([]transport.Server, 0, 5)
	if s.GRPC != nil {
		out = append(out, s.GRPC)
	}
	if s.WebhookHTTP != nil {
		out = append(out, s.WebhookHTTP)
	}
	if s.ABRReaper != nil {
		out = append(out, s.ABRReaper)
	}
	if s.Reconciler != nil {
		out = append(out, s.Reconciler)
	}
	if s.ModerationScanner != nil {
		out = append(out, s.ModerationScanner)
	}
	return out
}

// NewServers builds both gRPC and internal webhook HTTP servers for live-ctrl.
func NewServers(cfg ServerConfig, svc *service.LiveService) *Servers {
	gsrv := grpc.NewServer(
		grpc.Address(cfg.GRPCAddr),
		grpc.Timeout(500*time.Millisecond),
		grpc.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	livev1.RegisterLiveServiceServer(gsrv, svc)

	hsrv := http.NewServer(
		http.Address(cfg.WebhookAddr),
		http.Timeout(1500*time.Millisecond),
		http.Filter(WebhookAuthFilter(cfg.WebhookAuth)),
		http.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	livev1.RegisterLiveServiceHTTPServer(hsrv, svc)

	return &Servers{GRPC: gsrv, WebhookHTTP: hsrv}
}
