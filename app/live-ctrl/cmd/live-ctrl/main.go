package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
)

func main() {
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
	app := kratos.New(
		kratos.Name("live-ctrl"),
		kratos.Server(srvs.GRPC, srvs.WebhookHTTP),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("live-ctrl exited: %v", err)
	}
}
