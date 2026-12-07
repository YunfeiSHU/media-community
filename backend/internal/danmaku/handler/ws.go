package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/example/media-platform/internal/danmaku/config"
	"github.com/example/media-platform/internal/danmaku/dto"
	"github.com/example/media-platform/internal/danmaku/infra/hub"
	pkgauth "github.com/example/media-platform/pkg/auth"
	"github.com/example/media-platform/pkg/errs"
	"github.com/example/media-platform/pkg/httpx"
	"github.com/example/media-platform/pkg/identity"
	"github.com/example/media-platform/pkg/response"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"
)

const (
	sendTimeout   = 5 * time.Second
	wsTicketPref  = "danmaku:ws_ticket:"
	defaultTicket = 30 * time.Second
)

// DanmakuGateway 抽象 WSHandler 对核心业务逻辑的依赖，便于 monolith（直连 Service）与 danmaku-edge（Redis + HTTP 转发）复用同一协议处理。
type DanmakuGateway interface {
	CheckJoinable(ctx context.Context, roomID, videoID string) error
	RoomHotCount(ctx context.Context, roomID string) (int64, error)
	Send(ctx context.Context, in dto.SendInput) (*dto.SendResult, error)
}

type wsTicketPayload struct {
	UID     string `json:"uid"`
	Role    string `json:"role"`
	RoomID  string `json:"roomId,omitempty"`
	VideoID string `json:"videoId,omitempty"`
}

// WSHandler 处理 WebSocket 握手、协议帧、一次性票据签发与优雅关闭。
type WSHandler struct {
	cfg      *config.Config
	hub      *hub.Hub
	svc      DanmakuGateway
	rdb      *redis.Client
	verifier *pkgauth.Verifier
	log      *slog.Logger
	upgrader websocket.Upgrader
	hubCfg   hub.Config
}

// NewWSHandler 构造 WebSocket handler。
func NewWSHandler(cfg *config.Config, h *hub.Hub, svc DanmakuGateway, log *slog.Logger) *WSHandler {
	if log == nil {
		log = slog.Default()
	}
	hubCfg := hub.Config{
		ReadBufferSize:  cfg.WS.ReadBufferSize,
		WriteBufferSize: cfg.WS.WriteBufferSize,
		WriteWait:       cfg.WS.WriteWait,
		PongWait:        cfg.WS.PongWait,
		PingPeriod:      cfg.WS.PingPeriod,
		MaxConnsPerUser: cfg.WS.MaxConnsPerUser,
		MaxFrameBytes:   cfg.WS.MaxFrameBytes,
		RoomIdleGrace:   cfg.WS.RoomIdleGrace,
		BatchInterval:   cfg.WS.BatchInterval,
	}
	return &WSHandler{
		cfg:    cfg,
		hub:    h,
		svc:    svc,
		log:    log,
		hubCfg: hubCfg,
		upgrader: websocket.Upgrader{
			ReadBufferSize:   cfg.WS.ReadBufferSize,
			WriteBufferSize:  cfg.WS.WriteBufferSize,
			HandshakeTimeout: 10 * time.Second,
			CheckOrigin: func(r *http.Request) bool {
				origin := r.Header.Get("Origin")
				if origin == "" {
					// 非浏览器客户端（脚本 / 播放器）不发 Origin；不做来源校验。
					return true
				}
				return cfg.WS.OriginAllowed(origin)
			},
		},
	}
}

// WithEdgeAuth 注入 Redis（用于消费一次性 WS Ticket 与 jti 黑名单）及本地 JWT 验签器。
func (h *WSHandler) WithEdgeAuth(rdb *redis.Client, verifier *pkgauth.Verifier) *WSHandler {
	h.rdb = rdb
	h.verifier = verifier
	return h
}

// IssueTicket 处理 `POST /api/v1/danmaku/ws-ticket`：为已登录用户签发一次性短期 WS 握手票据（默认 30s）。
func (h *WSHandler) IssueTicket(c *gin.Context) {
	u, err := identity.Require(c)
	if err != nil {
		response.Fail(c, err)
		return
	}
	if h.rdb == nil {
		response.Fail(c, errs.CodeDependencyDown.New("票据服务不可用"))
		return
	}
	var req dto.WSTicketRequest
	_ = httpx.BindJSONOptional(c, &req)

	ttl := h.cfg.WS.TicketTTL
	if ttl <= 0 {
		ttl = defaultTicket
	}
	ticket := newRandomHex(16)
	raw, err := json.Marshal(wsTicketPayload{
		UID:     u.UID,
		Role:    u.Role,
		RoomID:  strings.TrimSpace(req.RoomID),
		VideoID: strings.TrimSpace(req.VideoID),
	})
	if err != nil {
		response.Fail(c, errs.CodeInternal.Plain())
		return
	}
	if err := h.rdb.Set(c.Request.Context(), wsTicketPref+ticket, raw, ttl).Err(); err != nil {
		h.log.Error("issue_ws_ticket_failed", "uid", u.UID, "error", err)
		response.Fail(c, errs.CodeDependencyDown.New("签发 WS 票据失败"))
		return
	}

	response.Success(c, dto.WSTicketResult{
		Ticket:       ticket,
		ExpiresInSec: int(ttl.Seconds()),
	})
}

