package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
	"github.com/media-project/media-project/app/qoe-ingest/internal/server"
)

func main() {
	grpcAddr := os.Getenv("QOE_GRPC_ADDR")
	if grpcAddr == "" {
		grpcAddr = ":9006"
	}
	httpAddr := os.Getenv("QOE_HTTP_ADDR")
	if httpAddr == "" {
		httpAddr = ":8003"
	}
	srvs, err := initQoeServers(server.ServerConfig{
		GRPCAddr: grpcAddr,
		HTTPAddr: httpAddr,
	})
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	app := kratos.New(
		kratos.Name("qoe-ingest"),
		kratos.Server(srvs.GRPC, srvs.HTTP),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("qoe-ingest exited: %v", err)
	}
}
