//go:build wireinject
// +build wireinject

package main

import (
	"github.com/google/wire"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/app/interact/internal/data"
	"github.com/media-project/media-project/app/interact/internal/server"
	"github.com/media-project/media-project/app/interact/internal/service"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

func initInteractServers(cfg server.ServerConfig) (*server.Servers, error) {
	panic(wire.Build(
		config.NewHotConfigStore,
		data.NewInteractConfig,
		data.NewMemoryWalletEngine,
		wire.Bind(new(biz.WalletEngine), new(*data.MemoryWalletEngine)),
		data.NewMemoryKafkaProducer,
		wire.Bind(new(biz.KafkaProducer), new(*data.MemoryKafkaProducer)),
		data.NewCentrifugoPublisher,
		wire.Bind(new(centrifugo.Publisher), new(*centrifugo.HTTPAPIPublisher)),
		biz.NewLikeAggregator,
		biz.NewInteractUsecase,
		service.NewInteractService,
		server.NewServers,
	))
}
