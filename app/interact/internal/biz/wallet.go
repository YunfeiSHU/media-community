package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

// DeductStatus mirrors the status codes returned by DeductGiftLuaScript.
type DeductStatus int

const (
	// DeductStatusInsufficient maps to the Lua {-1, balance, ""} result.
	DeductStatusInsufficient DeductStatus = -1
	// DeductStatusDuplicate maps to the Lua {0, balance, existing_ledger_id} result.
	DeductStatusDuplicate DeductStatus = 0
	// DeductStatusSuccess maps to the Lua {1, new_balance, ledger_id} result.
	DeductStatusSuccess DeductStatus = 1
)

// DeductResult is the normalized outcome of an atomic wallet deduction.
type DeductResult struct {
	Status       DeductStatus
	BalanceCents int64
	LedgerID     string
}

// WalletEngine provides atomic, idempotent gift balance deduction.
type WalletEngine interface {
	DeductGift(ctx context.Context, senderUID, idempotencyKey string, totalCents int64, ledgerID string) (DeductResult, error)
}

// GiftLedgerEvent is the billing ledger event produced after a successful
// deduction. Production implementations publish it to Kafka topic
// "interact.gift.ledger" with idempotent producer semantics.
type GiftLedgerEvent struct {
	LedgerID        string `json:"ledger_id"`
	IdempotencyKey  string `json:"idempotency_key"`
	RoomID          string `json:"room_id"`
	SenderUID       string `json:"sender_uid"`
	ReceiverUID     string `json:"receiver_uid"`
	GiftID          string `json:"gift_id"`
	Quantity        int32  `json:"quantity"`
	UnitPriceCents  int64  `json:"unit_price_cents"`
	TotalCents      int64  `json:"total_cents"`
	CreatedAtUnixMs int64  `json:"created_at_unix_ms"`
}

// KafkaProducer emits billing ledger events asynchronously.
type KafkaProducer interface {
	ProduceGiftLedger(ctx context.Context, event GiftLedgerEvent) error
}

type giftBroadcastPayload struct {
	Type           string `json:"type"`
	LedgerID       string `json:"ledger_id"`
	RoomID         string `json:"room_id"`
	SenderUID      string `json:"sender_uid"`
	ReceiverUID    string `json:"receiver_uid"`
	GiftID         string `json:"gift_id"`
	Quantity       int32  `json:"quantity"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	TotalCents     int64  `json:"total_cents"`
	TimestampMs    int64  `json:"timestamp_ms"`
}

// SendGift executes the strong-consistency gift path: atomic idempotent wallet
// deduction, Kafka billing ledger delivery, and immediate reliable broadcast to
// the room_gift:<room_id> channel.
func (uc *InteractUsecase) SendGift(ctx context.Context, req *interactv1.SendGiftRequest) (*interactv1.SendGiftResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	senderUID := strings.TrimSpace(req.GetSenderUid())
	receiverUID := strings.TrimSpace(req.GetReceiverUid())
	giftID := strings.TrimSpace(req.GetGiftId())
	idempotencyKey := strings.TrimSpace(req.GetIdempotencyKey())
	if roomID == "" || senderUID == "" || receiverUID == "" || giftID == "" || idempotencyKey == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id, sender_uid, receiver_uid, gift_id and idempotency_key are required")
	}
	quantity := int64(req.GetQuantity())
	unitPrice := req.GetUnitPriceCents()
	if quantity <= 0 || unitPrice <= 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("quantity and unit_price_cents must be positive")
	}
	if quantity > math.MaxInt64/unitPrice {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("gift total amount overflows")
	}
	totalCents := quantity * unitPrice

	ledgerID := "ledger_" + randHex(10)
	result, err := uc.wallet.DeductGift(ctx, senderUID, idempotencyKey, totalCents, ledgerID)
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("wallet deduction failed: %v", err)
	}
	switch result.Status {
	case DeductStatusInsufficient:
		return nil, commonv1.ErrorErrorReasonInsufficientBalance("insufficient balance: need %d cents", totalCents)
	case DeductStatusDuplicate:
		return &interactv1.SendGiftResponse{
			LedgerId:              result.LedgerID,
			RemainingBalanceCents: result.BalanceCents,
			Deduplicated:          true,
		}, nil
	case DeductStatusSuccess:
		// Continue to the side-effect pipeline below.
	default:
		return nil, commonv1.ErrorErrorReasonUnspecified("unknown wallet deduction status: %d", result.Status)
	}

	now := time.Now()
	event := GiftLedgerEvent{
		LedgerID:        result.LedgerID,
		IdempotencyKey:  idempotencyKey,
		RoomID:          roomID,
		SenderUID:       senderUID,
		ReceiverUID:     receiverUID,
		GiftID:          giftID,
		Quantity:        int32(quantity),
		UnitPriceCents:  unitPrice,
		TotalCents:      totalCents,
		CreatedAtUnixMs: now.UnixMilli(),
	}

	// Detach from caller cancellation so a disconnected RPC cannot drop the
	// ledger event or reliable gift broadcast after money has been deducted.
	sideCtx, cancel := sideEffectContext(ctx)
	defer cancel()

	var sideErrs []error
	if err := uc.kafka.ProduceGiftLedger(sideCtx, event); err != nil {
		sideErrs = append(sideErrs, fmt.Errorf("produce gift ledger: %w", err))
	}
	payload, err := json.Marshal(giftBroadcastPayload{
		Type:           "gift",
		LedgerID:       result.LedgerID,
		RoomID:         roomID,
		SenderUID:      senderUID,
		ReceiverUID:    receiverUID,
		GiftID:         giftID,
		Quantity:       int32(quantity),
		UnitPriceCents: unitPrice,
		TotalCents:     totalCents,
		TimestampMs:    now.UnixMilli(),
	})
	if err != nil {
		sideErrs = append(sideErrs, fmt.Errorf("marshal gift broadcast: %w", err))
	} else if err := uc.publisher.Publish(sideCtx, centrifugo.GiftChannel(roomID), string(payload)); err != nil {
		sideErrs = append(sideErrs, fmt.Errorf("broadcast gift: %w", err))
	}
	if len(sideErrs) > 0 {
		return nil, commonv1.ErrorErrorReasonOverloaded("gift side effects failed: %v", errors.Join(sideErrs...))
	}

	return &interactv1.SendGiftResponse{
		LedgerId:              result.LedgerID,
		RemainingBalanceCents: result.BalanceCents,
		Deduplicated:          false,
	}, nil
}
