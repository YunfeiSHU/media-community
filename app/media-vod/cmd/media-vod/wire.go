//go:build wireinject
// +build wireinject

package main

import (
	"github.com/google/wire"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
	"github.com/media-project/media-project/app/media-vod/internal/server"
	"github.com/media-project/media-project/app/media-vod/internal/service"
)

func initVodServer(grpcAddr string) (*server.GRPCApp, error) {
	panic(wire.Build(
		data.NewMemoryVodRepo,
		wire.Bind(new(biz.VodRepo), new(*data.MemoryVodRepo)),
		data.NewMinioStorageSigner,
		wire.Bind(new(biz.StorageSigner), new(*data.MinioStorageSigner)),
		data.NewLocalTemporalClientWithRepo,
		wire.Bind(new(biz.WorkflowClient), new(*data.LocalTemporalClient)),
		biz.NewVodUsecase,
		service.NewVodService,
		server.NewGRPCApp,
	))
}
