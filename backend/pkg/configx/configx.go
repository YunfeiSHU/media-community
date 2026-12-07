// Package configx 提供跨 Go 服务共用的配置结构体、环境变量占位展开与基础校验。
package configx

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/example/media-platform/pkg/discovery"
	"github.com/example/media-platform/pkg/events"
	"github.com/example/media-platform/pkg/store"
	"gopkg.in/yaml.v3"
)

// envPattern 匹配 ${VAR} 与 ${VAR:-default} 两种写法。
var envPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// 复用 pkg/store、pkg/events、pkg/discovery 的配置结构体，避免跨包拷贝转换。
type (
	MySQL  = store.MySQLConfig
	Redis  = store.RedisConfig
	Events = events.Config
	Nacos  = discovery.NacosConfig
)

// App 是进程级公共配置。
type App struct {
	Name            string        `yaml:"name"`
	Version         string        `yaml:"version"`
	Port            int           `yaml:"port"`
	Mode            string        `yaml:"mode"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
}

// ExpandEnv 展开 ${VAR} / ${VAR:-default}；环境变量存在且非空时优先取环境变量。
func ExpandEnv(in string) string {
	return envPattern.ReplaceAllStringFunc(in, func(match string) string {
		groups := envPattern.FindStringSubmatch(match)
		name, def := groups[1], groups[2]
		if v, ok := os.LookupEnv(name); ok && v != "" {
			return v
		}
		return def
	})
}

// LoadYAML 读取 YAML 文件并展开环境变量占位后反序列化到 out。
func LoadYAML(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}
	expanded := ExpandEnv(string(raw))
	if err := yaml.Unmarshal([]byte(expanded), out); err != nil {
		return fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}
	return nil
}

// IsDebug 判断是否为开发调试模式（local / dev / debug）。
func IsDebug(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "local", "dev", "debug":
		return true
	default:
		return false
	}
}

// ApplyCommonDefaults 补齐 App / MySQL / Redis / Events 的缺省值。
func ApplyCommonDefaults(
	app *App,
	mysql *MySQL,
	redis *Redis,
	ev *Events,
	defaultPort int,
	defaultExchange string,
	defaultPrefetch int,
) {
	if app.Port == 0 {
		app.Port = defaultPort
	}
	if app.Mode == "" {
		app.Mode = "local"
	}
	if app.ShutdownTimeout <= 0 {
		app.ShutdownTimeout = 10 * time.Second
	}
	if mysql.MaxOpen == 0 {
		mysql.MaxOpen = 50
	}
	if mysql.MaxIdle == 0 {
		mysql.MaxIdle = 10
	}
	if mysql.ConnMaxLifetime <= 0 {
		mysql.ConnMaxLifetime = 30 * time.Minute
	}
	if mysql.LogLevel == "" {
		mysql.LogLevel = "warn"
	}
	if redis.PoolSize == 0 {
		redis.PoolSize = 20
	}
	if redis.DialTimeout <= 0 {
		redis.DialTimeout = 3 * time.Second
	}
	if ev.Driver == "" {
		ev.Driver = "rabbitmq"
	}
	if ev.Exchange == "" {
		ev.Exchange = defaultExchange
	}
	if ev.Prefetch == 0 {
		ev.Prefetch = defaultPrefetch
	}
	if ev.Retry == 0 {
		ev.Retry = 3
	}
	if ev.IdempotentTTL <= 0 {
		ev.IdempotentTTL = time.Hour
	}
}

// ValidateCommon 校验公共依赖配置的必需项。
func ValidateCommon(mysql MySQL, redis Redis, ev Events) error {
	if strings.TrimSpace(mysql.DSN) == "" {
		return fmt.Errorf("mysql.dsn 不能为空")
	}
	if strings.TrimSpace(redis.Addr) == "" {
		return fmt.Errorf("redis.addr 不能为空")
	}
	switch strings.ToLower(ev.Driver) {
	case "rabbitmq", "local":
		return nil
	default:
		return fmt.Errorf("events.driver 只支持 rabbitmq|local，当前为 %q", ev.Driver)
	}
}
