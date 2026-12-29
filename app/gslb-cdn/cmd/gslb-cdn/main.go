package main

import (
	"log"
	"os"

	"github.com/go-kratos/kratos/v2"
)

func main() {
	addr := os.Getenv("GSLB_GRPC_ADDR")
	if addr == "" {
		addr = ":9005"
	}
	appHolder, cleanup, err := initGslbServerFromEnv(addr)
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer cleanup()
	app := kratos.New(
		kratos.Name("gslb-cdn"),
		kratos.Server(appHolder.GRPC),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("gslb-cdn exited: %v", err)
	}
}
