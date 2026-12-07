package events

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// 跨服务路由键常量（<域>.<事件>）。
const (
	RoutingVideoUploaded   = "video.uploaded"
	RoutingVideoTranscoded = "video.transcoded"
	RoutingLiveStarted     = "live.started"
	RoutingLiveStopped     = "live.stopped"
	RoutingDanmakuCreated  = "danmaku.created"
)

// ExchangePrefix 是所有业务交换机的统一前缀。
const ExchangePrefix = "go.media."

// ExchangeFor 由路由键推导**生产方**交换机。
//
// 约定：路由键形如 "<域>.<事件>"，域就是交换机后缀：
//
//	video.uploaded  → go.media.video
//	live.started    → go.media.live
//	danmaku.created → go.media.danmaku
//
// 订阅时必须绑定到生产方的交换机，而不是消费方自己的交换机。
func ExchangeFor(routingKey string) string {
	domain := routingKey
	if i := strings.Index(routingKey, "."); i > 0 {
		domain = routingKey[:i]
	}
	return ExchangePrefix + domain
}

// Event 是所有事件的统一信封。
//
// EventID 是幂等键：MQ 至少一次投递语义下，消费侧必须据此去重。
type Event struct {
	EventID    string          `json:"eventId"`
	EventType  string          `json:"eventType"`
	OccurredAt time.Time       `json:"occurredAt"`
	TraceID    string          `json:"traceId"`
	Payload    json.RawMessage `json:"payload"`
}

// New 构造事件，payload 会被序列化为 JSON。
func New(eventType, traceID string, payload any) (Event, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Event{}, fmt.Errorf("序列化事件载荷失败: %w", err)
	}
	return Event{
		EventID:    uuid.NewString(),
		EventType:  eventType,
		OccurredAt: time.Now(),
		TraceID:    traceID,
		Payload:    raw,
	}, nil
}

// Decode 把载荷反序列化到 v。
func (e Event) Decode(v any) error {
	if len(e.Payload) == 0 {
		return fmt.Errorf("事件 %s 载荷为空", e.EventID)
	}
	return json.Unmarshal(e.Payload, v)
}

// Encode 把事件序列化为 JSON（发送前调用）。
func (e Event) Encode() ([]byte, error) {
	return json.Marshal(e)
}
