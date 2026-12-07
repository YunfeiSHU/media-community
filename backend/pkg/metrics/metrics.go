// Package metrics 提供零第三方依赖的 Prometheus Text Exposition Format (0.0.4) 指标采集与 /metrics 暴露。
//
// 仅依赖 Go 标准库，支持 Counter / Gauge / Histogram、低基数 Gin HTTP 请求打点与前端播放器 QoS 指标。
package metrics

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// DefaultLatencyBuckets 是 HTTP 与首帧加载耗时（秒）常用的直方图分桶边界。
var DefaultLatencyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

type metricWriter interface {
	metricName() string
	writeTo(w io.Writer)
}

// Registry 管理单个进程内注册的所有 Prometheus 指标。
type Registry struct {
	mu      sync.RWMutex
	metrics []metricWriter
	byName  map[string]metricWriter
	hooks   []func()
}

// NewRegistry 创建指标注册表。
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]metricWriter)}
}

// AddCollectHook 注册抓取前触发的实时刷新回调（适合从内存状态同步 Gauge 指标）。
func (r *Registry) AddCollectHook(fn func()) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.hooks = append(r.hooks, fn)
	r.mu.Unlock()
}

func (r *Registry) register(m metricWriter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byName[m.metricName()]; exists {
		return
	}
	r.byName[m.metricName()] = m
	r.metrics = append(r.metrics, m)
}

// WritePrometheus 以 Prometheus 0.0.4 纯文本格式输出所有指标。
func (r *Registry) WritePrometheus(w io.Writer) {
	r.mu.RLock()
	hooks := make([]func(), len(r.hooks))
	copy(hooks, r.hooks)
	list := make([]metricWriter, len(r.metrics))
	copy(list, r.metrics)
	r.mu.RUnlock()

	for _, fn := range hooks {
		fn()
	}

	sort.Slice(list, func(i, j int) bool { return list[i].metricName() < list[j].metricName() })
	for _, m := range list {
		m.writeTo(w)
	}
}

// GinHandler 返回 `/metrics` Gin 处理器。
func (r *Registry) GinHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		c.Status(http.StatusOK)
		r.WritePrometheus(c.Writer)
	}
}

// HTTPHandler 返回标准库 `http.Handler`（供独立 worker 暴露指标端口）。
func (r *Registry) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		r.WritePrometheus(w)
	})
}

// ---------------------------------------------------------------- CounterVec

type CounterVec struct {
	name   string
	help   string
	labels []string
	mu     sync.RWMutex
	values map[string]float64
}

func NewCounterVec(reg *Registry, name, help string, labels ...string) *CounterVec {
	c := &CounterVec{name: name, help: help, labels: labels, values: make(map[string]float64)}
	if reg != nil {
		reg.register(c)
	}
	return c
}

func (c *CounterVec) metricName() string { return c.name }

func (c *CounterVec) Inc(labelValues ...string) {
	c.Add(1, labelValues...)
}

func (c *CounterVec) Add(delta float64, labelValues ...string) {
	if delta < 0 {
		return
	}
	key := encodeLabels(c.labels, labelValues)
	c.mu.Lock()
	c.values[key] += delta
	c.mu.Unlock()
}

func (c *CounterVec) writeTo(w io.Writer) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", c.name, c.help, c.name)
	c.mu.RLock()
	keys := sortedKeys(c.values)
	for _, k := range keys {
		if k == "" {
			_, _ = fmt.Fprintf(w, "%s %g\n", c.name, c.values[k])
		} else {
			_, _ = fmt.Fprintf(w, "%s{%s} %g\n", c.name, k, c.values[k])
		}
	}
	c.mu.RUnlock()
}

// ---------------------------------------------------------------- GaugeVec

type GaugeVec struct {
	name   string
	help   string
	labels []string
	mu     sync.RWMutex
	values map[string]float64
}

