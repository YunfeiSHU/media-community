package main

import (
	"context"
	"log"
	"os"
	"strings"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/app/transcode-worker/internal/data"
)

func main() {
	cfg := data.LoadVODPipelineConfigFromEnv()
	if reclaimed, err := data.ReapStaleScratchDirs(cfg.WorkDir, cfg.ScratchTTL, time.Now()); err != nil {
		log.Printf("scratch reaper warning: %v", err)
	} else if reclaimed > 0 {
		log.Printf("reclaimed %d stale vod-worker scratch dir(s)", reclaimed)
	}
	log.Printf("vod pipeline config: mode_docker=%v ffmpeg=%s work_dir=%q", cfg.UseDocker, cfg.FFmpegBin, cfg.WorkDir)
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

	runner := data.NewExecMediaRunner()
	reporter := &data.MemoryResultReporter{}
	pipeline := biz.NewPipelineUsecase(runner, reporter)
	workerSrv := biz.NewWorkerServer(pipeline, 128)
	servers := []transport.Server{workerSrv, data.NewScratchReaperServer(cfg)}

	if addr := strings.TrimSpace(os.Getenv("TEMPORAL_ADDR")); addr != "" {
		taskQueue := strings.TrimSpace(os.Getenv("TEMPORAL_TASK_QUEUE"))
		if taskQueue == "" {
			taskQueue = biz.VodTranscodeTaskQueue
		}
		temporalWorker, err := data.NewTemporalWorkerServer(addr, taskQueue)
		if err != nil {
			log.Fatalf("temporal worker init failed: %v", err)
		}
		servers = append(servers, temporalWorker)
	}

	app := kratos.New(
		kratos.Name("transcode-worker"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("transcode-worker exited: %v", err)
	}
}
