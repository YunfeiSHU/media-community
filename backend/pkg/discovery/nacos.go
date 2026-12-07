// Package discovery 提供可选的 Nacos HTTP OpenAPI 服务注册与心跳保活，
// 使 Go 媒体服务可在不引入重型 SDK 的前提下接入 Spring Cloud Gateway 的 lb:// 负载均衡。
package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// NacosConfig 控制服务向 Nacos 的注册行为；Enabled=false 时不注册。
type NacosConfig struct {
	Enabled    bool          `yaml:"enabled"`
	ServerAddr string        `yaml:"server_addr"` // 例如 127.0.0.1:8848 或 http://nacos:8848
	Namespace  string        `yaml:"namespace"`
	Group      string        `yaml:"group"`
	Service    string        `yaml:"service"` // 为空时回退 app.name
	InstanceIP string        `yaml:"instance_ip"`
	Port       int           `yaml:"port"`
	Username   string        `yaml:"username"`
	Password   string        `yaml:"password"`
	BeatEvery  time.Duration `yaml:"beat_every"`
}

// Registrar 维护实例在 Nacos 的注册、定时心跳与优雅注销。
type Registrar struct {
	cfg     NacosConfig
	baseURL string
	ip      string
	client  *http.Client
	log     *slog.Logger
	cancel  context.CancelFunc
}

// Start 根据配置决定是否注册到 Nacos；Enabled=false 时返回 (nil, nil)。
func Start(ctx context.Context, cfg NacosConfig, defaultService string, defaultPort int, log *slog.Logger) (*Registrar, error) {
	if !cfg.Enabled || strings.TrimSpace(cfg.ServerAddr) == "" {
		return nil, nil
	}
	if log == nil {
		log = slog.Default()
	}
	if cfg.Service == "" {
		cfg.Service = defaultService
	}
	if cfg.Port == 0 {
		cfg.Port = defaultPort
	}
	if cfg.Group == "" {
		cfg.Group = "DEFAULT_GROUP"
	}
	if cfg.BeatEvery <= 0 {
		cfg.BeatEvery = 5 * time.Second
	}

	base := strings.TrimRight(strings.TrimSpace(cfg.ServerAddr), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}

	ip := strings.TrimSpace(cfg.InstanceIP)
	if ip == "" {
		ip = detectOutboundIP()
	}

	r := &Registrar{
		cfg:     cfg,
		baseURL: base,
		ip:      ip,
		client:  &http.Client{Timeout: 3 * time.Second},
		log:     log,
	}

	if err := r.register(ctx); err != nil {
		return nil, err
	}

	beatCtx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go r.beatLoop(beatCtx)

	r.log.Info("nacos_registered", "service", r.cfg.Service, "ip", r.ip, "port", r.cfg.Port, "server", r.baseURL)
	return r, nil
}

// Close 停止心跳并从 Nacos 注销实例。
func (r *Registrar) Close(ctx context.Context) {
	if r == nil {
		return
	}
	if r.cancel != nil {
		r.cancel()
	}
	if err := r.deregister(ctx); err != nil {
		r.log.Warn("nacos_deregister_failed", "service", r.cfg.Service, "error", err)
		return
	}
	r.log.Info("nacos_deregistered", "service", r.cfg.Service, "ip", r.ip, "port", r.cfg.Port)
}

func (r *Registrar) register(ctx context.Context) error {
	return r.doInstanceRequest(ctx, http.MethodPost, "/nacos/v1/ns/instance", r.baseParams())
}

func (r *Registrar) deregister(ctx context.Context) error {
	return r.doInstanceRequest(ctx, http.MethodDelete, "/nacos/v1/ns/instance", r.baseParams())
}

func (r *Registrar) beatLoop(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.BeatEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			beatCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := r.sendBeat(beatCtx)
			cancel()
			if err != nil {
				r.log.Warn("nacos_beat_failed", "service", r.cfg.Service, "error", err)
			}
		}
	}
}

func (r *Registrar) sendBeat(ctx context.Context) error {
	beatPayload, _ := json.Marshal(map[string]any{
		"serviceName": r.cfg.Service,
		"ip":          r.ip,
		"port":        r.cfg.Port,
		"weight":      1.0,
		"ephemeral":   true,
	})
	q := r.baseParams()
	q.Set("beat", string(beatPayload))
	return r.doInstanceRequest(ctx, http.MethodPut, "/nacos/v1/ns/instance/beat", q)
}

func (r *Registrar) baseParams() url.Values {
	q := url.Values{}
	q.Set("serviceName", r.cfg.Service)
	q.Set("groupName", r.cfg.Group)
	q.Set("ip", r.ip)
	q.Set("port", fmt.Sprintf("%d", r.cfg.Port))
	q.Set("ephemeral", "true")
	q.Set("healthy", "true")
	if strings.TrimSpace(r.cfg.Namespace) != "" {
		q.Set("namespaceId", r.cfg.Namespace)
	}
	if strings.TrimSpace(r.cfg.Username) != "" {
		q.Set("username", r.cfg.Username)
		q.Set("password", r.cfg.Password)
	}
	return q
}

func (r *Registrar) doInstanceRequest(ctx context.Context, method, path string, q url.Values) error {
	endpoint := fmt.Sprintf("%s%s?%s", r.baseURL, path, q.Encode())
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("nacos %s %s 返回 HTTP %d", method, path, resp.StatusCode)
	}
	return nil
}

func detectOutboundIP() string {
	if host, err := os.Hostname(); err == nil {
		if addrs, err := net.LookupIP(host); err == nil {
			for _, addr := range addrs {
				if v4 := addr.To4(); v4 != nil && !v4.IsLoopback() {
					return v4.String()
				}
			}
		}
	}
	return "127.0.0.1"
}
