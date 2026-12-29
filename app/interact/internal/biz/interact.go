package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/media/centrifugo"
	"github.com/media-project/media-project/pkg/moderation"
)

const (
	defaultWSURL      = "ws://localhost:8000/connection/websocket"
	defaultTokenTTL   = time.Hour
	sideEffectTimeout = 2 * time.Second
)

// InteractConfig configures WSS token issuance for the interact service.
type InteractConfig struct {
	WSURL       string
	TokenSecret string
	TokenTTL    time.Duration
}

// InteractUsecase orchestrates WSS token issuance, danmaku throttling/broadcast,
// aggregated likes, strong-consistency gifts and system events.
type InteractUsecase struct {
	wallet        WalletEngine
	kafka         KafkaProducer
	publisher     centrifugo.Publisher
	aggregator    *LikeAggregator
	danmaku       *DanmakuLimiter
	contributions ContributionStore
	outbox        GiftOutboxStore
	cfg           InteractConfig

	policyMu sync.RWMutex
	policy   InteractPolicy

	catalogMu sync.RWMutex
	catalog   GiftCatalogSnapshot

	moderationMu       sync.RWMutex
	moderator          TextModerator
	muteStore          MuteStore
	auditSink          ModerationEventSink
	violationThreshold int
	muteDuration       time.Duration
}

// NewInteractUsecase constructs InteractUsecase and subscribes to the
// "interact.policy" hot config key.
func NewInteractUsecase(
	wallet WalletEngine,
	kafka KafkaProducer,
	publisher centrifugo.Publisher,
	aggregator *LikeAggregator,
	hotConfig *config.HotConfigStore,
	cfg InteractConfig,
) (*InteractUsecase, error) {
	if wallet == nil {
		return nil, fmt.Errorf("interact: wallet engine is required")
	}
	if kafka == nil {
		return nil, fmt.Errorf("interact: kafka producer is required")
	}
	if publisher == nil {
		return nil, fmt.Errorf("interact: publisher is required")
	}
	if aggregator == nil {
		return nil, fmt.Errorf("interact: like aggregator is required")
	}
	if cfg.TokenSecret == "" {
		return nil, fmt.Errorf("interact: ws token secret is required")
	}
	if cfg.WSURL == "" {
		cfg.WSURL = defaultWSURL
	}
	if cfg.TokenTTL <= 0 {
		cfg.TokenTTL = defaultTokenTTL
	}
	uc := &InteractUsecase{
		wallet:             wallet,
		kafka:              kafka,
		publisher:          publisher,
		aggregator:         aggregator,
		danmaku:            NewDanmakuLimiter(DefaultDanmakuMaxPerSec),
		contributions:      NewMemoryContributionStore(),
		cfg:                cfg,
		policy:             DefaultInteractPolicy(),
		catalog:            DefaultGiftCatalog(),
		moderator:          moderation.NewTrieFilter(nil),
		muteStore:          NewMemoryMuteStore(),
		auditSink:          NewMemoryModerationEventSink(),
		violationThreshold: DefaultViolationMuteThreshold,
		muteDuration:       DefaultMuteDuration,
	}
	if hotConfig != nil {
		if err := hotConfig.Watch(PolicyConfigKey, uc.handlePolicyUpdate); err != nil {
			return nil, fmt.Errorf("interact: watch %s: %w", PolicyConfigKey, err)
		}
		if err := hotConfig.Watch(GiftCatalogConfigKey, uc.handleGiftCatalogUpdate); err != nil {
			return nil, fmt.Errorf("interact: watch %s: %w", GiftCatalogConfigKey, err)
		}
	}
	return uc, nil
}

// WithGiftCatalog replaces the active server-authoritative gift catalog.
func (uc *InteractUsecase) WithGiftCatalog(snapshot GiftCatalogSnapshot) *InteractUsecase {
	if len(snapshot.Items) == 0 {
		return uc
	}
	uc.catalogMu.Lock()
	defer uc.catalogMu.Unlock()
	if snapshot.Version <= 0 {
		snapshot.Version = 1
	}
	uc.catalog = snapshot.Clone()
	return uc
}

