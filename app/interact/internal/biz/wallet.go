package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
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

	// MinWalletAmountCents and MaxWalletAmountCents bound wallet operations.
	MinWalletAmountCents int64 = 1
	MaxWalletAmountCents int64 = 10_000_000

	// DefaultContributionLimit and MaxContributionLimit bound contribution queries.
	DefaultContributionLimit = 20
	MaxContributionLimit     = 100
)

// DeductResult is the normalized outcome of an atomic wallet deduction.
type DeductResult struct {
	Status       DeductStatus
	BalanceCents int64
	LedgerID     string
}

// WalletEngine provides atomic, idempotent wallet deduction and recharge.
type WalletEngine interface {
	DeductGift(ctx context.Context, senderUID, idempotencyKey string, totalCents int64, ledgerID string) (DeductResult, error)
	GetBalance(ctx context.Context, uid string) (int64, error)
	Recharge(ctx context.Context, uid string, amountCents int64, idempotencyKey string) (int64, bool, error)
}

// RoomContribution is one aggregated room contributor entry.
type RoomContribution struct {
	UserUID    string
	TotalCents int64
}

// ContributionStore records settled gift ledger events and serves room rankings.
type ContributionStore interface {
	RecordGift(ctx context.Context, event GiftLedgerEvent) error
	ListTopContributions(ctx context.Context, roomID string, limit int) ([]RoomContribution, error)
}

// MemoryContributionStore is a concurrency-safe in-memory ContributionStore
// used by unit tests and pure in-memory runtime wiring.
type MemoryContributionStore struct {
	mu     sync.Mutex
	seen   map[string]struct{}
	totals map[string]map[string]int64
}

var _ ContributionStore = (*MemoryContributionStore)(nil)

// NewMemoryContributionStore constructs an empty MemoryContributionStore.
func NewMemoryContributionStore() *MemoryContributionStore {
	return &MemoryContributionStore{
		seen:   make(map[string]struct{}),
		totals: make(map[string]map[string]int64),
	}
}

// RecordGift records one idempotent gift contribution.
func (s *MemoryContributionStore) RecordGift(ctx context.Context, event GiftLedgerEvent) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	roomID := strings.TrimSpace(event.RoomID)
	senderUID := strings.TrimSpace(event.SenderUID)
	idempotencyKey := strings.TrimSpace(event.IdempotencyKey)
	if roomID == "" || senderUID == "" || idempotencyKey == "" {
		return fmt.Errorf("interact: room_id, sender_uid and idempotency_key are required")
	}
	if event.TotalCents < 0 {
		return fmt.Errorf("interact: total_cents must be non-negative")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}
	if _, exists := s.seen[idempotencyKey]; exists {
		return nil
	}
	s.seen[idempotencyKey] = struct{}{}
	if s.totals == nil {
		s.totals = make(map[string]map[string]int64)
	}
	roomTotals := s.totals[roomID]
	if roomTotals == nil {
		roomTotals = make(map[string]int64)
		s.totals[roomID] = roomTotals
	}
	roomTotals[senderUID] += event.TotalCents
	return nil
}

