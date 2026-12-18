package main

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
)

const liveABRReaperInterval = 5 * time.Second

// initLiveServersFromEnv uses PostgreSQL/Redis-backed live persistence when
// DATABASE_URL is set, otherwise preserves the in-memory wire assembly.
func initLiveServersFromEnv(cfg server.ServerConfig) (*server.Servers, func(), error) {
	var (
		repo        biz.LiveRepo
		cleanupRepo = func() {}
	)
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn != "" {
		pgRepo, err := data.NewPostgresLiveRepoWithDSN(context.Background(), dsn, strings.TrimSpace(os.Getenv("REDIS_ADDR")))
		if err != nil {
			return nil, func() {}, err
		}
		repo = pgRepo
		cleanupRepo = pgRepo.Close
	} else {
		repo = data.NewMemoryLiveRepo()
	}

	vodTrigger := data.NewVodRPCTrigger()
	abrManager := data.NewLiveABRManagerFromEnv()
	uc := biz.NewLiveUsecaseWithNotifier(
		repo,
		vodTrigger,
		data.NewSRSStreamController(),
		data.NewLiveKitRTCController(),
		data.NewCentrifugoSystemNotifier(),
	).WithABRController(abrManager)
	reaperCtx, reaperCancel := context.WithCancel(context.Background())
	go runLiveABRReaper(reaperCtx, abrManager)
	svc := service.NewLiveService(uc)
	srvs := server.NewServers(cfg, svc)
	return srvs, func() {
		reaperCancel()
		_ = abrManager.Close()
		vodTrigger.Close()
		cleanupRepo()
	}, nil
}

func runLiveABRReaper(ctx context.Context, mgr *biz.LiveABRManager) {
	if mgr == nil {
		return
	}
	ticker := time.NewTicker(liveABRReaperInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			mgr.ReapIdle(now)
		}
	}
}
