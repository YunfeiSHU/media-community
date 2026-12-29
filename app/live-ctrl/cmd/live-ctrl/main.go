package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/pkg/middleware"
)

func main() {
	shutdownObs, obsErr := middleware.InitObservability("live-ctrl")
	if obsErr != nil {
		log.Printf("live-ctrl observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
	middleware.SetLiveKitEgressQueueBacklog("livekit-egress", 0)
	grpcAddr := os.Getenv("LIVE_GRPC_ADDR")
	if grpcAddr == "" {
		grpcAddr = ":9002"
	}
	hookAddr := os.Getenv("LIVE_WEBHOOK_ADDR")
	if hookAddr == "" {
		hookAddr = ":8001"
	}
	srvs, cleanup, err := initLiveServersFromEnv(server.ServerConfig{
		GRPCAddr:    grpcAddr,
		WebhookAddr: hookAddr,
	})
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer cleanup()
	servers := srvs.AllServers()
	if opsSrv := middleware.NewOpsServer("live-ctrl", middleware.ResolveOpsAddrFromEnv(":19092")); opsSrv != nil {
		servers = append(servers, opsSrv)
	}
	app := kratos.New(
		kratos.Name("live-ctrl"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("live-ctrl exited: %v", err)
	}
}
