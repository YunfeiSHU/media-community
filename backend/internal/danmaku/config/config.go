// Package config 负责加载服务配置。
//
// 设计：YAML 文件 + ${ENV:-default} 占位展开。
// 之所以不引入 viper：配置来源只有「文件 + 环境变量」两种，自己实现 20 行即可，
// 且占位语法可以让 config.yaml 自身携带可用的默认值，开箱即跑。
package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/example/media-platform/pkg/configx"
)

// Config 是服务的全量配置。
type Config struct {
	App       App       `yaml:"app"`
	MySQL     MySQL     `yaml:"mysql"`
	Redis     Redis     `yaml:"redis"`
	Events    Events    `yaml:"events"`
	Nacos     Nacos     `yaml:"nacos"`
	Danmaku   Danmaku   `yaml:"danmaku"`
	WS        WS        `yaml:"ws"`
	RateLimit RateLimit `yaml:"ratelimit"`
	Filter    Filter    `yaml:"filter"`
	Auth      Auth      `yaml:"auth"`
	Edge      Edge      `yaml:"edge"`
}

// 公共配置结构体直接复用 pkg/configx。
type (
	App    = configx.App
	MySQL  = configx.MySQL
	Redis  = configx.Redis
	Events = configx.Events
	Nacos  = configx.Nacos
)

// Danmaku 是弹幕业务参数。
type Danmaku struct {
	MaxContentLen   int           `yaml:"max_content_len"`
	HotSize         int64         `yaml:"hot_size"`
	HotTTL          time.Duration `yaml:"hot_ttl"`
	RecallWindow    time.Duration `yaml:"recall_window"`
	DedupTTL        time.Duration `yaml:"dedup_ttl"`
	RequireLiving   bool          `yaml:"require_living"`
	MaxPersistRetry int           `yaml:"max_persist_retry"`
}

// WS 是 WebSocket 相关参数。
type WS struct {
	ReadBufferSize  int           `yaml:"read_buffer_size"`
	WriteBufferSize int           `yaml:"write_buffer_size"`
	WriteWait       time.Duration `yaml:"write_wait"`
	PongWait        time.Duration `yaml:"pong_wait"`
	PingPeriod      time.Duration `yaml:"ping_period"`
	MaxConnsPerUser int           `yaml:"max_conns_per_user"`
	MaxFrameBytes   int64         `yaml:"max_frame_bytes"`
	RoomIdleGrace   time.Duration `yaml:"room_idle_grace"`
	JanitorInterval time.Duration `yaml:"janitor_interval"`
	AllowedOrigins  string        `yaml:"allowed_origins"`
	BatchInterval   time.Duration `yaml:"batch_interval"`
	PubSubEnabled   bool          `yaml:"pubsub_enabled"`
	NodeID          string        `yaml:"node_id"`
	TicketTTL       time.Duration `yaml:"ticket_ttl"`
}

// Auth 是边缘长连接节点本地验签配置（支持 HS256 兼容与 RS256 JWKS）。
type Auth struct {
	Secret        string        `yaml:"secret"`
	Issuer        string        `yaml:"issuer"`
	Audience      string        `yaml:"audience"`
	RoleClaim     string        `yaml:"role_claim"`
	JWKSURI       string        `yaml:"jwks_uri"`
	JWKSRefresh   time.Duration `yaml:"jwks_refresh"`
	PublicKeyPEM  string        `yaml:"public_key_pem"`
	CheckRedisJTI bool          `yaml:"check_redis_jti"`
}

// Edge 是 danmaku-edge 边缘长连接网关专用配置。
type Edge struct {
	CoreURL              string        `yaml:"core_url"`
	OnlineReportInterval time.Duration `yaml:"online_report_interval"`
	StatsPushInterval    time.Duration `yaml:"stats_push_interval"`
}

// OriginAllowed 判断某个 Origin 是否允许（空配置或 * 表示不校验）。
func (w WS) OriginAllowed(origin string) bool {
	raw := strings.TrimSpace(w.AllowedOrigins)
	if raw == "" || raw == "*" {
		return true
	}
	for _, item := range strings.Split(raw, ",") {
		if strings.EqualFold(strings.TrimSpace(item), origin) {
			return true
		}
	}
	return false
}

// RateLimit 是限流参数。
type RateLimit struct {
	UserPerSecond int           `yaml:"user_per_second"`
	RoomPerSecond int           `yaml:"room_per_second"`
	Window        time.Duration `yaml:"window"`
}

// Filter 是敏感词过滤器参数。
type Filter struct {
	Enabled         bool          `yaml:"enabled"`
	DefaultStrategy string        `yaml:"default_strategy"`
	ReloadInterval  time.Duration `yaml:"reload_interval"`
}

