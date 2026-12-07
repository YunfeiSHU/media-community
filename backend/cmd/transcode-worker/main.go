// Command transcode-worker 是独立的视频转码消费进程。
//
// 与 cmd/video（点播 API 服务）共用同一份 internal/video 业务与基础设施代码，
// 生产部署时将 video-service 的 VIDEO_EMBEDDED_WORKER=false，
// 即可把高 CPU/磁盘占用的 FFmpeg 转码负载彻底剥离到独立的弹性 Worker 池中。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/example/media-platform/internal/video/config"
	"github.com/example/media-platform/internal/video/infra/cache"
	"github.com/example/media-platform/internal/video/infra/media"
	"github.com/example/media-platform/internal/video/infra/storage"
	"github.com/example/media-platform/internal/video/repository"
	"github.com/example/media-platform/internal/video/service"
	"github.com/example/media-platform/pkg/events"
	"github.com/example/media-platform/pkg/httpx"
	"github.com/example/media-platform/pkg/logx"
	"github.com/example/media-platform/pkg/metrics"
	"github.com/example/media-platform/pkg/store"
	"github.com/gin-gonic/gin"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "[transcode-worker] 启动失败: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "configs/video.yaml", "配置文件路径")
	probePort := flag.Int("probe-port", 9011, "健康探针端口（0 表示不开启）")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	log := logx.New(cfg.App.Mode, "transcode-worker", cfg.App.Version)
	log.Info("booting",
		"config", *configPath,
		"mode", cfg.App.Mode,
		"transcoder", cfg.Transcoder.Driver,
		"concurrency", cfg.Transcoder.Concurrency,
		"eventsDriver", cfg.Events.Driver,
	)

	db, err := store.NewMySQL(cfg.MySQL)
	if err != nil {
		return err
	}

	rdb, err := store.NewRedis(cfg.Redis)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	objectStore, err := storage.New(cfg.MinIO)
	if err != nil {
		return err
	}

	bus := events.BuildBus(cfg.Events, log)
	defer func() { _ = bus.Close() }()

	transcoder, err := media.New(cfg.Transcoder, objectStore, log)
	if err != nil {
		return err
	}

	videoCache := cache.NewVideoCache(rdb, cfg.View.DetailCacheTTL, log)
	transcodeRepo := repository.NewTranscodeRepository(db)
	reg := metrics.NewRegistry()
	worker := service.NewTranscodeWorker(
		cfg, transcodeRepo, bus, objectStore, transcoder, videoCache, log,
	)
	worker.SetMetrics(reg)

	if err := worker.Register(); err != nil {
		return fmt.Errorf("注册转码消费者失败: %w", err)
	}

	var probeServer *http.Server
	serveErr := make(chan error, 1)
	if *probePort > 0 {
		if !cfg.IsDebug() {
			gin.SetMode(gin.ReleaseMode)
		}
		engine := gin.New()
		engine.Use(gin.Recovery())
		health := httpx.NewHealthHandler("transcode-worker", cfg.App.Version, 3*time.Second, []httpx.HealthCheck{
			{Name: "mysql", Fn: func(ctx context.Context) (string, error) {
				sqlDB, err := db.DB()
				if err != nil {
					return "", err
				}
				return "ok", sqlDB.PingContext(ctx)
			}},
			{Name: "redis", Fn: func(ctx context.Context) (string, error) {
				return "ok", rdb.Ping(ctx).Err()
			}},
			{Name: "events", Fn: func(ctx context.Context) (string, error) {
				return "driver=" + bus.Driver(), bus.Health(ctx)
			}},
			{Name: "minio", Fn: func(ctx context.Context) (string, error) {
				return "bucket=" + objectStore.Bucket(), objectStore.Health(ctx)
			}},
		})
		engine.GET("/healthz", health.Healthz)
		engine.GET("/readyz", health.Readyz)
		engine.GET("/metrics", reg.GinHandler())

		probeServer = &http.Server{
			Addr:              fmt.Sprintf(":%d", *probePort),
			Handler:           engine,
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			if err := probeServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErr <- err
			}
		}()
	}

	log.Info("transcode_worker_started", "probePort", *probePort, "driver", transcoder.Name())

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serveErr:
		return fmt.Errorf("探针服务异常退出: %w", err)
	case sig := <-quit:
		log.Info("shutdown_signal_received", "signal", sig.String())
	}

	if probeServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.App.ShutdownTimeout)
		defer cancel()
		_ = probeServer.Shutdown(shutdownCtx)
	}
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
	log.Info("transcode_worker_stopped")
	return nil
}
