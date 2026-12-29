package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/app/drm-license/internal/server"
	"github.com/media-project/media-project/pkg/middleware"
)

func main() {
	shutdownObs, obsErr := middleware.InitObservability("drm-license")
	if obsErr != nil {
		log.Printf("drm-license observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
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
	servers := []transport.Server{srvs.GRPC, srvs.HTTP}
	if opsSrv := middleware.NewOpsServer("drm-license", middleware.ResolveOpsAddrFromEnv(":19094")); opsSrv != nil {
		servers = append(servers, opsSrv)
	}
	app := kratos.New(
		kratos.Name("drm-license"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("drm-license exited: %v", err)
	}
}
