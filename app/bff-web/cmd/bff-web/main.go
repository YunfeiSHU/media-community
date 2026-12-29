package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/app/bff-web/internal/data"
	"github.com/media-project/media-project/app/bff-web/internal/server"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/media/srs"
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	clients, cleanup, err := data.NewDownstreamClients(data.Endpoints{
		QoeAddr:      envOr("QOE_GRPC_ADDR", "127.0.0.1:9006"),
		VodAddr:      envOr("VOD_GRPC_ADDR", "127.0.0.1:9001"),
		LiveAddr:     envOr("LIVE_GRPC_ADDR", "127.0.0.1:9002"),
		GslbAddr:     envOr("GSLB_GRPC_ADDR", "127.0.0.1:9003"),
		DrmAddr:      envOr("DRM_GRPC_ADDR", "127.0.0.1:9004"),
		InteractAddr: envOr("INTERACT_GRPC_ADDR", "127.0.0.1:9005"),
	})
	if err != nil {
		log.Fatalf("dial downstreams failed: %v", err)
	}
	defer cleanup()

	uc := biz.NewBffUsecase(clients).
		WithLiveStreamProber(srs.NewClient(envOr("SRS_API_URL", "http://127.0.0.1:1985"))).
		WithLiveHLSPublicPrefix(envOr("LIVE_HLS_PUBLIC_PREFIX", "/srs-live"))
	svc := service.NewBffService(uc)
	authCfg, err := loadBffAuthConfigFromEnv()
	if err != nil {
		log.Fatalf("invalid bff-web auth configuration: %v", err)
	}
	httpSrv := server.NewHTTPServer(
		envOr("BFF_HTTP_ADDR", ":8000"),
		authCfg.JWTSecret,
		authCfg.OptionalAuth,
		svc,
	)

	app := kratos.New(
		kratos.Name("bff-web"),
		kratos.Server(httpSrv),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("bff-web exited: %v", err)
	}
}
