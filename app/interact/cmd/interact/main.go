package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
	"github.com/media-project/media-project/app/interact/internal/server"
)

func main() {
	grpcAddr := os.Getenv("INTERACT_GRPC_ADDR")
	if grpcAddr == "" {
		grpcAddr = ":9003"
	}
	srvs, err := initInteractServers(server.ServerConfig{GRPCAddr: grpcAddr})
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	app := kratos.New(
		kratos.Name("interact"),
		kratos.Server(srvs.GRPC, srvs.Aggregator),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("interact exited: %v", err)
	}
}
