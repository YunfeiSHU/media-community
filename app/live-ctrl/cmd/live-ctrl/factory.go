package main

import (
	"context"
	"os"
	"strings"

	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
)

// initLiveServersFromEnv uses PostgreSQL/Redis-backed live persistence when
// DATABASE_URL is set, otherwise preserves the in-memory wire assembly.
func initLiveServersFromEnv(cfg server.ServerConfig) (*server.Servers, func(), error) {
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		srvs, err := initLiveServers(cfg)
		return srvs, func() {}, err
	}
	repo, err := data.NewPostgresLiveRepoWithDSN(context.Background(), dsn, strings.TrimSpace(os.Getenv("REDIS_ADDR")))
	if err != nil {
		return nil, func() {}, err
	}
	cleanup := repo.Close

	vodTrigger := data.NewVodRPCTrigger()
	uc := biz.NewLiveUsecaseWithNotifier(
		repo,
		vodTrigger,
		data.NewSRSStreamController(),
		data.NewLiveKitRTCController(),
		data.NewCentrifugoSystemNotifier(),
	)
	svc := service.NewLiveService(uc)
	srvs := server.NewServers(cfg, svc)
	return srvs, func() {
		vodTrigger.Close()
		cleanup()
	}, nil
}
