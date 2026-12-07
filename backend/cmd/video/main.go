// Command server 是 video-service-go 的进程入口。
//
// 装配顺序：配置 → 日志 → MySQL（含建表）→ Redis → 对象存储 → 事件总线 → 转码器
//
//	→ 仓储 → 服务 → handler → 路由 → 后台任务 → 启动 → 优雅退出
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
	"github.com/example/media-platform/internal/video/handler"
	"github.com/example/media-platform/internal/video/infra/cache"
	"github.com/example/media-platform/internal/video/infra/media"
	"github.com/example/media-platform/internal/video/infra/router"
	"github.com/example/media-platform/internal/video/infra/storage"
	"github.com/example/media-platform/internal/video/migrate"
	"github.com/example/media-platform/internal/video/repository"
	"github.com/example/media-platform/internal/video/service"
	"github.com/example/media-platform/pkg/discovery"
	"github.com/example/media-platform/pkg/events"
	"github.com/example/media-platform/pkg/httpx"
	"github.com/example/media-platform/pkg/logx"
	"github.com/example/media-platform/pkg/metrics"
	"github.com/example/media-platform/pkg/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "[video-service] 启动失败: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "configs/video.yaml", "配置文件路径")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	log := logx.New(cfg.App.Mode, cfg.App.Name, cfg.App.Version)
	log.Info("booting",
		"config", *configPath,
		"mode", cfg.App.Mode,
		"port", cfg.App.Port,
		"transcoder", cfg.Transcoder.Driver,
		"eventsDriver", cfg.Events.Driver,
	)

	// ---------------------------------------------------------- 基础设施
	db, err := store.NewMySQL(cfg.MySQL)
	if err != nil {
		return err
	}
	if err := migrate.AutoMigrate(db, log); err != nil {
		return err
	}
	migrate.SeedDefaultCategories(db, log)

	rdb, err := store.NewRedis(cfg.Redis)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	objectStore, err := storage.New(cfg.MinIO)
	if err != nil {
		return err
	}
	ensureCtx, ensureCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := objectStore.EnsureBucket(ensureCtx); err != nil {
		// 桶不存在不阻断启动：/readyz 会暴露问题，上传时也会给出明确错误
		log.Warn("ensure_bucket_failed", "bucket", objectStore.Bucket(), "error", err)
	}
	ensureCancel()

	bus := events.BuildBus(cfg.Events, log)
	defer func() { _ = bus.Close() }()

	transcoder, err := media.New(cfg.Transcoder, objectStore, log)
	if err != nil {
		return err
	}
	if transcoder.Name() == "mock" {
		log.Warn("transcoder_mock_enabled",
			"hint", "当前使用 mock 转码器，产物为占位 HLS；需要真实可播放视频请设置 VIDEO_TRANSCODER_DRIVER=real")
	}

	// ---------------------------------------------------------- 装配
	videoCache := cache.NewVideoCache(rdb, cfg.View.DetailCacheTTL, log)
	videoRepo := repository.NewVideoRepository(db)
	interactionRepo := repository.NewInteractionRepository(db)
	categoryRepo := repository.NewCategoryRepository(db)
	transcodeRepo := repository.NewTranscodeRepository(db)
	uploadRepo := repository.NewUploadSessionRepository(db)

	reg := metrics.NewRegistry()
	videoService := service.NewVideoService(
		cfg, videoRepo, categoryRepo, transcodeRepo, uploadRepo, objectStore, bus, videoCache, log)
	categoryService := service.NewCategoryService(categoryRepo, videoCache, log)
	if !cfg.Transcoder.SeparateWorker {
		transcodeWorker := service.NewTranscodeWorker(
			cfg, transcodeRepo, bus, objectStore, transcoder, videoCache, log)
		transcodeWorker.SetMetrics(reg)
		if err := transcodeWorker.Register(); err != nil {
			return fmt.Errorf("注册转码消费者失败: %w", err)
		}
	} else {
		log.Info("transcode_worker_detached", "hint", "separate_worker=true，转码任务交由独立 cmd/transcode-worker 消费")
	}

	engine := router.New(cfg, log, router.Handlers{
		Video:       handler.NewVideoHandler(videoService),
		Upload:      handler.NewUploadHandler(videoService),
		Category:    handler.NewCategoryHandler(categoryService),
		Media:       handler.NewMediaHandlerWithSign(service.NewImageServiceWithEdge(objectStore, cfg.ImageEdge, cfg.MinIO.Bucket), cfg.MediaSign),
		Interaction: handler.NewInteractionHandler(service.NewInteractionService(videoRepo, interactionRepo, log)),
		Metrics:     reg,
		Health: httpx.NewHealthHandler(cfg.App.Name, cfg.App.Version, 3*time.Second, []httpx.HealthCheck{
			{Name: "mysql", Fn: func(ctx context.Context) (string, error) {
				sqlDB, err := db.DB()
				if err != nil {
					return "", err
				}
				if err := sqlDB.PingContext(ctx); err != nil {
					return "", err
				}
				return "ok", nil
			}},
			{Name: "redis", Fn: func(ctx context.Context) (string, error) {
				if err := rdb.Ping(ctx).Err(); err != nil {
					return "", err
				}
				return "ok", nil
			}},
			{Name: "events", Fn: func(ctx context.Context) (string, error) {
				if err := bus.Health(ctx); err != nil {
					return "", err
				}
				return "driver=" + bus.Driver(), nil
			}},
			{Name: "minio", Fn: func(ctx context.Context) (string, error) {
				if err := objectStore.Health(ctx); err != nil {
					return "", err
				}
				return "bucket=" + objectStore.Bucket(), nil
			}},
		}),
	})

	// ---------------------------------------------------------- 后台任务
	bgCtx, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()

	viewFlusher := service.NewViewFlusher(videoCache, videoRepo, cfg.View.FlushInterval, log)
	go viewFlusher.Run(bgCtx)

	// ---------------------------------------------------------- HTTP 服务
	addr := fmt.Sprintf(":%d", cfg.App.Port)
	server := &http.Server{
		Addr:              addr,
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Info("server_started",
			"addr", addr,
			"eventsDriver", bus.Driver(),
			"transcoder", transcoder.Name(),
			"bucket", objectStore.Bucket(),
		)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	nacosReg, nacosErr := discovery.Start(context.Background(), cfg.Nacos, cfg.App.Name, cfg.App.Port, log)
	if nacosErr != nil {
		log.Warn("nacos_register_failed", "error", nacosErr)
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serveErr:
		return fmt.Errorf("HTTP 服务异常退出: %w", err)
	case sig := <-quit:
		log.Info("shutdown_signal_received", "signal", sig.String())
	}

	// ---------------------------------------------------------- 优雅退出
	deregCtx, deregCancel := context.WithTimeout(context.Background(), 3*time.Second)
	nacosReg.Close(deregCtx)
	deregCancel()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.App.ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Error("server_shutdown_error", "error", err)
	}

	stopBackground()

	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
	log.Info("server_stopped")
	return nil
}
