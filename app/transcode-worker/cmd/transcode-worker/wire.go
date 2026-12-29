//go:build wireinject
// +build wireinject

package main

import (
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/google/wire"
)

func initWorkerServers(cfg workerWireConfig) ([]transport.Server, error) {
	panic(wire.Build(
		provideScratchReaperServer,
		provideTemporalWorkerServer,
		provideWorkerTransportServers,
	))
}
