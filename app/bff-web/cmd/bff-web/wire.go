//go:build wireinject
// +build wireinject

package main

import (
	"github.com/go-kratos/kratos/v2/transport/http"
	"github.com/google/wire"
	"github.com/media-project/media-project/app/bff-web/internal/data"
	"github.com/media-project/media-project/app/bff-web/internal/service"
)

func initBffHTTPServer(cfg bffServerConfig) (*http.Server, func(), error) {
	panic(wire.Build(
		provideDownstreamEndpoints,
		data.NewDownstreamClients,
		provideLiveStreamProber,
		provideBffUsecase,
		service.NewBffService,
		provideBffHTTPServer,
	))
}
