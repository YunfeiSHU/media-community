package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
	"github.com/media-project/media-project/app/gslb-cdn/internal/data"
	"github.com/media-project/media-project/app/gslb-cdn/internal/server"
	"github.com/media-project/media-project/app/gslb-cdn/internal/service"
	"github.com/media-project/media-project/pkg/config"
	"github.com/redis/go-redis/v9"
)

func isGslbNonLocalEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return true
	default:
		return false
	}
}

func validateGslbConfigFromEnv() error {
	if isGslbNonLocalEnv() && strings.TrimSpace(os.Getenv("REDIS_ADDR")) == "" {
		return fmt.Errorf("gslb-cdn: REDIS_ADDR is required in non-local mode (APP_ENV=%s) for multi-replica health synchronization", strings.TrimSpace(os.Getenv("APP_ENV")))
	}
	return nil
}

func initGslbServerFromEnv(grpcAddr string) (*server.GRPCApp, func(), error) {
	if err := validateGslbConfigFromEnv(); err != nil {
		return nil, func() {}, err
	}
	redisAddr := strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	if redisAddr == "" {
		appHolder, err := initGslbServer(grpcAddr)
		return appHolder, func() {}, err
	}
	var opts *redis.Options
	var err error
	if strings.Contains(redisAddr, "://") {
		opts, err = redis.ParseURL(redisAddr)
	} else {
		opts = &redis.Options{Addr: redisAddr}
	}
	if err != nil {
		return nil, func() {}, fmt.Errorf("gslb-cdn: parse REDIS_ADDR: %w", err)
	}
	rdb := redis.NewClient(opts)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, func() {}, fmt.Errorf("gslb-cdn: ping redis: %w", err)
	}
	hotConfig := config.NewHotConfigStore()
	if err := data.SeedInitialProviders(hotConfig); err != nil {
		_ = rdb.Close()
		return nil, func() {}, err
	}
	signers, err := data.NewSignerRegistry()
	if err != nil {
		_ = rdb.Close()
		return nil, func() {}, err
	}
	healthStore, err := data.NewRedisGslbHealthStore(rdb)
	if err != nil {
		_ = rdb.Close()
		return nil, func() {}, err
	}
	uc, err := biz.NewGslbUsecase(hotConfig, signers, healthStore)
	if err != nil {
		healthStore.Close()
		_ = rdb.Close()
		return nil, func() {}, err
	}
	svc := service.NewGslbService(uc)
	appHolder := server.NewGRPCApp(grpcAddr, svc)
	return appHolder, func() {
		healthStore.Close()
		_ = rdb.Close()
	}, nil
}
