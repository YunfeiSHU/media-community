// Package config 负责加载服务配置。
//
// 设计：YAML 文件 + ${ENV:-default} 占位展开。
// 之所以不引入 viper：配置来源只有「文件 + 环境变量」两种，自己实现 20 行即可，
// 且占位语法可以让 config.yaml 自身携带可用的默认值，开箱即跑。
package config

import (
	"fmt"
	"time"

	"github.com/example/media-platform/pkg/configx"
	"github.com/example/media-platform/pkg/mediasign"
)

// Config 是服务的全量配置。
type Config struct {
	App        App              `yaml:"app"`
	MySQL      MySQL            `yaml:"mysql"`
	Redis      Redis            `yaml:"redis"`
	Events     Events           `yaml:"events"`
	Nacos      Nacos            `yaml:"nacos"`
	MinIO      MinIO            `yaml:"minio"`
	Transcoder Transcoder       `yaml:"transcoder"`
	Upload     Upload           `yaml:"upload"`
	View       View             `yaml:"view"`
	MediaSign  mediasign.Config `yaml:"media_sign"`
	ImageEdge  ImageEdge        `yaml:"image_edge"`
}

// ImageEdge 控制边缘动态图像处理（如 imgproxy），开启后跳过服务端的同步缩略图裁剪。
type ImageEdge struct {
	Enabled bool   `yaml:"enabled"`
	BaseURL string `yaml:"base_url"`
}

// 公共配置结构体直接复用 pkg/configx，避免与 store/events 重复定义。
type (
	App    = configx.App
	MySQL  = configx.MySQL
	Redis  = configx.Redis
	Events = configx.Events
	Nacos  = configx.Nacos
)

// MinIO 是对象存储配置。
type MinIO struct {
	Endpoint       string `yaml:"endpoint"`
	PublicEndpoint string `yaml:"public_endpoint"`
	AccessKey      string `yaml:"access_key"`
	SecretKey      string `yaml:"secret_key"`
	Bucket         string `yaml:"bucket"`
	UseSSL         bool   `yaml:"use_ssl"`
	Region         string `yaml:"region"`
}

// Transcoder 是转码器配置。
type Transcoder struct {
	Driver         string        `yaml:"driver"`
	FFmpegPath     string        `yaml:"ffmpeg_path"`
	WorkDir        string        `yaml:"work_dir"`
	Timeout        time.Duration `yaml:"timeout"`
	Concurrency    int           `yaml:"concurrency"`
	SeparateWorker bool          `yaml:"separate_worker"` // true 时 API 进程不注册消费者，交由 cmd/transcode-worker 处理
	SegmentSeconds int           `yaml:"segment_seconds"` // HLS 切片秒数（默认 4s）
	GOPSeconds     int           `yaml:"gop_seconds"`     // 关键帧 GOP 周期秒数（默认 2s，与切片对齐）
	Preset         string        `yaml:"preset"`          // x264/硬件编码 preset（默认 veryfast）
}

// Upload 是上传限制与分片参数配置。
type Upload struct {
	MaxSizeMB  int      `yaml:"max_size_mb"`
	AllowedExt []string `yaml:"allowed_ext"`
	// PartSizeMB 是服务端建议的分片大小；客户端可以不传 partSize，由服务端按文件大小推导。
	PartSizeMB int `yaml:"part_size_mb"`
	// MinPartSizeMB 是 S3 协议下限（非末片不得小于 5MiB），配置只是显式化，不可改小。
	MinPartSizeMB int `yaml:"min_part_size_mb"`
	// MaxParts 是单次上传允许的最大分片数（S3 协议上限 10000）。
	MaxParts int `yaml:"max_parts"`
}

// View 是播放量统计配置。
type View struct {
	FlushInterval  time.Duration `yaml:"flush_interval"`
	DetailCacheTTL time.Duration `yaml:"detail_cache_ttl"`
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

// IsDebug 表示是否以开发模式运行（文本日志、gin debug）。
func (c *Config) IsDebug() bool { return configx.IsDebug(c.App.Mode) }

func (c *Config) applyDefaults() {
	configx.ApplyCommonDefaults(&c.App, &c.MySQL, &c.Redis, &c.Events, 9001, "go.media.video", 10)
	if c.MinIO.Bucket == "" {
		c.MinIO.Bucket = "media"
	}
	if c.MinIO.PublicEndpoint == "" {
		scheme := "http"
		if c.MinIO.UseSSL {
			scheme = "https"
		}
		c.MinIO.PublicEndpoint = fmt.Sprintf("%s://%s", scheme, c.MinIO.Endpoint)
	}
	if c.Transcoder.Driver == "" {
		c.Transcoder.Driver = "mock"
	}
	if c.Transcoder.FFmpegPath == "" {
		c.Transcoder.FFmpegPath = "ffmpeg"
	}
	if c.Transcoder.WorkDir == "" {
		c.Transcoder.WorkDir = "./.work"
	}
	if c.Transcoder.Timeout <= 0 {
		c.Transcoder.Timeout = 30 * time.Minute
	}
	if c.Transcoder.Concurrency <= 0 {
		c.Transcoder.Concurrency = 2
	}
	if c.Transcoder.SegmentSeconds <= 0 {
		c.Transcoder.SegmentSeconds = 4
	}
	if c.Transcoder.GOPSeconds <= 0 {
		c.Transcoder.GOPSeconds = 2
	}
	if c.Transcoder.Preset == "" {
		c.Transcoder.Preset = "veryfast"
	}
	if c.Upload.MaxSizeMB == 0 {
		c.Upload.MaxSizeMB = 2048
	}
	if len(c.Upload.AllowedExt) == 0 {
		c.Upload.AllowedExt = []string{"mp4", "mov", "mkv", "avi", "flv", "webm"}
	}
	if c.Upload.PartSizeMB <= 0 {
		c.Upload.PartSizeMB = 8
	}
	if c.Upload.MinPartSizeMB <= 0 {
		c.Upload.MinPartSizeMB = 5
	}
	// S3 协议硬上限：分片数不能超过 10000，配置写大了也没意义。
	if c.Upload.MaxParts <= 0 || c.Upload.MaxParts > 10000 {
		c.Upload.MaxParts = 10000
	}
	if c.View.FlushInterval <= 0 {
		c.View.FlushInterval = 30 * time.Second
	}
	if c.View.DetailCacheTTL <= 0 {
		c.View.DetailCacheTTL = 5 * time.Minute
	}
	if c.MediaSign.TTL <= 0 {
		c.MediaSign.TTL = 2 * time.Hour
	}
}

func (c *Config) validate() error {
	if err := configx.ValidateCommon(c.MySQL, c.Redis, c.Events); err != nil {
		return err
	}
	if c.MinIO.Endpoint == "" {
		return fmt.Errorf("minio.endpoint 不能为空")
	}
	switch c.Transcoder.Driver {
	case "mock", "real":
	default:
		return fmt.Errorf("transcoder.driver 只支持 mock|real，当前为 %q", c.Transcoder.Driver)
	}
	return nil
}
