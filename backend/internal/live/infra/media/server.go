// Package media 抽象「媒体服务」这一外部依赖。
//
// 为什么需要一层抽象：本服务是**控制面**，不处理音视频。
// 真正的收流/转协议由 SRS 承担，而 SRS 在本地开发时往往没有，
// 因此把「拼推拉流地址」与「主动断流」收敛到 Server 接口，
// 用 mock / srs 两种实现切换（对齐 video-service 的 Transcoder 设计）。
package media

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/example/media-platform/internal/live/config"
)

// PlayURLs 是各协议播放地址。
type PlayURLs struct {
	HLS     string `json:"hls"`
	HTTPFLV string `json:"httpFlv"`
	WebRTC  string `json:"webrtc"`
	RTMP    string `json:"rtmp"`
}

// Server 是媒体服务适配器。
type Server interface {
	// Name 返回实现名（mock | srs）。
	Name() string
	// PushURL 返回主播推流地址。
	PushURL(streamKey, sessionID string) string
	// PushURLForClient 结合客户端 IP 与地域提示调度最近边缘节点返回推流地址。
	PushURLForClient(streamKey, sessionID, clientIP, regionHint string) string
	// PlayURLs 返回各协议播放地址。
	PlayURLs(streamKey string) PlayURLs
	// PlayURLsForClient 基于 GeoIP/CIDR/Region GSLB 选择最近边缘节点生成拉流地址，并返回命中节点标识。
	PlayURLsForClient(streamKey, clientIP, regionHint string) (PlayURLs, string)
	// KickOff 主动断开某路推流（只对真实 SRS 有效）。
	KickOff(ctx context.Context, streamKey string) error
	// Health 探活；mock 实现恒返回 nil。
	Health(ctx context.Context) error
}

// New 按配置构造媒体服务适配器。
func New(cfg config.Media) Server {
	if cfg.Driver == "srs" {
		return NewSRS(cfg)
	}
	return NewMock(cfg)
}

// urls 根据配置与 GSLB 调度器拼装地址；mock 与 srs 实现共用（差异只在「是否真的连 SRS」）。
type urls struct {
	cfg       config.Media
	scheduler *EdgeScheduler
}

func newURLs(cfg config.Media) urls {
	return urls{cfg: cfg, scheduler: NewEdgeScheduler(cfg.Edges)}
}

// PushURL 拼装推流地址。
func (u urls) PushURL(streamKey, sessionID string) string {
	return u.PushURLForClient(streamKey, sessionID, "", "")
}

// PushURLForClient 结合客户端地理位置挑选边缘 Ingest 节点拼装推流地址。
func (u urls) PushURLForClient(streamKey, sessionID, clientIP, regionHint string) string {
	rtmpHost, rtmpPort := u.cfg.RTMPHost, u.cfg.RTMPPort
	if edge, ok := u.scheduler.Select(clientIP, regionHint); ok {
		if edge.RTMPHost != "" {
			rtmpHost = edge.RTMPHost
		}
		if edge.RTMPPort > 0 {
			rtmpPort = edge.RTMPPort
		}
	}
	base := fmt.Sprintf("rtmp://%s:%d/%s/%s", rtmpHost, rtmpPort, u.cfg.App, streamKey)
	if sessionID == "" {
		return base
	}
	return base + "?session=" + url.QueryEscape(sessionID)
}

// PlayURLs 拼装四个协议的播放地址。
func (u urls) PlayURLs(streamKey string) PlayURLs {
	out, _ := u.PlayURLsForClient(streamKey, "", "")
	return out
}

// PlayURLsForClient 根据客户端 IP / 区域提示走 GSLB 边缘节点生成播放地址，无边缘配置时退回单节点默认地址。
func (u urls) PlayURLsForClient(streamKey, clientIP, regionHint string) (PlayURLs, string) {
	rtmpHost, rtmpPort := u.cfg.RTMPHost, u.cfg.RTMPPort
	httpPort := u.cfg.HTTPPort
	webrtcHost, webrtcPort := u.cfg.WebRTCHost, u.cfg.WebRTCPort
	publicBase := strings.TrimRight(u.cfg.PublicBase, "/")
	nodeTag := "origin"

	if edge, ok := u.scheduler.Select(clientIP, regionHint); ok {
		if edge.Name != "" {
			nodeTag = edge.Name
		} else if edge.Region != "" {
			nodeTag = edge.Region
		}
		if edge.RTMPHost != "" {
			rtmpHost = edge.RTMPHost
		}
		if edge.RTMPPort > 0 {
			rtmpPort = edge.RTMPPort
		}
		if edge.HTTPPort > 0 {
			httpPort = edge.HTTPPort
		}
		if edge.WebRTCHost != "" {
			webrtcHost = edge.WebRTCHost
		}
		if edge.WebRTCPort > 0 {
			webrtcPort = edge.WebRTCPort
		}
		if edge.PublicBase != "" {
			publicBase = strings.TrimRight(edge.PublicBase, "/")
		}
	}

	httpBase := fmt.Sprintf("http://%s:%d/%s", rtmpHost, httpPort, u.cfg.App)
	if publicBase != "" {
		httpBase = publicBase + "/" + u.cfg.App
	}
	rtmpBase := fmt.Sprintf("rtmp://%s:%d/%s", rtmpHost, rtmpPort, u.cfg.App)
	return PlayURLs{
		HLS:     fmt.Sprintf("%s/%s.m3u8", httpBase, streamKey),
		HTTPFLV: fmt.Sprintf("%s/%s.flv", httpBase, streamKey),
		WebRTC:  fmt.Sprintf("webrtc://%s:%d/%s/%s", webrtcHost, webrtcPort, u.cfg.App, streamKey),
		RTMP:    fmt.Sprintf("%s/%s", rtmpBase, streamKey),
	}, nodeTag
}

// SessionFromParam 从 SRS 回调的 param 字段（形如 "?session=xxx&secret=yyy"）里取值。
//
// SRS 把推流地址的 query 原样放进 param，因此这里只做最小的解析：
// 加 "?" 前缀后再用 net/url 解析，避免业务代码到处手写字符串切割。
func SessionFromParam(param string) string {
	values, err := url.ParseQuery(trimQuestion(param))
	if err != nil {
		return ""
	}
	return values.Get("session")
}

// ParamValue 从 SRS 回调的 param 里取任意 query 参数。
func ParamValue(param, key string) string {
	values, err := url.ParseQuery(trimQuestion(param))
	if err != nil {
		return ""
	}
	return values.Get(key)
}

func trimQuestion(in string) string {
	if len(in) > 0 && in[0] == '?' {
		return in[1:]
	}
	return in
}