func NewGaugeVec(reg *Registry, name, help string, labels ...string) *GaugeVec {
	g := &GaugeVec{name: name, help: help, labels: labels, values: make(map[string]float64)}
	if reg != nil {
		reg.register(g)
	}
	return g
}

func (g *GaugeVec) metricName() string { return g.name }

func (g *GaugeVec) Set(val float64, labelValues ...string) {
	key := encodeLabels(g.labels, labelValues)
	g.mu.Lock()
	g.values[key] = val
	g.mu.Unlock()
}

func (g *GaugeVec) Add(delta float64, labelValues ...string) {
	key := encodeLabels(g.labels, labelValues)
	g.mu.Lock()
	g.values[key] += delta
	g.mu.Unlock()
}

func (g *GaugeVec) writeTo(w io.Writer) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", g.name, g.help, g.name)
	g.mu.RLock()
	keys := sortedKeys(g.values)
	for _, k := range keys {
		if k == "" {
			_, _ = fmt.Fprintf(w, "%s %g\n", g.name, g.values[k])
		} else {
			_, _ = fmt.Fprintf(w, "%s{%s} %g\n", g.name, k, g.values[k])
		}
	}
	g.mu.RUnlock()
}

// ---------------------------------------------------------------- HistogramVec

type histSeries struct {
	counts []uint64
	sum    float64
	total  uint64
}

type HistogramVec struct {
	name    string
	help    string
	labels  []string
	buckets []float64
	mu      sync.RWMutex
	series  map[string]*histSeries
}

func NewHistogramVec(reg *Registry, name, help string, buckets []float64, labels ...string) *HistogramVec {
	if len(buckets) == 0 {
		buckets = DefaultLatencyBuckets
	}
	cp := make([]float64, len(buckets))
	copy(cp, buckets)
	sort.Float64s(cp)
	h := &HistogramVec{name: name, help: help, labels: labels, buckets: cp, series: make(map[string]*histSeries)}
	if reg != nil {
		reg.register(h)
	}
	return h
}

func (h *HistogramVec) metricName() string { return h.name }

func (h *HistogramVec) Observe(val float64, labelValues ...string) {
	if math.IsNaN(val) || val < 0 {
		return
	}
	key := encodeLabels(h.labels, labelValues)
	h.mu.Lock()
	s, ok := h.series[key]
	if !ok {
		s = &histSeries{counts: make([]uint64, len(h.buckets))}
		h.series[key] = s
	}
	for i, b := range h.buckets {
		if val <= b {
			s.counts[i]++
		}
	}
	s.sum += val
	s.total++
	h.mu.Unlock()
}

func (h *HistogramVec) writeTo(w io.Writer) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", h.name, h.help, h.name)
	h.mu.RLock()
	keys := make([]string, 0, len(h.series))
	for k := range h.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := h.series[k]
		prefix := ""
		if k != "" {
			prefix = k + ","
		}
		for i, b := range h.buckets {
			_, _ = fmt.Fprintf(w, "%s_bucket{%sle=\"%g\"} %d\n", h.name, prefix, b, s.counts[i])
		}
		_, _ = fmt.Fprintf(w, "%s_bucket{%sle=\"+Inf\"} %d\n", h.name, prefix, s.total)
		if k == "" {
			_, _ = fmt.Fprintf(w, "%s_sum %g\n%s_count %d\n", h.name, s.sum, h.name, s.total)
		} else {
			_, _ = fmt.Fprintf(w, "%s_sum{%s} %g\n%s_count{%s} %d\n", h.name, k, s.sum, h.name, k, s.total)
		}
	}
	h.mu.RUnlock()
}

// ---------------------------------------------------------------- 中间件与公共 QoS 指标

