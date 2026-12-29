package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/media-project/media-project/app/drm-license/internal/biz"
	"github.com/media-project/media-project/app/drm-license/internal/data"
	"github.com/media-project/media-project/app/drm-license/internal/server"
	"github.com/media-project/media-project/app/drm-license/internal/service"
	"github.com/redis/go-redis/v9"
)

func isDrmNonLocalEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return true
	default:
		return false
	}
}

// validateDrmConfigFromEnv enforces production fail-fast gates so non-local
// deployments never silently run deterministic local KMS simulation or
// single-pod in-memory PlayToken storage.
func validateDrmConfigFromEnv() error {
	nonLocal := isDrmNonLocalEnv()
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("DRM_KMS_MODE")))
	if mode == "" {
		if nonLocal {
			mode = "real"
		} else {
			mode = "local"
		}
	}

	switch mode {
	case "local":
		if nonLocal {
			return fmt.Errorf(
				"drm-license: DRM_KMS_MODE=local is forbidden in non-local mode (APP_ENV=%s); configure DRM_KMS_MODE=real and DRM_KMS_PROXY_URL",
				strings.TrimSpace(os.Getenv("APP_ENV")),
			)
		}
	case "real":
		proxyURL := strings.TrimSpace(os.Getenv("DRM_KMS_PROXY_URL"))
		if proxyURL == "" {
			return fmt.Errorf("drm-license: DRM_KMS_PROXY_URL is required when DRM_KMS_MODE=real")
		}
		parsed, err := url.Parse(proxyURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("drm-license: invalid DRM_KMS_PROXY_URL %q (expected http/https URL)", proxyURL)
		}
	default:
		return fmt.Errorf("drm-license: invalid DRM_KMS_MODE %q (expected local or real)", mode)
	}
	if nonLocal && strings.TrimSpace(os.Getenv("REDIS_ADDR")) == "" {
		return fmt.Errorf("drm-license: REDIS_ADDR is required in non-local mode for multi-replica PlayToken store")
	}
	return nil
}

func initDrmServersFromEnv(cfg server.ServerConfig) (*server.Servers, func(), error) {
	redisAddr := strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	if redisAddr == "" {
		srvs, err := initDrmServers(cfg)
		return srvs, func() {}, err
	}
	var opts *redis.Options
	var err error
	if strings.Contains(redisAddr, "://") {
		opts, err = redis.ParseURL(redisAddr)
	} else {
		opts = &redis.Options{Addr: redisAddr}
	}
	if err != nil {
		return nil, func() {}, fmt.Errorf("drm-license: parse REDIS_ADDR: %w", err)
	}
	rdb := redis.NewClient(opts)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, func() {}, fmt.Errorf("drm-license: ping redis: %w", err)
	}
	tokenStore, err := data.NewRedisPlayTokenStore(rdb, "")
	if err != nil {
		_ = rdb.Close()
		return nil, func() {}, err
	}
	kms := data.NewLocalKMSClient()
	uc := biz.NewDrmUsecase(tokenStore, kms)
	svc := service.NewDrmService(uc)
	srvs := server.NewServers(cfg, svc)
	return srvs, func() { _ = rdb.Close() }, nil
}
