//go:build wireinject
// +build wireinject

package main

import (
	"github.com/google/wire"
	"github.com/media-project/media-project/app/drm-license/internal/biz"
	"github.com/media-project/media-project/app/drm-license/internal/data"
	"github.com/media-project/media-project/app/drm-license/internal/server"
	"github.com/media-project/media-project/app/drm-license/internal/service"
)

func initDrmServers(cfg server.ServerConfig) (*server.Servers, error) {
	panic(wire.Build(
		data.NewMemoryPlayTokenStore,
		wire.Bind(new(biz.PlayTokenStore), new(*data.MemoryPlayTokenStore)),
		data.NewLocalKMSClient,
		wire.Bind(new(biz.KMSClient), new(*data.LocalKMSClient)),
		biz.NewDrmUsecase,
		service.NewDrmService,
		server.NewServers,
	))
}
