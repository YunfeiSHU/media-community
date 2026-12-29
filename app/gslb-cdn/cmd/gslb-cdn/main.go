package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/pkg/middleware"
)

func main() {
	shutdownObs, obsErr := middleware.InitObservability("gslb-cdn")
	if obsErr != nil {
		log.Printf("gslb-cdn observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
	addr := os.Getenv("GSLB_GRPC_ADDR")
	if addr == "" {
		addr = ":9005"
	}
	appHolder, cleanup, err := initGslbServerFromEnv(addr)
	if err != nil {
		log.Fatalf("wire init failed: %v", err)
	}
	defer cleanup()
	servers := []transport.Server{appHolder.GRPC}
	if opsSrv := middleware.NewOpsServer("gslb-cdn", middleware.ResolveOpsAddrFromEnv(":19095")); opsSrv != nil {
		servers = append(servers, opsSrv)
	}
	app := kratos.New(
		kratos.Name("gslb-cdn"),
		kratos.Server(servers...),
	)
	if err := app.Run(); err != nil {
		log.Fatalf("gslb-cdn exited: %v", err)
	}
}
