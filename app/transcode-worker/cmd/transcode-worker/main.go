package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/app/transcode-worker/internal/data"
	"github.com/media-project/media-project/pkg/middleware"
)

var newTemporalWorkerServer = data.NewTemporalWorkerServer

// validateTranscodeWorkerConfig enforces fail-fast startup when the legacy
// in-process WorkerServer has been retired and Temporal is the sole production
// execution path.
func validateTranscodeWorkerConfig(temporalAddr string) error {
	if strings.TrimSpace(temporalAddr) == "" {
		return fmt.Errorf("TEMPORAL_ADDR is not configured: transcode-worker now requires Temporal for VOD transcoding. Set TEMPORAL_ADDR (e.g. 127.0.0.1:7233) and optionally TEMPORAL_TASK_QUEUE (default %s); start Temporal locally with `temporal server start-dev`", biz.VodTranscodeTaskQueue)
	}
	return nil
}

type workerWireConfig struct {
	Pipeline     data.VODPipelineConfig
	TemporalAddr string
	TaskQueue    string
}

func provideScratchReaperServer(cfg workerWireConfig) *data.ScratchReaperServer {
	return data.NewScratchReaperServer(cfg.Pipeline)
}

func provideTemporalWorkerServer(cfg workerWireConfig) (*data.TemporalWorkerServer, error) {
	temporalAddr := strings.TrimSpace(cfg.TemporalAddr)
	if err := validateTranscodeWorkerConfig(temporalAddr); err != nil {
		return nil, err
	}
	taskQueue := strings.TrimSpace(cfg.TaskQueue)
	if taskQueue == "" {
		taskQueue = biz.VodTranscodeTaskQueue
	}
	temporalWorker, err := newTemporalWorkerServer(temporalAddr, taskQueue)
	if err != nil {
		return nil, fmt.Errorf("temporal worker init failed: %w", err)
	}
	return temporalWorker, nil
}

func provideWorkerTransportServers(reaper *data.ScratchReaperServer, temporal *data.TemporalWorkerServer) []transport.Server {
	return []transport.Server{reaper, temporal}
}

// buildWorkerServers wires only the supported production servers: the scratch
// disk reaper plus the Temporal worker. The legacy 128-concurrency in-process
// WorkerServer with MemoryResultReporter is intentionally not assembled.
func buildWorkerServers(cfg data.VODPipelineConfig, temporalAddr, taskQueue string) ([]transport.Server, error) {
	return initWorkerServers(workerWireConfig{
		Pipeline:     cfg,
		TemporalAddr: temporalAddr,
		TaskQueue:    taskQueue,
	})
}

func main() {
	shutdownObs, obsErr := middleware.InitObservability("transcode-worker")
	if obsErr != nil {
		log.Printf("transcode-worker observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
	temporalAddr := strings.TrimSpace(os.Getenv("TEMPORAL_ADDR"))
	if err := validateTranscodeWorkerConfig(temporalAddr); err != nil {
		log.Fatalf("transcode-worker config invalid: %v", err)
	}
	cfg := data.LoadVODPipelineConfigFromEnv()
	if reclaimed, err := data.ReapStaleScratchDirs(cfg.WorkDir, cfg.ScratchTTL, time.Now()); err != nil {
		log.Printf("scratch reaper warning: %v", err)
	} else if reclaimed > 0 {
		log.Printf("reclaimed %d stale vod-worker scratch dir(s)", reclaimed)
	}
	log.Printf("vod pipeline config: mode_docker=%v ffmpeg=%s ffprobe=%s packager=%s work_dir=%q",
		cfg.UseDocker, cfg.FFmpegBin, cfg.FFprobeBin, cfg.PackagerBin, cfg.WorkDir)
	if strings.TrimSpace(os.Getenv("MINIO_ENDPOINT")) != "" {
		if err := data.ValidateMinioCredentials(cfg.AccessKey, cfg.SecretKey, data.MinioInsecureDevDefaultsEnabled()); err != nil {
			log.Fatalf("minio config invalid: %v", err)
		}
		minioClient := data.NewS3MinioClient(cfg)
		rawCtx, rawCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := minioClient.EnsureRawBucketLifecycle(rawCtx); err != nil {
			log.Printf("minio raw lifecycle warning: %v", err)
		} else {
			log.Printf("minio raw lifecycle ensured: bucket=%s retention_days=%d transcoded_days=%d",
				cfg.RawBucket, cfg.RawRetentionDays, cfg.RawTranscodedRetentionDays)
		}
		rawCancel()
		tmpCtx, tmpCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := minioClient.EnsureTmpChunksLifecycle(tmpCtx, cfg.TmpChunksBucket, cfg.TmpChunksRetentionDays); err != nil {
			log.Printf("minio tmp-chunks lifecycle warning: %v", err)
		} else {
			log.Printf("minio tmp-chunks lifecycle ensured: bucket=%s retention_days=%d",
				cfg.TmpChunksBucket, cfg.TmpChunksRetentionDays)
		}
		tmpCancel()
	}

	taskQueue := strings.TrimSpace(os.Getenv("TEMPORAL_TASK_QUEUE"))
	if taskQueue == "" {
		taskQueue = biz.VodTranscodeTaskQueue
	}
	middleware.SetTranscodeGPUQueueBacklog(taskQueue, 0)

	servers, err := buildWorkerServers(cfg, temporalAddr, taskQueue)
	if err != nil {
		log.Fatalf("transcode-worker server init failed: %v", err)
	}
	if opsSrv := middleware.NewOpsServer("transcode-worker", middleware.ResolveOpsAddrFromEnv(":19097")); opsSrv != nil {
		servers = append(servers, opsSrv)
	}

	app := kratos.New(
		kratos.Name("transcode-worker"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("transcode-worker exited: %v", err)
	}
}
