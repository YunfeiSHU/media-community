package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
	"github.com/media-project/media-project/app/drm-license/internal/server"
)

func main() {
	if err := validateDrmConfigFromEnv(); err != nil {
		log.Fatalf("invalid drm-license configuration: %v", err)
	}
	grpcAddr := os.Getenv("DRM_GRPC_ADDR")
	if grpcAddr == "" {
		grpcAddr = ":9004"
	}
	httpAddr := os.Getenv("DRM_HTTP_ADDR")
	if httpAddr == "" {
		httpAddr = ":8002"
	}
	srvs, cleanup, err := initDrmServersFromEnv(server.ServerConfig{
		GRPCAddr: grpcAddr,
		HTTPAddr: httpAddr,
	})
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer cleanup()
	app := kratos.New(
		kratos.Name("drm-license"),
		kratos.Server(srvs.GRPC, srvs.HTTP),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("drm-license exited: %v", err)
	}
}