// Load 读取配置文件并展开环境变量占位，最后补齐缺省值。
func Load(path string) (*Config, error) {
	var cfg Config
	if err := configx.LoadYAML(path, &cfg); err != nil {
		return nil, err
	}

	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// EdgeDefaults 为 danmaku-edge 补齐默认配置（跳过不需要的 MySQL/RabbitMQ 校验）。
func (c *Config) EdgeDefaults() { c.applyDefaults() }

// IsDebug 表示是否以开发模式运行（文本日志、gin debug、详细错误）。
func (c *Config) IsDebug() bool { return configx.IsDebug(c.App.Mode) }

func (c *Config) applyDefaults() {
	configx.ApplyCommonDefaults(&c.App, &c.MySQL, &c.Redis, &c.Events, 9003, "go.media.danmaku", 20)
	if c.Danmaku.MaxContentLen == 0 {
		c.Danmaku.MaxContentLen = 100
	}
	if c.Danmaku.HotSize == 0 {
		c.Danmaku.HotSize = 500
	}
	if c.Danmaku.HotTTL <= 0 {
		c.Danmaku.HotTTL = 2 * time.Hour
	}
	if c.Danmaku.RecallWindow < 0 {
		c.Danmaku.RecallWindow = 0
	}
	if c.Danmaku.DedupTTL <= 0 {
		c.Danmaku.DedupTTL = 10 * time.Second
	}
	if c.Danmaku.MaxPersistRetry <= 0 {
		c.Danmaku.MaxPersistRetry = 3
	}
	if c.WS.WriteBufferSize <= 0 {
		c.WS.WriteBufferSize = 4096
	}
	if c.WS.ReadBufferSize <= 0 {
		c.WS.ReadBufferSize = 1024
	}
	if c.WS.WriteWait <= 0 {
		c.WS.WriteWait = 10 * time.Second
	}
	if c.WS.PongWait <= 0 {
		c.WS.PongWait = 60 * time.Second
	}
	if c.WS.PingPeriod <= 0 {
		c.WS.PingPeriod = c.WS.PongWait * 9 / 10
	}
	if c.WS.PingPeriod >= c.WS.PongWait {
		c.WS.PingPeriod = c.WS.PongWait / 2
	}
	if c.WS.MaxConnsPerUser <= 0 {
		c.WS.MaxConnsPerUser = 3
	}
	if c.WS.MaxFrameBytes <= 0 {
		c.WS.MaxFrameBytes = 4096
	}
	if c.WS.RoomIdleGrace <= 0 {
		c.WS.RoomIdleGrace = 60 * time.Second
	}
	if c.WS.JanitorInterval <= 0 {
		c.WS.JanitorInterval = 30 * time.Second
	}
	if c.RateLimit.UserPerSecond <= 0 {
		c.RateLimit.UserPerSecond = 5
	}
	if c.RateLimit.RoomPerSecond <= 0 {
		c.RateLimit.RoomPerSecond = 200
	}
	if c.RateLimit.Window <= 0 {
		c.RateLimit.Window = time.Second
	}
	if c.Filter.DefaultStrategy == "" {
		c.Filter.DefaultStrategy = "REJECT"
	}
	if c.WS.TicketTTL <= 0 {
		c.WS.TicketTTL = 30 * time.Second
	}
	if strings.TrimSpace(c.WS.NodeID) == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "edge"
		}
		c.WS.NodeID = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	if c.Auth.Issuer == "" {
		c.Auth.Issuer = "auth-service"
	}
	if c.Auth.Audience == "" {
		c.Auth.Audience = "api"
	}
	if c.Auth.RoleClaim == "" {
		c.Auth.RoleClaim = "role"
	}
	if c.Auth.JWKSRefresh <= 0 {
		c.Auth.JWKSRefresh = 5 * time.Minute
	}
	if c.Edge.CoreURL == "" {
		c.Edge.CoreURL = "http://127.0.0.1:9003"
	}
	if c.Edge.OnlineReportInterval <= 0 {
		c.Edge.OnlineReportInterval = 10 * time.Second
	}
	if c.Edge.StatsPushInterval <= 0 {
		c.Edge.StatsPushInterval = 10 * time.Second
	}
}

// validate 校验必需项与枚举取值，让配置错误在启动阶段就暴露。
func (c *Config) validate() error {
	if err := configx.ValidateCommon(c.MySQL, c.Redis, c.Events); err != nil {
		return err
	}
	return c.ValidateEdge()
}

// ValidateEdge 仅校验边缘无状态长连接网关所需的配置（不要求 MySQL/RabbitMQ）。
func (c *Config) ValidateEdge() error {
	if strings.TrimSpace(c.Redis.Addr) == "" {
		return fmt.Errorf("redis.addr 不能为空")
	}
	switch strings.ToUpper(c.Filter.DefaultStrategy) {
	case "", "REJECT", "REPLACE", "LOG":
	default:
		return fmt.Errorf("filter.default_strategy 仅支持 REJECT | REPLACE | LOG，当前为 %q", c.Filter.DefaultStrategy)
	}
	return nil
}
