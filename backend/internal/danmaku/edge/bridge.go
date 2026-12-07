// Package edge 实现无状态边缘长连接网关（danmaku-edge）所需的轻量桥接与在线人数聚合上报。
package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/example/media-platform/internal/danmaku/config"
	"github.com/example/media-platform/internal/danmaku/dto"
	"github.com/example/media-platform/internal/danmaku/errcode"
	"github.com/example/media-platform/internal/danmaku/infra/cache"
	"github.com/example/media-platform/pkg/errs"
	"github.com/example/media-platform/pkg/identity"
	"github.com/example/media-platform/pkg/trace"
)

// Bridge 为无状态 danmaku-edge 实现 handler.DanmakuGateway：
// 不连接 MySQL 与 RabbitMQ，读操作直查中心 Redis，弹幕写请求透传给 danmaku-core。
type Bridge struct {
	cfg        *config.Config
	recent     *cache.RecentCache
	httpClient *http.Client
	coreURL    string
	log        *slog.Logger
}

// NewBridge 构造边缘桥接器。
func NewBridge(cfg *config.Config, recent *cache.RecentCache, log *slog.Logger) *Bridge {
	if log == nil {
		log = slog.Default()
	}
	return &Bridge{
		cfg:        cfg,
		recent:     recent,
		httpClient: &http.Client{Timeout: 5 * time.Second},
		coreURL:    strings.TrimRight(cfg.Edge.CoreURL, "/"),
		log:        log,
	}
}

// CheckJoinable 基于 Redis 直播状态判定是否允许建立长连接。
func (b *Bridge) CheckJoinable(ctx context.Context, roomID, videoID string) error {
	if roomID == "" {
		return nil
	}
	living, known, err := b.recent.Living(ctx, roomID)
	if err != nil {
		b.log.Warn("edge_check_living_failed", "roomId", roomID, "error", err)
		return nil
	}
	if !known {
		if b.cfg.Danmaku.RequireLiving {
			return errcode.RoomNotLiving.New("直播间未开播")
		}
		return nil
	}
	if !living {
		return errcode.RoomNotLiving.New("直播已结束")
	}
	return nil
}

// RoomHotCount 直接从 Redis 热缓存读取房间弹幕数，供 welcome 帧使用。
func (b *Bridge) RoomHotCount(ctx context.Context, roomID string) (int64, error) {
	return b.recent.RoomLen(ctx, roomID)
}

type coreEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// Send 将边缘收到的上行弹幕安全转发给 danmaku-core 执行敏感词校验、限流与持久化广播。
func (b *Bridge) Send(ctx context.Context, in dto.SendInput) (*dto.SendResult, error) {
	reqBody := dto.SendRequest{
		RoomID:      in.RoomID,
		VideoID:     in.VideoID,
		Content:     in.Content,
		Color:       in.Color,
		Position:    in.Position,
		TimeMs:      in.TimeMs,
		ClientMsgID: in.ClientMsgID,
		Nickname:    in.Nickname,
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, errs.CodeInternal.Plain()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.coreURL+"/api/v1/danmaku/send", bytes.NewReader(raw))
	if err != nil {
		return nil, errs.CodeInternal.Plain()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(identity.HeaderUserID, in.UID)
	req.Header.Set(identity.HeaderUserRole, "user")
	if reqID := trace.From(ctx); reqID != "" {
		req.Header.Set("X-Request-Id", reqID)
	}

	resp, err := b.httpClient.Do(req)
	if err != nil {
		b.log.Warn("edge_forward_send_failed", "coreUrl", b.coreURL, "error", err)
		return nil, errs.CodeDependencyDown.New("弹幕核心服务暂不可用")
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, errs.CodeDependencyDown.New("读取核心服务响应失败")
	}

	var env coreEnvelope
	if err := json.Unmarshal(respBytes, &env); err != nil {
		return nil, errs.CodeDependencyDown.New("解析核心服务响应失败")
	}
	if env.Code != 0 {
		code := errs.ErrorCode{Code: env.Code, HTTPStatus: resp.StatusCode, Message: env.Message}
		if len(env.Data) > 0 && string(env.Data) != "null" {
			var extra map[string]any
			if json.Unmarshal(env.Data, &extra) == nil {
				if v, ok := extra["retryAfterMs"].(float64); ok {
					extra["retryAfterMs"] = int64(v)
				}
				return nil, code.WithData(env.Message, extra)
			}
		}
		return nil, code.New(env.Message)
	}

	var result dto.SendResult
	if len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, &result); err != nil {
			return nil, fmt.Errorf("decode send result: %w", err)
		}
	}
	return &result, nil
}
