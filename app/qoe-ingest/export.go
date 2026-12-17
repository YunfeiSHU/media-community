// Package qoeingest exports the integration-test loopback assembly for qoe-ingest.
package qoeingest

import (
	"context"
	"net"
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	kratosgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	kratoshttp "github.com/go-kratos/kratos/v2/transport/http"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/media-project/media-project/app/qoe-ingest/internal/data"
	"github.com/media-project/media-project/app/qoe-ingest/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

// LoopbackServer bundles qoe-ingest's loopback gRPC and HTTP servers.
type LoopbackServer struct {
	GRPCAddr string
	HTTPAddr string

	grpcServer *kratosgrpc.Server
	httpServer *kratoshttp.Server
	grpcLis    net.Listener
	httpLis    net.Listener
	cancel     context.CancelFunc
}

// StartLoopback assembles qoe-ingest with the in-memory Kafka producer and a
// gslb-cdn health updater pointed at gslbAddr, then starts loopback gRPC and
// HTTP servers on 127.0.0.1:0.
func StartLoopback(gslbAddr string) (*LoopbackServer, error) {
	producer := data.NewMemoryKafkaBatchProducer()
	updater := data.NewGslbHealthUpdater().WithAddr(gslbAddr)
	evaluator := biz.NewQoeHealthEvaluator(updater)
	uc := biz.NewQoeUsecase(producer, evaluator)
	svc := service.NewQoeService(uc)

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
	qoev1.RegisterQoeServiceServer(grpcSrv, svc)

	httpSrv := kratoshttp.NewServer(
		kratoshttp.Address("127.0.0.1:0"),
		kratoshttp.Listener(httpLis),
		kratoshttp.Timeout(1500*time.Millisecond),
		kratoshttp.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	qoev1.RegisterQoeServiceHTTPServer(httpSrv, svc)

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