// Serve 处理 `GET /ws/danmaku?roomId=&videoId=&uid=&nickname=`。
//
// uid 允许从 query 传入：**浏览器的 WebSocket 无法自定义请求头**，
// 生产环境应强制 WSS 并由网关校验 JWT 后再放行升级；
// 若网关注入了 `X-User-Id`，这里以请求头为准（比 query 可信）。
func (h *WSHandler) Serve(c *gin.Context) {
	roomID := strings.TrimSpace(c.Query("roomId"))
	videoID := strings.TrimSpace(c.Query("videoId"))
	nickname := strings.TrimSpace(c.Query("nickname"))

	if roomID == "" && videoID == "" {
		h.renderPreUpgradeError(c, errs.CodeInvalidParam.New("必须提供 roomId 或 videoId"))
		return
	}
	if roomID != "" && videoID != "" {
		h.renderPreUpgradeError(c, errs.CodeInvalidParam.New("roomId 与 videoId 只能提供一个"))
		return
	}

	uid, role, err := h.resolveIdentity(c, roomID, videoID)
	if err != nil {
		h.renderPreUpgradeError(c, err)
		return
	}

	if err := h.svc.CheckJoinable(c.Request.Context(), roomID, videoID); err != nil {
		h.renderPreUpgradeError(c, err)
		return
	}

	conn, err := h.upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		// Upgrade 失败时它自己已经写过 HTTP 响应，这里只记日志。
		h.log.Warn("ws_upgrade_failed", "roomId", roomID, "videoId", videoID, "err", err.Error())
		return
	}

	subject := hub.SubjectKey(roomID, videoID)
	client := hub.NewClient(h.hub, conn, hub.ClientMeta{
		ID:       newClientID(),
		Subject:  subject,
		RoomID:   roomID,
		VideoID:  videoID,
		UID:      uid,
		Role:     role,
		Nickname: nickname,
		ReadOnly: uid == "",
	}, h.hubCfg, h.onMessage, h.log)

	h.hub.Register(client)

	// welcome 必须在 Register 之后：它的 onlineCount 要包含本连接。
	hotCount := int64(0)
	if roomID != "" {
		if n, err := h.svc.RoomHotCount(c.Request.Context(), roomID); err == nil {
			hotCount = n
		}
	}
	client.SendFrame(hub.TypeWelcome, hub.WelcomeData{
		ClientID:    client.ID,
		RoomID:      roomID,
		VideoID:     videoID,
		UID:         uid,
		ReadOnly:    client.ReadOnly,
		OnlineCount: h.hub.Online(subject),
		HotCount:    hotCount,
		ServerTime:  time.Now(),
	})

	h.log.Info("ws_connected",
		"clientId", client.ID, "roomId", roomID, "videoId", videoID,
		"uid", uid, "readOnly", client.ReadOnly, "online", h.hub.Online(subject))

	// Serve 阻塞在 readPump 上，直到连接出错 / 被关闭（含被踢）。
	client.Serve()

	h.hub.Unregister(client)
	client.CloseWith(hub.CloseNormalClosure, "连接结束")

	h.log.Info("ws_disconnected",
		"clientId", client.ID, "subject", subject,
		"dropped", client.Dropped(), "durationSec", int(time.Since(client.ConnectedAt).Seconds()))
}

