package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/app/qoe-ingest/internal/server"
	"github.com/media-project/media-project/pkg/middleware"
)

func main() {
	shutdownObs, obsErr := middleware.InitObservability("qoe-ingest")
	if obsErr != nil {
		log.Printf("qoe-ingest observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
	grpcAddr := os.Getenv("QOE_GRPC_ADDR")
	if grpcAddr == "" {
		grpcAddr = ":9006"
	}
	httpAddr := os.Getenv("QOE_HTTP_ADDR")
	if httpAddr == "" {
		httpAddr = ":8003"
	}
	runtime, err := initQoeRuntime(server.ServerConfig{
		GRPCAddr: grpcAddr,
		HTTPAddr: httpAddr,
	})
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer runtime.Close()
	servers := []transport.Server{runtime.Servers.GRPC, runtime.Servers.HTTP}
	if runtime.Consumer != nil {
		servers = append(servers, runtime.Consumer)
	}
	if runtime.ShadowEvaluator != nil {
		servers = append(servers, runtime.ShadowEvaluator)
	}
	if opsSrv := middleware.NewOpsServer("qoe-ingest", middleware.ResolveOpsAddrFromEnv(":19096")); opsSrv != nil {
		servers = append(servers, opsSrv)
	}
	app := kratos.New(
		kratos.Name("qoe-ingest"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("qoe-ingest exited: %v", err)
	}
}