func (uc *InteractUsecase) handleGiftCatalogUpdate(raw []byte) error {
	uc.catalogMu.Lock()
	defer uc.catalogMu.Unlock()
	next, err := ParseGiftCatalog(raw, uc.catalog)
	if err != nil {
		return err
	}
	uc.catalog = next
	return nil
}

// GiftCatalog returns a copy of the active server-authoritative gift catalog.
func (uc *InteractUsecase) GiftCatalog() GiftCatalogSnapshot {
	uc.catalogMu.RLock()
	defer uc.catalogMu.RUnlock()
	return uc.catalog.Clone()
}

// LookupGift resolves one gift SKU and catalog version from the server catalog.
func (uc *InteractUsecase) LookupGift(giftID string) (GiftCatalogItem, int64, bool) {
	uc.catalogMu.RLock()
	defer uc.catalogMu.RUnlock()
	item, ok := uc.catalog.Items[giftID]
	return item, uc.catalog.Version, ok
}

// WithContributionStore overrides the optional gift contribution store.
func (uc *InteractUsecase) WithContributionStore(store ContributionStore) *InteractUsecase {
	if store != nil {
		uc.contributions = store
	}
	return uc
}

// WithOutboxStore attaches a durable gift outbox store (paired with an
// OutboxWalletEngine) so transient Kafka or broadcast errors never lose a
// deducted gift ledger event.
func (uc *InteractUsecase) WithOutboxStore(store GiftOutboxStore) *InteractUsecase {
	if store != nil {
		uc.outbox = store
	}
	return uc
}

func (uc *InteractUsecase) handlePolicyUpdate(raw []byte) error {
	uc.policyMu.Lock()
	defer uc.policyMu.Unlock()
	next, err := ParseInteractPolicy(raw, uc.policy)
	if err != nil {
		return err
	}
	if err := uc.aggregator.SetWindow(next.LikeWindow); err != nil {
		return err
	}
	uc.danmaku.ApplyPolicy(next.DanmakuMaxPerSec, next.DisableDanmaku)
	uc.policy = next
	return nil
}

// Policy returns the current hot-updated interact policy.
func (uc *InteractUsecase) Policy() InteractPolicy {
	uc.policyMu.RLock()
	defer uc.policyMu.RUnlock()
	return uc.policy
}

// Aggregator returns the underlying like aggregator (also registered as a
// Kratos transport.Server for graceful shutdown flush).
func (uc *InteractUsecase) Aggregator() *LikeAggregator {
	return uc.aggregator
}

// IssueWsToken issues a room-scoped Centrifugo WSS connection token bound to the
// room_chat, room_gift and room_sys channels.
func (uc *InteractUsecase) IssueWsToken(_ context.Context, req *interactv1.IssueWsTokenRequest) (*interactv1.IssueWsTokenResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	userUID := strings.TrimSpace(req.GetUserUid())
	if roomID == "" || userUID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id and user_uid are required")
	}
	channels := centrifugo.RoomChannels(roomID)
	token, err := centrifugo.IssueConnectionToken(uc.cfg.TokenSecret, userUID, channels, uc.cfg.TokenTTL)
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("issue ws token: %v", err)
	}
	claims, err := centrifugo.VerifyConnectionToken(uc.cfg.TokenSecret, token)
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("verify ws token: %v", err)
	}
	return &interactv1.IssueWsTokenResponse{
		WsUrl:         uc.cfg.WSURL,
		Token:         token,
		Channels:      channels,
		ExpiresAtUnix: claims.ExpiresAt,
	}, nil
}

type danmakuPayload struct {
	Type        string `json:"type"`
	MessageID   string `json:"message_id"`
	RoomID      string `json:"room_id"`
	UserUID     string `json:"user_uid"`
	Content     string `json:"content"`
	Color       string `json:"color,omitempty"`
	Mode        int32  `json:"mode"`
	TimestampMs int64  `json:"timestamp_ms"`
}

