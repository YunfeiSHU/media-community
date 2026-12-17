package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
)

func main() {
	addr := os.Getenv("VOD_GRPC_ADDR")
	if addr == "" {
		addr = ":9001"
	}
	appHolder, cleanup, err := initVodServerFromEnv(addr)
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer cleanup()
	app := kratos.New(
		kratos.Name("media-vod"),
		kratos.Server(appHolder.GRPC),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("media-vod exited: %v", err)
	}
}
