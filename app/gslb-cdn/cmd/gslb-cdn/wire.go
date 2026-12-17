//go:build wireinject
// +build wireinject

package main

import (
	"github.com/google/wire"
	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
	"github.com/media-project/media-project/app/gslb-cdn/internal/data"
	"github.com/media-project/media-project/app/gslb-cdn/internal/server"
	"github.com/media-project/media-project/app/gslb-cdn/internal/service"
	"github.com/media-project/media-project/pkg/cdn"
	"github.com/media-project/media-project/pkg/config"
)

func initGslbServer(grpcAddr string) (*server.GRPCApp, error) {
	panic(wire.Build(
		config.NewHotConfigStore,
		data.NewSignerRegistry,
		wire.Bind(new(biz.SignerResolver), new(*cdn.Registry)),
		data.NewGslbStore,
		wire.Bind(new(biz.HealthStateStore), new(*data.MemoryGslbStore)),
		biz.NewGslbUsecase,
		service.NewGslbService,
		server.NewGRPCApp,
	))
}