// ListTopContributions returns contributors ordered by total descending then UID.
func (s *MemoryContributionStore) ListTopContributions(ctx context.Context, roomID string, limit int) ([]RoomContribution, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	roomID = strings.TrimSpace(roomID)
	if roomID == "" || limit <= 0 {
		return []RoomContribution{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	roomTotals := s.totals[roomID]
	entries := make([]RoomContribution, 0, len(roomTotals))
	for uid, total := range roomTotals {
		entries = append(entries, RoomContribution{UserUID: uid, TotalCents: total})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].TotalCents != entries[j].TotalCents {
			return entries[i].TotalCents > entries[j].TotalCents
		}
		return entries[i].UserUID < entries[j].UserUID
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, nil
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
	CatalogVersion  int64  `json:"catalog_version,omitempty"`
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
	CatalogVersion int64  `json:"catalog_version,omitempty"`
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
	if quantity <= 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("quantity must be positive")
	}
	item, catalogVersion, ok := uc.LookupGift(giftID)
	if !ok || !item.Enabled || item.PriceCents <= 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("unknown or disabled gift_id %q", giftID)
	}
	clientPrice := req.GetUnitPriceCents() //nolint:staticcheck // intentional legacy client-price tamper guard (BUG-004)
	if clientPrice < 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("unit_price_cents must be non-negative")
	}
	if clientPrice > 0 && clientPrice != item.PriceCents {
		return nil, commonv1.ErrorErrorReasonInvalidArgument(
			"gift %q price mismatch: client=%d server=%d",
			giftID, clientPrice, item.PriceCents,
		)
	}
	unitPrice := item.PriceCents
	if quantity > math.MaxInt64/unitPrice {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("gift total amount overflows")
	}
	totalCents := quantity * unitPrice
	if totalCents < MinWalletAmountCents || totalCents > MaxWalletAmountCents {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("gift total amount out of range [%d,%d]", MinWalletAmountCents, MaxWalletAmountCents)
	}

	ledgerID := "ledger_" + randHex(10)
	now := time.Now()
	event := GiftLedgerEvent{
		LedgerID:        ledgerID,
		IdempotencyKey:  idempotencyKey,
		RoomID:          roomID,
		SenderUID:       senderUID,
		ReceiverUID:     receiverUID,
		GiftID:          giftID,
		Quantity:        int32(quantity),
		UnitPriceCents:  unitPrice,
		TotalCents:      totalCents,
		CatalogVersion:  catalogVersion,
		CreatedAtUnixMs: now.UnixMilli(),
	}
	payloadBytes, marshalErr := json.Marshal(giftBroadcastPayload{
		Type:           "gift",
		LedgerID:       ledgerID,
		RoomID:         roomID,
		SenderUID:      senderUID,
		ReceiverUID:    receiverUID,
		GiftID:         giftID,
		Quantity:       int32(quantity),
		UnitPriceCents: unitPrice,
		TotalCents:     totalCents,
		CatalogVersion: catalogVersion,
		TimestampMs:    now.UnixMilli(),
	})
	if marshalErr != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("marshal gift broadcast: %v", marshalErr)
	}
	broadcastPayload := string(payloadBytes)

	var (
		result        DeductResult
		outboxEntryID string
		err           error
	)
	if outboxWallet, ok := uc.wallet.(OutboxWalletEngine); ok && uc.outbox != nil {
		result, outboxEntryID, err = outboxWallet.DeductGiftWithOutbox(ctx, event, broadcastPayload)
	} else {
		result, err = uc.wallet.DeductGift(ctx, senderUID, idempotencyKey, totalCents, ledgerID)
	}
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
			TotalCents:            totalCents,
		}, nil
	case DeductStatusSuccess:
		// Continue to the side-effect pipeline below.
	default:
		return nil, commonv1.ErrorErrorReasonUnspecified("unknown wallet deduction status: %d", result.Status)
	}

	// Ensure event reflects the authoritative ledger ID returned by the wallet.
	event.LedgerID = result.LedgerID

	// Detach from caller cancellation so a disconnected RPC cannot drop the
	// ledger event or reliable gift broadcast after money has been deducted.
	sideCtx, cancel := sideEffectContext(ctx)
	defer cancel()

	var sideErrs []error
	kafkaDelivered := false
	if uc.contributions != nil {
		if err := uc.contributions.RecordGift(sideCtx, event); err != nil {
			sideErrs = append(sideErrs, fmt.Errorf("record gift contribution: %w", err))
		}
	}
	if err := uc.kafka.ProduceGiftLedger(sideCtx, event); err != nil {
		sideErrs = append(sideErrs, fmt.Errorf("produce gift ledger: %w", err))
	} else {
		kafkaDelivered = true
	}
	if err := uc.publisher.Publish(sideCtx, centrifugo.GiftChannel(roomID), broadcastPayload); err != nil {
		sideErrs = append(sideErrs, fmt.Errorf("broadcast gift: %w", err))
	}

	// When an atomic outbox entry was persisted alongside the deduction:
	// - Ack it immediately once Kafka + broadcast succeeded on the fast path;
	// - Otherwise keep it pending so GiftOutboxRelay delivers it reliably once
	//   Kafka/Centrifugo recovers, instead of failing and letting retries mask loss.
	if outboxEntryID != "" && uc.outbox != nil {
		if kafkaDelivered && len(sideErrs) == 0 {
			_ = uc.outbox.Ack(sideCtx, outboxEntryID)
		}
		return &interactv1.SendGiftResponse{
			LedgerId:              result.LedgerID,
			RemainingBalanceCents: result.BalanceCents,
			Deduplicated:          false,
			TotalCents:            totalCents,
		}, nil
	}

	if len(sideErrs) > 0 {
		return nil, commonv1.ErrorErrorReasonOverloaded("gift side effects failed: %v", errors.Join(sideErrs...))
	}

	return &interactv1.SendGiftResponse{
		LedgerId:              result.LedgerID,
		RemainingBalanceCents: result.BalanceCents,
		Deduplicated:          false,
		TotalCents:            totalCents,
	}, nil
}

