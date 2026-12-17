package main

import (
	"log"
	"os"
	"strings"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/app/transcode-worker/internal/data"
)

func main() {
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
