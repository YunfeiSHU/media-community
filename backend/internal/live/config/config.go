// Package config 负责加载服务配置。
//
// 设计：YAML 文件 + ${ENV:-default} 占位展开。
// 之所以不引入 viper：配置来源只有「文件 + 环境变量」两种，自己实现 20 行即可，
// 且占位语法可以让 config.yaml 自身携带可用的默认值，开箱即跑。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/example/media-platform/pkg/configx"
	"github.com/example/media-platform/pkg/mediasign"
)

// Config 是服务的全量配置。
type Config struct {
	App       App              `yaml:"app"`
	MySQL     MySQL            `yaml:"mysql"`
	Redis     Redis            `yaml:"redis"`
	Events    Events           `yaml:"events"`
	Nacos     Nacos            `yaml:"nacos"`
	Media     Media            `yaml:"media"`
	Room      Room             `yaml:"room"`
	MediaSign mediasign.Config `yaml:"media_sign"`
}

// 公共配置结构体直接复用 pkg/configx。
type (
	App    = configx.App
	MySQL  = configx.MySQL
	Redis  = configx.Redis
	Events = configx.Events
	Nacos  = configx.Nacos
)

// EdgeNode 描述一个多区 SRS 边缘集群节点（GeoIP/CIDR/Region GSLB 调度目标）。
type EdgeNode struct {
	Name       string   `yaml:"name" json:"name"`
	Region     string   `yaml:"region" json:"region"`
	PublicBase string   `yaml:"public_base" json:"publicBase"`
	RTMPHost   string   `yaml:"rtmp_host" json:"rtmpHost"`
	RTMPPort   int      `yaml:"rtmp_port" json:"rtmpPort"`
	HTTPPort   int      `yaml:"http_port" json:"httpPort"`
	WebRTCHost string   `yaml:"webrtc_host" json:"webrtcHost"`
	WebRTCPort int      `yaml:"webrtc_port" json:"webrtcPort"`
	CIDRs      []string `yaml:"cidrs" json:"cidrs"`
	Weight     int      `yaml:"weight" json:"weight"`
	Healthy    *bool    `yaml:"healthy" json:"healthy"`
}

// Media 是 SRS 适配器配置。
type Media struct {
	Driver     string     `yaml:"driver"`
	RTMPHost   string     `yaml:"rtmp_host"`
	RTMPPort   int        `yaml:"rtmp_port"`
	HTTPPort   int        `yaml:"http_port"`
	WebRTCHost string     `yaml:"webrtc_host"`
	WebRTCPort int        `yaml:"webrtc_port"`
	APIBase    string     `yaml:"api_base"`
	App        string     `yaml:"app"`
	HookSecret string     `yaml:"hook_secret"`
	// PublicBase 是回给浏览器的播放地址前缀（如 https://site/live）。
	PublicBase string     `yaml:"public_base"`
	// Edges 为多区域 SRS 边缘调度列表（为空时回落到单节点配置）。
	Edges      []EdgeNode `yaml:"edges"`
}

// Room 是直播间相关的调参。
type Room struct {
	MaxPerOwner     int           `yaml:"max_per_owner"`
	StartingTimeout time.Duration `yaml:"starting_timeout"`
	OnlineTTL       time.Duration `yaml:"online_ttl"`
	CleanupInterval time.Duration `yaml:"cleanup_interval"`
	DetailCacheTTL  time.Duration `yaml:"detail_cache_ttl"`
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

// IsDebug 表示是否以开发模式运行（文本日志、gin debug、注册 dev 路由）。
func (c *Config) IsDebug() bool { return configx.IsDebug(c.App.Mode) }

func (c *Config) applyDefaults() {
	configx.ApplyCommonDefaults(&c.App, &c.MySQL, &c.Redis, &c.Events, 9002, "go.media.live", 10)
	if c.Media.Driver == "" {
		c.Media.Driver = "mock"
	}
	if c.Media.RTMPHost == "" {
		c.Media.RTMPHost = "localhost"
	}
	if c.Media.RTMPPort == 0 {
		c.Media.RTMPPort = 1936
	}
	if c.Media.HTTPPort == 0 {
		c.Media.HTTPPort = 8088
	}
	if c.Media.WebRTCHost == "" {
		c.Media.WebRTCHost = "localhost"
	}
	if c.Media.WebRTCPort == 0 {
		c.Media.WebRTCPort = 8001
	}
	if c.Media.App == "" {
		c.Media.App = "live"
	}
	if c.Room.MaxPerOwner == 0 {
		c.Room.MaxPerOwner = 20
	}
	if c.Room.StartingTimeout <= 0 {
		c.Room.StartingTimeout = 60 * time.Second
	}
	if c.Room.OnlineTTL <= 0 {
		c.Room.OnlineTTL = 60 * time.Second
	}
	if c.Room.CleanupInterval <= 0 {
		c.Room.CleanupInterval = 30 * time.Second
	}
	if c.Room.DetailCacheTTL <= 0 {
		c.Room.DetailCacheTTL = 30 * time.Second
	}
	if c.MediaSign.TTL <= 0 {
		c.MediaSign.TTL = 2 * time.Hour
	}
	if len(c.Media.Edges) == 0 {
		if rawEdges := strings.TrimSpace(os.Getenv("LIVE_SRS_EDGES_JSON")); rawEdges != "" {
			var edges []EdgeNode
			if err := json.Unmarshal([]byte(rawEdges), &edges); err == nil {
				c.Media.Edges = edges
			}
		}
	}
}

// validate 校验必需项与枚举取值，让配置错误在启动阶段就暴露。
func (c *Config) validate() error {
	if err := configx.ValidateCommon(c.MySQL, c.Redis, c.Events); err != nil {
		return err
	}
	switch strings.ToLower(c.Media.Driver) {
	case "mock", "srs":
	default:
		return fmt.Errorf("media.driver 仅支持 mock | srs，当前为 %q", c.Media.Driver)
	}
	return nil
}
