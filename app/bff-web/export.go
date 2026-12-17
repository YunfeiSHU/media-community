// Package bffweb exports the integration-test loopback assembly for bff-web.
package bffweb

import (
	"context"
	"net"
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	kratosgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	kratoshttp "github.com/go-kratos/kratos/v2/transport/http"
	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/app/bff-web/internal/data"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// LoopbackJWTSecret is the non-production secret used by the loopback server.
const LoopbackJWTSecret = "integration-test-bff-jwt-secret"

// DownstreamEndpoints configures loopback downstream gRPC addresses.
type DownstreamEndpoints struct {
	VodAddr      string
	LiveAddr     string
	GslbAddr     string
	DrmAddr      string
	InteractAddr string
}

// LoopbackServer bundles bff-web's loopback gRPC and HTTP/JSON servers.
type LoopbackServer struct {
	GRPCAddr string
	HTTPAddr string

	grpcServer *kratosgrpc.Server
	httpServer *kratoshttp.Server
	grpcLis    net.Listener
	httpLis    net.Listener
	cancel     context.CancelFunc
	cleanup    func()
}

// StartLoopback assembles bff-web against the supplied downstream endpoints and
// starts a loopback HTTP/JSON server with optional JWT authentication.
func StartLoopback(ep DownstreamEndpoints) (*LoopbackServer, error) {
	clients, cleanup, err := data.NewDownstreamClients(data.Endpoints{
		VodAddr:      ep.VodAddr,
		LiveAddr:     ep.LiveAddr,
		GslbAddr:     ep.GslbAddr,
		DrmAddr:      ep.DrmAddr,
		InteractAddr: ep.InteractAddr,
	})
	if err != nil {
		return nil, err
	}
	uc := biz.NewBffUsecase(clients)
	svc := service.NewBffService(uc)

	grpcLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cleanup()
		return nil, err
	}
	httpLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cleanup()
		_ = grpcLis.Close()
		return nil, err
	}

	grpcSrv := kratosgrpc.NewServer(
		kratosgrpc.Address("127.0.0.1:0"),
		kratosgrpc.Listener(grpcLis),
		kratosgrpc.Timeout(1500*time.Millisecond),
		kratosgrpc.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(1500*time.Millisecond),
			middleware.JWTAuth(LoopbackJWTSecret, true, nil),
		),
	)
	bffwebv1.RegisterBffWebServiceServer(grpcSrv, svc)

	httpSrv := kratoshttp.NewServer(
		kratoshttp.Address("127.0.0.1:0"),
		kratoshttp.Listener(httpLis),
		kratoshttp.Timeout(1500*time.Millisecond),
		kratoshttp.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(1500*time.Millisecond),
			middleware.JWTAuth(LoopbackJWTSecret, true, nil),
		),
	)
	bffwebv1.RegisterBffWebServiceHTTPServer(httpSrv, svc)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_ = grpcSrv.Start(ctx)
	}()
	go func() {
		_ = httpSrv.Start(ctx)
	}()
	return &LoopbackServer{
		GRPCAddr:   grpcLis.Addr().String(),
		HTTPAddr:   httpLis.Addr().String(),
		grpcServer: grpcSrv,
		httpServer: httpSrv,
		grpcLis:    grpcLis,
		httpLis:    httpLis,
		cancel:     cancel,
		cleanup:    cleanup,
	}, nil
}

// Stop gracefully shuts down the loopback servers and closes downstream conns.
func (s *LoopbackServer) Stop() {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.httpServer.Stop(ctx)
	_ = s.grpcServer.Stop(ctx)
	s.cancel()
	_ = s.httpLis.Close()
	_ = s.grpcLis.Close()
	if s.cleanup != nil {
		s.cleanup()
	}
}