// HTTPMiddleware 记录请求量与响应耗时分布（使用路由模板 c.FullPath 防止基数爆炸）。
func HTTPMiddleware(reg *Registry, service string) gin.HandlerFunc {
	reqs := NewCounterVec(reg, "http_requests_total", "Total HTTP requests handled", "service", "method", "path", "status")
	dur := NewHistogramVec(reg, "http_request_duration_seconds", "HTTP request latency in seconds", DefaultLatencyBuckets, "service", "method", "path")

	return func(c *gin.Context) {
		if c.Request.URL.Path == "/metrics" || c.Request.URL.Path == "/healthz" {
			c.Next()
			return
		}
		start := time.Now()
		c.Next()

		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		status := strconv.Itoa(c.Writer.Status())
		reqs.Inc(service, c.Request.Method, route, status)
		dur.Observe(time.Since(start).Seconds(), service, c.Request.Method, route)
	}
}

// PlayerQoS 收集客户端上报的播放首帧耗时（TTFF）与卡顿统计。
type PlayerQoS struct {
	TTFF         *HistogramVec
	Rebuffers    *CounterVec
	StallSeconds *CounterVec
}

// QoSPayload 是前端播放器上报的首帧与卡顿统计。
type QoSPayload struct {
	Kind          string  `json:"kind"`          // vod | live
	TargetID      string  `json:"targetId"`      // videoId 或 roomId
	Protocol      string  `json:"protocol"`      // hls | flv | native
	TTFFMs        float64 `json:"ttffMs"`        // 首帧加载耗时（毫秒）
	RebufferCount int     `json:"rebufferCount"` // 播放中卡顿次数
	StallMs       float64 `json:"stallMs"`       // 累计卡顿毫秒数
}

// QoSHandler 处理播放器 QoS 指标上报，写入 Prometheus 直方图与计数器。
func QoSHandler(qos *PlayerQoS) gin.HandlerFunc {
	return func(c *gin.Context) {
		var p QoSPayload
		if err := c.ShouldBindJSON(&p); err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		kind := strings.ToLower(strings.TrimSpace(p.Kind))
		if kind != "vod" && kind != "live" {
			kind = "vod"
		}
		proto := strings.ToLower(strings.TrimSpace(p.Protocol))
		switch proto {
		case "hls", "flv", "native":
		default:
			proto = "hls"
		}
		if p.TTFFMs > 0 && p.TTFFMs < 120_000 {
			qos.TTFF.Observe(p.TTFFMs/1000.0, kind, proto)
		}
		if p.RebufferCount > 0 && p.RebufferCount < 10_000 {
			qos.Rebuffers.Add(float64(p.RebufferCount), kind, proto)
		}
		if p.StallMs > 0 && p.StallMs < 3_600_000 {
			qos.StallSeconds.Add(p.StallMs/1000.0, kind, proto)
		}
		c.Status(http.StatusNoContent)
	}
}

// NewPlayerQoS 构造跨点播/直播统一命名的播放器 QoS 指标。
func NewPlayerQoS(reg *Registry) *PlayerQoS {
	return &PlayerQoS{
		TTFF: NewHistogramVec(
			reg,
			"media_player_ttff_seconds",
			"Client reported time to first frame in seconds",
			[]float64{0.1, 0.25, 0.5, 1, 1.5, 2, 3, 5, 10},
			"kind", "protocol",
		),
		Rebuffers: NewCounterVec(
			reg,
			"media_player_rebuffers_total",
			"Total client playback rebuffer events",
			"kind", "protocol",
		),
		StallSeconds: NewCounterVec(
			reg,
			"media_player_stall_seconds_total",
			"Total client playback stall duration in seconds",
			"kind", "protocol",
		),
	}
}

// ---------------------------------------------------------------- 辅助函数

func encodeLabels(names, vals []string) string {
	if len(names) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, name := range names {
		if i > 0 {
			sb.WriteByte(',')
		}
		val := ""
		if i < len(vals) {
			val = vals[i]
		}
		sb.WriteString(name)
		sb.WriteString(`="`)
		sb.WriteString(escapeLabelValue(val))
		sb.WriteByte('"')
	}
	return sb.String()
}

func escapeLabelValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
