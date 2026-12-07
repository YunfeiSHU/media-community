// Command danmaku-edge 是无状态边缘 WebSocket 弹幕网关入口。
//
// 与 monolith cmd/danmaku 的职责切分：
//   - 不连接 MySQL 与 RabbitMQ，只连接 Redis 与核心 API（danmaku-core）；
//   - 负责 TLS/WSS 长连接保持、JWKS/HS256 + 一次性 WS Ticket 本地鉴权、jti 黑名单增量订阅；
//   - 通过 hub.RedisBackend 按需订阅活跃房间广播，100ms 微批合并（danmaku_batch）下发，支持跨节点 4001 踢旧；
//   - 周期将本地各直播间连接数聚合上报至 Redis 并推送 ROOM_STATS，取代前端高频 HTTP 心跳。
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

	"github.com/example/media-platform/internal/danmaku/config"
	"github.com/example/media-platform/internal/danmaku/edge"
	"github.com/example/media-platform/internal/danmaku/handler"
	"github.com/example/media-platform/internal/danmaku/infra/cache"
	"github.com/example/media-platform/internal/danmaku/infra/hub"
	pkgauth "github.com/example/media-platform/pkg/auth"
	"github.com/example/media-platform/pkg/configx"
	"github.com/example/media-platform/pkg/discovery"
	"github.com/example/media-platform/pkg/httpx"
	"github.com/example/media-platform/pkg/logx"
	"github.com/example/media-platform/pkg/metrics"
	"github.com/example/media-platform/pkg/middleware"
	"github.com/example/media-platform/pkg/store"
	"github.com/gin-gonic/gin"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "[danmaku-edge] 启动失败: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "configs/danmaku.yaml", "配置文件路径")
	flag.Parse()

	var cfg config.Config
	if err := configx.LoadYAML(*configPath, &cfg); err != nil {
		return err
	}
	// 默认应用层兜底与节点标识
	cfg.EdgeDefaults()
	if err := cfg.ValidateEdge(); err != nil {
		return err
	}

	if cfg.App.Name == "danmaku-service" {
		cfg.App.Name = "danmaku-edge"
	}
	log := logx.New(cfg.App.Mode, cfg.App.Name, cfg.App.Version)
	log.Info("booting_edge",
		"config", *configPath,
		"port", cfg.App.Port,
		"nodeId", cfg.WS.NodeID,
		"coreUrl", cfg.Edge.CoreURL,
		"batchInterval", cfg.WS.BatchInterval,
	)

	rdb, err := store.NewRedis(cfg.Redis)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	batchInterval := cfg.WS.BatchInterval
	if batchInterval <= 0 {
		batchInterval = 100 * time.Millisecond
	}

	wsHub := hub.New(hub.Config{
		ReadBufferSize:  cfg.WS.ReadBufferSize,
		WriteBufferSize: cfg.WS.WriteBufferSize,
		WriteWait:       cfg.WS.WriteWait,
		PongWait:        cfg.WS.PongWait,
		PingPeriod:      cfg.WS.PingPeriod,
		MaxConnsPerUser: cfg.WS.MaxConnsPerUser,
		MaxFrameBytes:   cfg.WS.MaxFrameBytes,
		RoomIdleGrace:   cfg.WS.RoomIdleGrace,
		BatchInterval:   batchInterval,
	}, log)

	redisBackend := hub.NewRedisBackend(rdb, wsHub, cfg.WS.NodeID, cfg.WS.MaxConnsPerUser, log)

	bgCtx, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()

	if err := redisBackend.Start(bgCtx); err != nil {
		return fmt.Errorf("启动 Redis Pub/Sub 后端失败: %w", err)
	}
	defer func() { _ = redisBackend.Close() }()

	verifier := pkgauth.NewVerifier(pkgauth.Config{
		Secret:        cfg.Auth.Secret,
		Issuer:        cfg.Auth.Issuer,
		Audience:      cfg.Auth.Audience,
		RoleClaim:     cfg.Auth.RoleClaim,
		JWKSURI:       cfg.Auth.JWKSURI,
		JWKSRefresh:   cfg.Auth.JWKSRefresh,
		PublicKeyPEM:  cfg.Auth.PublicKeyPEM,
		CheckRedisJTI: cfg.Auth.CheckRedisJTI,
	})
	verifier.StartRevocationWatcher(bgCtx, rdb, func(uid string) {
		wsHub.KickUID(uid, "账号凭证已注销")
	})

	recent := cache.NewRecentCache(rdb, cfg.Danmaku.HotSize, cfg.Danmaku.HotTTL, cfg.Danmaku.DedupTTL, log)
	bridge := edge.NewBridge(&cfg, recent, log)
	wsHandler := handler.NewWSHandler(&cfg, wsHub, bridge, log).WithEdgeAuth(rdb, verifier)
	reporter := edge.NewOnlineReporter(rdb, wsHub, cfg.WS.NodeID, cfg.Edge.OnlineReportInterval, log)

	go wsHub.RunJanitor(bgCtx)
	go wsHub.RunBatchFlusher(bgCtx)
	go reporter.Run(bgCtx)

	reg := metrics.NewRegistry()
	wsHub.RegisterMetrics(reg, cfg.WS.NodeID)

	if cfg.IsDebug() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	engine := gin.New()
	engine.Use(
		middleware.Recovery(log),
		middleware.RequestID(),
		middleware.Logger(log),
		middleware.CORS(),
		metrics.HTTPMiddleware(reg, "danmaku-edge"),
		middleware.ErrorHandler(log),
	)

	health := httpx.NewHealthHandler(cfg.App.Name, cfg.App.Version, 3*time.Second, []httpx.HealthCheck{
		{Name: "redis", Fn: func(ctx context.Context) (string, error) {
			if err := recent.Ping(ctx); err != nil {
				return "", err
			}
			return "ok", nil
		}},
		{Name: "hub", Fn: func(_ context.Context) (string, error) {
			return fmt.Sprintf("backend=%s clients=%d", wsHub.Backend().Name(), wsHub.ClientCount()), nil
		}},
	})

	engine.GET("/healthz", health.Healthz)
	engine.GET("/readyz", health.Readyz)
	engine.GET("/metrics", reg.GinHandler())
	engine.GET("/ws/danmaku", wsHandler.Serve)

	addr := fmt.Sprintf(":%d", cfg.App.Port)
	server := &http.Server{
		Addr:              addr,
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Info("edge_server_started", "addr", addr, "nodeId", cfg.WS.NodeID)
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
		return fmt.Errorf("边缘 WS 服务异常退出: %w", err)
	case sig := <-quit:
		log.Info("shutdown_signal_received", "signal", sig.String())
	}

	deregCtx, deregCancel := context.WithTimeout(context.Background(), 3*time.Second)
	nacosReg.Close(deregCtx)
	deregCancel()

	if n := wsHub.ClientCount(); n > 0 {
		wsHub.CloseAll("边缘网关节点重启，请重连", hub.CloseGoingAway)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.App.ShutdownTimeout)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	stopBackground()
	return nil
}
