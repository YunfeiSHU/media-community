package main

import (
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

	runner := data.NewExecMediaRunner()
	reporter := &data.MemoryResultReporter{}
	pipeline := biz.NewPipelineUsecase(runner, reporter)
	workerSrv := biz.NewWorkerServer(pipeline, 128)
	servers := []transport.Server{workerSrv}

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
