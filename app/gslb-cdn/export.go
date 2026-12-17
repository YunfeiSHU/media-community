// Package gslbcdn exports the integration-test loopback assembly for gslb-cdn.
package gslbcdn

import (
	"context"
	"net"
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	kratosgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
	"github.com/media-project/media-project/app/gslb-cdn/internal/data"
	"github.com/media-project/media-project/app/gslb-cdn/internal/service"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/middleware"
)

// LoopbackServer is a running gslb-cdn gRPC server bound to 127.0.0.1:0.
type LoopbackServer struct {
	GRPCAddr string

	server *kratosgrpc.Server
	lis    net.Listener
	cancel context.CancelFunc
}

// StartLoopback assembles gslb-cdn with its in-memory health store and starts
// a loopback gRPC server. A nil hotConfig creates a fresh store seeded with the
// default multi-CDN route table.
func StartLoopback(hotConfig *config.HotConfigStore) (*LoopbackServer, error) {
	if hotConfig == nil {
		hotConfig = config.NewHotConfigStore()
	}
	registry, err := data.NewSignerRegistry()
	if err != nil {
		return nil, err
	}
	store, err := data.NewGslbStore(hotConfig)
	if err != nil {
		return nil, err
	}
	uc, err := biz.NewGslbUsecase(hotConfig, registry, store)
	if err != nil {
		return nil, err
	}
	svc := service.NewGslbService(uc)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := kratosgrpc.NewServer(
		kratosgrpc.Address("127.0.0.1:0"),
		kratosgrpc.Listener(lis),
		kratosgrpc.Timeout(500*time.Millisecond),
		kratosgrpc.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	gslbv1.RegisterGslbServiceServer(srv, svc)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_ = srv.Start(ctx)
	}()
	return &LoopbackServer{
		GRPCAddr: lis.Addr().String(),
		server:   srv,
		lis:      lis,
		cancel:   cancel,
	}, nil
}

// Stop gracefully shuts down the loopback server.
func (s *LoopbackServer) Stop() {
	if s == nil {
		return
	}
	s.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.server.Stop(ctx)
	_ = s.lis.Close()
}
