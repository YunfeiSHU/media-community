package main

import (
	"context"
	"os"
	"strings"

	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
	"github.com/media-project/media-project/app/media-vod/internal/server"
	"github.com/media-project/media-project/app/media-vod/internal/service"
)

// initVodServerFromEnv assembles media-vod with real PostgreSQL/Temporal
// implementations when DATABASE_URL/TEMPORAL_ADDR are configured. With neither
// variable set it preserves the original in-memory wire assembly.
func initVodServerFromEnv(grpcAddr string) (*server.GRPCApp, func(), error) {
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	temporalAddr := strings.TrimSpace(os.Getenv("TEMPORAL_ADDR"))

	var cleanupFns []func()
	cleanup := func() {
		for i := len(cleanupFns) - 1; i >= 0; i-- {
			cleanupFns[i]()
		}
	}

	var repo biz.VodRepo
	var memoryRepo *data.MemoryVodRepo
	if dsn != "" {
		pgRepo, err := data.NewPostgresVodRepoWithDSN(context.Background(), dsn)
		if err != nil {
			return nil, cleanup, err
		}
		repo = pgRepo
		cleanupFns = append(cleanupFns, pgRepo.Close)
	} else {
		memoryRepo = data.NewMemoryVodRepo()
		repo = memoryRepo
	}

	var workflow biz.WorkflowClient
	if temporalAddr != "" {
		wf, err := data.NewTemporalWorkflowClient()
		if err != nil {
			cleanup()
			return nil, func() {}, err
		}
		workflow = wf
		cleanupFns = append(cleanupFns, wf.Close)
	} else {
		local := data.NewLocalTemporalClient()
		if memoryRepo != nil {
			local.AttachRepo(memoryRepo)
		}
		workflow = local
	}

	signer := data.NewMinioStorageSigner()
	usecase := biz.NewVodUsecase(repo, signer, workflow)
	svc := service.NewVodService(usecase)
	app := server.NewGRPCApp(grpcAddr, svc)
	app.Reaper = server.NewUploadSessionReaperFromEnv(usecase)
	if strings.TrimSpace(os.Getenv("CLICKHOUSE_HTTP_URL")) != "" {
		store, storeOK := repo.(biz.TieredTranscodeStore)
		hqClient, wfOK := workflow.(biz.HQWorkflowClient)
		if storeOK && wfOK {
			provider, err := data.NewClickHouseHeatProviderFromEnv()
			if err != nil {
				cleanup()
				return nil, func() {}, err
			}
			heatCfg := server.LoadHeatEscalationConfigFromEnv()
			heatUC := biz.NewHeatEscalationUsecase(provider, store, hqClient, heatCfg.Threshold, heatCfg.Window)
			app.HeatScheduler = server.NewHeatEscalationScheduler(heatUC, heatCfg)
		}
	}
	return app, cleanup, nil
}