// SendDanmaku applies the per-room hot-updatable token bucket and publishes
// admitted danmaku to room_chat:<room_id>. Throttled or disabled requests return
// accepted=false, throttled=true and are dropped without broadcast.
func (uc *InteractUsecase) SendDanmaku(ctx context.Context, req *interactv1.SendDanmakuRequest) (*interactv1.SendDanmakuResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	userUID := strings.TrimSpace(req.GetUserUid())
	content := strings.TrimSpace(req.GetContent())
	if roomID == "" || userUID == "" || content == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id, user_uid and content are required")
	}
	blocked, err := uc.moderateDanmaku(ctx, roomID, userUID, content)
	if err != nil {
		return nil, err
	}
	if blocked {
		return &interactv1.SendDanmakuResponse{
			Accepted:  false,
			Throttled: false,
			Moderated: true,
		}, nil
	}
	if !uc.danmaku.Allow(roomID) {
		return &interactv1.SendDanmakuResponse{
			Accepted:  false,
			Throttled: true,
			Moderated: false,
		}, nil
	}
	messageID := "dm_" + randHex(8)
	payload, err := json.Marshal(danmakuPayload{
		Type:        "danmaku",
		MessageID:   messageID,
		RoomID:      roomID,
		UserUID:     userUID,
		Content:     content,
		Color:       req.GetColor(),
		Mode:        req.GetMode(),
		TimestampMs: time.Now().UnixMilli(),
	})
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("marshal danmaku: %v", err)
	}
	if err := uc.publisher.Publish(ctx, centrifugo.ChatChannel(roomID), string(payload)); err != nil {
		return nil, commonv1.ErrorErrorReasonOverloaded("publish danmaku: %v", err)
	}
	return &interactv1.SendDanmakuResponse{
		Accepted:  true,
		Throttled: false,
		Moderated: false,
		MessageId: messageID,
	}, nil
}

// SendLike records likes into the per-room aggregation window.
func (uc *InteractUsecase) SendLike(_ context.Context, req *interactv1.SendLikeRequest) (*interactv1.SendLikeResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	userUID := strings.TrimSpace(req.GetUserUid())
	if roomID == "" || userUID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id and user_uid are required")
	}
	count := req.GetCount()
	if count <= 0 {
		count = 1
	}
	aggregated := uc.aggregator.AddLike(roomID, count)
	return &interactv1.SendLikeResponse{AggregatedWindowCount: aggregated}, nil
}

type systemEventPayload struct {
	Type        string          `json:"type"`
	EventType   string          `json:"event_type"`
	RoomID      string          `json:"room_id"`
	Payload     json.RawMessage `json:"payload"`
	TimestampMs int64           `json:"timestamp_ms"`
}

// BroadcastSystemEvent pushes a reliable system signaling message to
// room_sys:<room_id>.
func (uc *InteractUsecase) BroadcastSystemEvent(ctx context.Context, req *interactv1.BroadcastSystemEventRequest) (*interactv1.BroadcastSystemEventResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	eventType := strings.TrimSpace(req.GetEventType())
	if roomID == "" || eventType == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id and event_type are required")
	}
	rawPayload := strings.TrimSpace(req.GetPayloadJson())
	payloadJSON := json.RawMessage(`{}`)
	if rawPayload != "" {
		if !json.Valid([]byte(rawPayload)) {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("payload_json must be valid JSON")
		}
		payloadJSON = json.RawMessage(rawPayload)
	}
	payload, err := json.Marshal(systemEventPayload{
		Type:        "system_event",
		EventType:   eventType,
		RoomID:      roomID,
		Payload:     payloadJSON,
		TimestampMs: time.Now().UnixMilli(),
	})
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("marshal system event: %v", err)
	}
	if err := uc.publisher.Publish(ctx, centrifugo.SystemChannel(roomID), string(payload)); err != nil {
		return nil, commonv1.ErrorErrorReasonOverloaded("publish system event: %v", err)
	}
	return &interactv1.BroadcastSystemEventResponse{Delivered: true}, nil
}

func sideEffectContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), sideEffectTimeout)
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
