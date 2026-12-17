//go:build wireinject
// +build wireinject

package main

import (
	"github.com/google/wire"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/media-project/media-project/app/qoe-ingest/internal/data"
	"github.com/media-project/media-project/app/qoe-ingest/internal/server"
	"github.com/media-project/media-project/app/qoe-ingest/internal/service"
)

func initQoeServers(cfg server.ServerConfig) (*server.Servers, error) {
	panic(wire.Build(
		data.NewMemoryKafkaBatchProducer,
		wire.Bind(new(biz.KafkaBatchProducer), new(*data.MemoryKafkaBatchProducer)),
		data.NewGslbHealthUpdater,
		wire.Bind(new(biz.GslbHealthUpdater), new(*data.GslbHealthUpdater)),
		biz.NewQoeHealthEvaluator,
		biz.NewQoeUsecase,
		service.NewQoeService,
		server.NewServers,
	))
}