// GetWalletBalance returns the caller's real wallet balance in cents.
func (uc *InteractUsecase) GetWalletBalance(ctx context.Context, req *interactv1.GetWalletBalanceRequest) (*interactv1.GetWalletBalanceResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	userUID := strings.TrimSpace(req.GetUserUid())
	if userUID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("user_uid is required")
	}
	balance, err := uc.wallet.GetBalance(ctx, userUID)
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("get wallet balance: %v", err)
	}
	return &interactv1.GetWalletBalanceResponse{BalanceCents: balance}, nil
}

// RechargeWallet credits the caller's wallet with idempotency protection.
func (uc *InteractUsecase) RechargeWallet(ctx context.Context, req *interactv1.RechargeWalletRequest) (*interactv1.RechargeWalletResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	userUID := strings.TrimSpace(req.GetUserUid())
	idempotencyKey := strings.TrimSpace(req.GetIdempotencyKey())
	amountCents := req.GetAmountCents()
	if userUID == "" || idempotencyKey == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("user_uid and idempotency_key are required")
	}
	if amountCents < MinWalletAmountCents || amountCents > MaxWalletAmountCents {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("amount_cents out of range [%d,%d]", MinWalletAmountCents, MaxWalletAmountCents)
	}
	balance, deduplicated, err := uc.wallet.Recharge(ctx, userUID, amountCents, idempotencyKey)
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("recharge wallet: %v", err)
	}
	return &interactv1.RechargeWalletResponse{
		BalanceCents: balance,
		Deduplicated: deduplicated,
	}, nil
}

// GetRoomContributions returns the room's gift contribution ranking.
func (uc *InteractUsecase) GetRoomContributions(ctx context.Context, req *interactv1.GetRoomContributionsRequest) (*interactv1.GetRoomContributionsResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	if roomID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = DefaultContributionLimit
	}
	if limit > MaxContributionLimit {
		limit = MaxContributionLimit
	}
	store := uc.contributions
	if store == nil {
		return &interactv1.GetRoomContributionsResponse{Entries: []*interactv1.RoomContribution{}}, nil
	}
	items, err := store.ListTopContributions(ctx, roomID, limit)
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("list room contributions: %v", err)
	}
	entries := make([]*interactv1.RoomContribution, 0, len(items))
	for _, item := range items {
		entries = append(entries, &interactv1.RoomContribution{
			UserUid:    item.UserUID,
			TotalCents: item.TotalCents,
		})
	}
	return &interactv1.GetRoomContributionsResponse{Entries: entries}, nil
}
