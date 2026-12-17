package data

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/media-project/media-project/pkg/media/centrifugo"
)

// CentrifugoSystemNotifier broadcasts room_banned system signaling messages to
// the isolated room_sys:<room_id> channel through Centrifugo.
type CentrifugoSystemNotifier struct {
	publisher centrifugo.Publisher
}

// NewCentrifugoSystemNotifier constructs a notifier from environment variables
// with local-development defaults.
func NewCentrifugoSystemNotifier() *CentrifugoSystemNotifier {
	baseURL := os.Getenv("CENTRIFUGO_API_URL")
	if baseURL == "" {
		baseURL = "http://localhost:8000"
	}
	apiKey := os.Getenv("CENTRIFUGO_API_KEY")
	if apiKey == "" {
		apiKey = "local_dev_http_api_key"
	}
	return NewCentrifugoSystemNotifierWithPublisher(centrifugo.NewHTTPAPIPublisher(baseURL, apiKey))
}

// NewCentrifugoSystemNotifierWithPublisher constructs a notifier over an
// injected publisher (useful for tests and shared transport reuse).
func NewCentrifugoSystemNotifierWithPublisher(publisher centrifugo.Publisher) *CentrifugoSystemNotifier {
	return &CentrifugoSystemNotifier{publisher: publisher}
}

type roomBannedPayload struct {
	Reason string `json:"reason,omitempty"`
}

type roomBannedEvent struct {
	Type        string            `json:"type"`
	EventType   string            `json:"event_type"`
	RoomID      string            `json:"room_id"`
	Payload     roomBannedPayload `json:"payload"`
	TimestampMs int64             `json:"timestamp_ms"`
}

// NotifyRoomBanned publishes a room_banned system event to room_sys:<room_id>.
func (n *CentrifugoSystemNotifier) NotifyRoomBanned(ctx context.Context, roomID, reason string) error {
	if n == nil || n.publisher == nil {
		return fmt.Errorf("live-ctrl: centrifugo publisher is not configured")
	}
	if roomID == "" {
		return fmt.Errorf("live-ctrl: room_id is required")
	}
	payload, err := json.Marshal(roomBannedEvent{
		Type:        "system_event",
		EventType:   "room_banned",
		RoomID:      roomID,
		Payload:     roomBannedPayload{Reason: reason},
		TimestampMs: time.Now().UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("live-ctrl: marshal room_banned event: %w", err)
	}
	return n.publisher.Publish(ctx, centrifugo.SystemChannel(roomID), string(payload))
}
