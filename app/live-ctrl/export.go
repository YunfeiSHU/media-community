// Package livectrl exports the integration-test loopback assembly for live-ctrl.
package livectrl

import (
	"context"
	"net"
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	kratosgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	kratoshttp "github.com/go-kratos/kratos/v2/transport/http"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	ctrlserver "github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

const (
	// LoopbackSRSHookSecret is the SRS webhook shared secret used by loopback tests.
	LoopbackSRSHookSecret = "integration-test-srs-hook-secret"
	// LoopbackLiveKitAPIKey is the LiveKit API key (JWT issuer) used by loopback tests.
	LoopbackLiveKitAPIKey = "integration-test-livekit-key"
	// LoopbackLiveKitAPISecret is the LiveKit webhook JWT secret used by loopback tests.
	LoopbackLiveKitAPISecret = "integration-test-livekit-api-secret"
)

// LoopbackServer bundles live-ctrl's loopback gRPC and webhook HTTP servers.
type LoopbackServer struct {
	GRPCAddr        string
	WebhookHTTPAddr string

	grpcServer *kratosgrpc.Server
	httpServer *kratoshttp.Server
	grpcLis    net.Listener
	httpLis    net.Listener
	cancel     context.CancelFunc
}

// StartLoopback assembles live-ctrl with its in-memory room repository and
// starts loopback gRPC and webhook HTTP servers on 127.0.0.1:0.
func StartLoopback() (*LoopbackServer, error) {
	repo := data.NewMemoryLiveRepo()
	uc := biz.NewLiveUsecase(
		repo,
		data.NewVodRPCTrigger(),
		data.NewSRSStreamController(),
		data.NewLiveKitRTCController(),
	)
	svc := service.NewLiveService(uc)

	grpcLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	httpLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = grpcLis.Close()
		return nil, err
	}

	grpcSrv := kratosgrpc.NewServer(
		kratosgrpc.Address("127.0.0.1:0"),
		kratosgrpc.Listener(grpcLis),
		kratosgrpc.Timeout(500*time.Millisecond),
		kratosgrpc.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	livev1.RegisterLiveServiceServer(grpcSrv, svc)

	httpSrv := kratoshttp.NewServer(
		kratoshttp.Address("127.0.0.1:0"),
		kratoshttp.Listener(httpLis),
		kratoshttp.Timeout(1500*time.Millisecond),
		kratoshttp.Filter(ctrlserver.WebhookAuthFilter(ctrlserver.WebhookAuthConfig{
			SRSHookSecret:    LoopbackSRSHookSecret,
			LiveKitAPIKey:    LoopbackLiveKitAPIKey,
			LiveKitAPISecret: LoopbackLiveKitAPISecret,
		})),
		kratoshttp.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	livev1.RegisterLiveServiceHTTPServer(httpSrv, svc)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_ = grpcSrv.Start(ctx)
	}()
	go func() {
		_ = httpSrv.Start(ctx)
	}()
	return &LoopbackServer{
		GRPCAddr:        grpcLis.Addr().String(),
		WebhookHTTPAddr: httpLis.Addr().String(),
		grpcServer:      grpcSrv,
		httpServer:      httpSrv,
		grpcLis:         grpcLis,
		httpLis:         httpLis,
		cancel:          cancel,
	}, nil
}

// Stop gracefully shuts down the loopback servers.
func (s *LoopbackServer) Stop() {
	if s == nil {
		return
	}
	s.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.httpServer.Stop(ctx)
	_ = s.grpcServer.Stop(ctx)
	_ = s.httpLis.Close()
	_ = s.grpcLis.Close()
}
