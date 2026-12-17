//go:build wireinject
// +build wireinject

package main

import (
	"github.com/google/wire"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
)

func initLiveServers(cfg server.ServerConfig) (*server.Servers, error) {
	panic(wire.Build(
		data.NewMemoryLiveRepo,
		wire.Bind(new(biz.LiveRepo), new(*data.MemoryLiveRepo)),
		data.NewVodRPCTrigger,
		wire.Bind(new(biz.VodTrigger), new(*data.VodRPCTrigger)),
		data.NewSRSStreamController,
		wire.Bind(new(biz.StreamController), new(*data.SRSStreamController)),
		biz.NewLiveUsecase,
		service.NewLiveService,
		server.NewServers,
	))
}
