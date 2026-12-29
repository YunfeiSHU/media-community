package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/app/media-vod/internal/server"
	"github.com/media-project/media-project/pkg/middleware"
)

func main() {
	shutdownObs, obsErr := middleware.InitObservability("media-vod")
	if obsErr != nil {
		log.Printf("media-vod observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
	addr := os.Getenv("VOD_GRPC_ADDR")
	if addr == "" {
		addr = ":9001"
	}
	appHolder, cleanup, err := initVodServerFromEnv(addr)
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer cleanup()
	servers := transportServers(appHolder)
	if opsSrv := middleware.NewOpsServer("media-vod", middleware.ResolveOpsAddrFromEnv(":19091")); opsSrv != nil {
		servers = append(servers, opsSrv)
	}
	app := kratos.New(
		kratos.Name("media-vod"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("media-vod exited: %v", err)
	}
}

func transportServers(appHolder *server.GRPCApp) []transport.Server {
	servers := make([]transport.Server, 0, 3)
	if appHolder == nil {
		return servers
	}
	if appHolder.GRPC != nil {
		servers = append(servers, appHolder.GRPC)
	}
	if appHolder.Reaper != nil {
		servers = append(servers, appHolder.Reaper)
	}
	if appHolder.HeatScheduler != nil {
		servers = append(servers, appHolder.HeatScheduler)
	}
	return servers
}
