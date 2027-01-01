package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
	"github.com/media-project/media-project/app/media-vod/internal/server"
	"github.com/media-project/media-project/app/media-vod/internal/service"
	"github.com/media-project/media-project/pkg/moderation"
)

var (
	newPostgresVodRepo        = data.NewPostgresVodRepoWithDSN
	newTemporalWorkflowClient = data.NewTemporalWorkflowClient
	newContentAuditor         = func() moderation.ContentAuditor {
		return moderation.NewRuleContentAuditor(moderation.NewTrieFilter(moderation.LoadSensitiveWordsFromEnv()))
	}
)

func isVodNonLocalEnvironment() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return true
	default:
		return false
	}
}

func minioRealPipelineRequested() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("MINIO_REAL_PIPELINE")))
	return raw == "true" || raw == "1"
}

// initVodServerFromEnv assembles media-vod with real PostgreSQL/Temporal
// implementations when DATABASE_URL/TEMPORAL_ADDR are configured. With neither
// variable set it preserves the original in-memory wire assembly.
func initVodServerFromEnv(grpcAddr string) (*server.GRPCApp, func(), error) {
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	temporalAddr := strings.TrimSpace(os.Getenv("TEMPORAL_ADDR"))
	nonLocal := isVodNonLocalEnvironment()

	var cleanupFns []func()
	cleanup := func() {
		for i := len(cleanupFns) - 1; i >= 0; i-- {
			cleanupFns[i]()
		}
	}

	if nonLocal && (dsn == "" || temporalAddr == "") {
		return nil, cleanup, fmt.Errorf(
			"invalid media-vod configuration: DATABASE_URL and TEMPORAL_ADDR are both required in non-local mode (APP_ENV=%s)",
			strings.TrimSpace(os.Getenv("APP_ENV")),
		)
	}
	if nonLocal && minioRealPipelineRequested() {
		return nil, cleanup, fmt.Errorf(
			"invalid media-vod configuration: deprecated in-process MINIO_REAL_PIPELINE (docker exec ffmpeg) is forbidden in non-local mode; use Temporal + transcode-worker",
		)
	}
	if dsn != "" && temporalAddr == "" {
		return nil, cleanup, fmt.Errorf(
			"invalid media-vod configuration: DATABASE_URL is set but TEMPORAL_ADDR is empty; set both DATABASE_URL and TEMPORAL_ADDR, or leave both empty for in-memory local mode",
		)
	}

	if strings.TrimSpace(os.Getenv("MINIO_ENDPOINT")) != "" || minioRealPipelineRequested() {
		accessKey, secretKey := data.ResolveMinioCredentialsFromEnv()
		if err := data.ValidateMinioCredentials(accessKey, secretKey, data.MinioInsecureDevDefaultsEnabled()); err != nil {
			return nil, cleanup, fmt.Errorf("invalid media-vod MinIO configuration: %w", err)
		}
	}

	var repo biz.VodRepo
	var memoryRepo *data.MemoryVodRepo
	if dsn != "" {
		pgRepo, err := newPostgresVodRepo(context.Background(), dsn)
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
		wf, err := newTemporalWorkflowClient()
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
	if auditor := newContentAuditor(); auditor != nil {
		usecase = usecase.WithContentAuditor(auditor)
	}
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
