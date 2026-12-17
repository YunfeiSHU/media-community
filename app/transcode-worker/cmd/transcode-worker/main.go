package main

import (
	"log"

	"github.com/go-kratos/kratos/v2"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/app/transcode-worker/internal/data"
)

func main() {
	runner := data.NewExecMediaRunner()
	reporter := &data.MemoryResultReporter{}
	pipeline := biz.NewPipelineUsecase(runner, reporter)
	workerSrv := biz.NewWorkerServer(pipeline, 128)

	app := kratos.New(
		kratos.Name("transcode-worker"),
		kratos.Server(workerSrv),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("transcode-worker exited: %v", err)
	}
}
