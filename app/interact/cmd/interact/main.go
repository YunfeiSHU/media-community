package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/app/interact/internal/server"
	"github.com/media-project/media-project/pkg/middleware"
)

func main() {
	shutdownObs, obsErr := middleware.InitObservability("interact")
	if obsErr != nil {
		log.Printf("interact observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
	grpcAddr := os.Getenv("INTERACT_GRPC_ADDR")
	if grpcAddr == "" {
		grpcAddr = ":9003"
	}
	runtime, err := initInteractRuntime(server.ServerConfig{GRPCAddr: grpcAddr})
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer runtime.Close()
	servers := []transport.Server{runtime.Servers.GRPC, runtime.Servers.Aggregator}
	if runtime.OutboxRelay != nil {
		servers = append(servers, runtime.OutboxRelay)
	}
	if runtime.Consumer != nil {
		servers = append(servers, runtime.Consumer)
	}
	if opsSrv := middleware.NewOpsServer("interact", middleware.ResolveOpsAddrFromEnv(":19093")); opsSrv != nil {
		servers = append(servers, opsSrv)
	}
	app := kratos.New(
		kratos.Name("interact"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("interact exited: %v", err)
	}
}