// onMessage 处理客户端帧。
//
// 业务错误一律回 `error` 帧而**不关连接**（设计文档 §10.2）：
// 一条弹幕被限流不代表连接坏了，关连接只会引发重连风暴。
func (h *WSHandler) onMessage(client *hub.Client, frame hub.Frame) {
	switch frame.Type {
	case hub.TypePing:
		client.SendFrame(hub.TypePong, hub.PongData{ServerTime: time.Now()})

	case hub.TypeDanmaku:
		if client.ReadOnly {
			client.SendError(errs.CodeUnauthorized.Code, "游客不能发送弹幕")
			return
		}

		var in hub.InboundDanmaku
		if err := frame.Bind(&in); err != nil {
			client.SendError(errs.CodeInvalidParam.Code, err.Error())
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()

		// roomId / videoId 以握手参数为准，帧内不传 —— 防跨房间注入。
		result, err := h.svc.Send(ctx, dto.SendInput{
			RoomID:      client.RoomID,
			VideoID:     client.VideoID,
			UID:         client.UID,
			Nickname:    client.Nickname,
			Content:     in.Content,
			Color:       in.Color,
			Position:    in.Position,
			TimeMs:      in.TimeMs,
			ClientMsgID: in.ClientMsgID,
		})
		if err != nil {
			h.sendErrorFrame(client, err)
			return
		}
		// 发送者自己会通过房间广播收到这条弹幕（与其他人完全同一条），
		// 因此这里不再单独回包，客户端只需处理 danmaku 帧。
		_ = result

	default:
		client.SendError(errs.CodeInvalidParam.Code, "不支持的帧类型: "+frame.Type)
	}
}

// sendErrorFrame 把业务错误编码成 error 帧（带上 retryAfterMs）。
func (h *WSHandler) sendErrorFrame(client *hub.Client, err error) {
	be, ok := errs.AsBizError(err)
	if !ok {
		h.log.Error("ws_send_failed", "clientId", client.ID, "err", err.Error())
		client.SendFrame(hub.TypeError, hub.ErrorData{
			Code:    errs.CodeInternal.Code,
			Message: errs.CodeInternal.Message,
		})
		return
	}

	data := hub.ErrorData{Code: be.Code.Code, Message: be.Message()}
	if extra, ok := be.ExtraData().(map[string]any); ok {
		if ms, ok := extra["retryAfterMs"].(int64); ok {
			data.RetryAfterMs = ms
		}
	}
	client.SendFrame(hub.TypeError, data)
}

// renderPreUpgradeError 在升级前返回统一响应体（HTTP 400/403 等，不升级连接）。
func (h *WSHandler) renderPreUpgradeError(c *gin.Context, err error) {
	be, ok := errs.AsBizError(err)
	if !ok {
		c.JSON(http.StatusInternalServerError, response.Body{
			Code: errs.CodeInternal.Code, Message: errs.CodeInternal.Message, Data: nil,
		})
		return
	}
	c.JSON(be.Code.HTTPStatus, response.Body{
		Code: be.Code.Code, Message: be.Message(), Data: be.ExtraData(),
	})
}

// resolveIdentity 按安全优先级解析连接身份：
// 1. 网关注入的 X-User-Id / X-User-Role；
// 2. 一次性短期 WS Ticket（?ticket=...，GETDEL 原子消费）；
// 3. 直连边缘时的 ?access_token=...（由本地 JWKS/HS256 验签器核验）；
// 4. 仅 local 调试模式兼容 ?uid=...；其余无凭证一律按游客（只读）放行。
func (h *WSHandler) resolveIdentity(c *gin.Context, roomID, videoID string) (uid, role string, err error) {
	if headerUID := strings.TrimSpace(c.GetHeader(identity.HeaderUserID)); headerUID != "" {
		return headerUID, strings.TrimSpace(c.GetHeader(identity.HeaderUserRole)), nil
	}

	if ticket := strings.TrimSpace(c.Query("ticket")); ticket != "" {
		if h.rdb == nil {
			return "", "", errs.CodeUnauthorized.New("票据校验不可用")
		}
		raw, err := h.rdb.GetDel(c.Request.Context(), wsTicketPref+ticket).Result()
		if err != nil {
			return "", "", errs.CodeUnauthorized.New("WS 票据无效或已过期")
		}
		var payload wsTicketPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload.UID == "" {
			return "", "", errs.CodeUnauthorized.New("WS 票据载荷无效")
		}
		if payload.RoomID != "" && payload.RoomID != roomID {
			return "", "", errs.CodeForbidden.New("WS 票据房间不匹配")
		}
		if payload.VideoID != "" && payload.VideoID != videoID {
			return "", "", errs.CodeForbidden.New("WS 票据视频不匹配")
		}
		return payload.UID, payload.Role, nil
	}

	if token := strings.TrimSpace(c.Query("access_token")); token != "" {
		if h.verifier == nil {
			return "", "", errs.CodeUnauthorized.New("边缘 JWT 验签未启用")
		}
		claims, err := h.verifier.Verify(c.Request.Context(), token, h.rdb)
		if err != nil {
			return "", "", errs.CodeUnauthorized.New("WebSocket 令牌无效: " + err.Error())
		}
		return claims.UID, claims.Role, nil
	}

	if h.cfg.IsDebug() {
		if qUID := strings.TrimSpace(c.Query("uid")); qUID != "" {
			return qUID, "user", nil
		}
	}
	return "", "", nil
}

// newClientID 生成形如 `c-8f2a1b` 的连接标识（仅用于日志与 welcome 帧）。
func newClientID() string {
	return "c-" + newRandomHex(3)
}

func newRandomHex(byteLen int) string {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", byteLen*2)
	}
	return hex.EncodeToString(buf)
}
