package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
	kratoshttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/app/bff-web/internal/data"
	"github.com/media-project/media-project/app/bff-web/internal/server"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/media/srs"
)

type bffServerConfig struct {
	HTTPAddr            string
	JWTSecret           string
	OptionalAuth        bool
	Endpoints           data.Endpoints
	SRSAPIURL           string
	LiveHLSPublicPrefix string
}

func provideDownstreamEndpoints(cfg bffServerConfig) data.Endpoints {
	return cfg.Endpoints
}

func provideLiveStreamProber(cfg bffServerConfig) biz.LiveStreamProber {
	return srs.NewClient(cfg.SRSAPIURL)
}

func provideBffUsecase(clients biz.DownstreamClients, prober biz.LiveStreamProber, cfg bffServerConfig) *biz.BffUsecase {
	return biz.NewBffUsecase(clients).
		WithLiveStreamProber(prober).
		WithLiveHLSPublicPrefix(cfg.LiveHLSPublicPrefix)
}

func provideBffHTTPServer(cfg bffServerConfig, svc *service.BffService) *kratoshttp.Server {
	return server.NewHTTPServer(cfg.HTTPAddr, cfg.JWTSecret, cfg.OptionalAuth, svc)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	authCfg, err := loadBffAuthConfigFromEnv()
	if err != nil {
		log.Fatalf("invalid bff-web auth configuration: %v", err)
	}
	httpSrv, cleanup, err := initBffHTTPServer(bffServerConfig{
		HTTPAddr:     envOr("BFF_HTTP_ADDR", ":8000"),
		JWTSecret:    authCfg.JWTSecret,
		OptionalAuth: authCfg.OptionalAuth,
		Endpoints: data.Endpoints{
			QoeAddr:      envOr("QOE_GRPC_ADDR", "127.0.0.1:9006"),
			VodAddr:      envOr("VOD_GRPC_ADDR", "127.0.0.1:9001"),
			LiveAddr:     envOr("LIVE_GRPC_ADDR", "127.0.0.1:9002"),
			GslbAddr:     envOr("GSLB_GRPC_ADDR", "127.0.0.1:9003"),
			DrmAddr:      envOr("DRM_GRPC_ADDR", "127.0.0.1:9004"),
			InteractAddr: envOr("INTERACT_GRPC_ADDR", "127.0.0.1:9005"),
		},
		SRSAPIURL:           envOr("SRS_API_URL", "http://127.0.0.1:1985"),
		LiveHLSPublicPrefix: envOr("LIVE_HLS_PUBLIC_PREFIX", "/srs-live"),
	})
	if err != nil {
		log.Fatalf("init bff-web server failed: %v", err)
	}
	defer cleanup()

	app := kratos.New(
		kratos.Name("bff-web"),
		kratos.Server(httpSrv),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("bff-web exited: %v", err)
	}
}
