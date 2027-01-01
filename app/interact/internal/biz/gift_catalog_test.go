package biz_test

import (
	"context"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

func TestSendGift_ServerAuthoritativeCatalogRejectsTampering(t *testing.T) {
	hotCfg := config.NewHotConfigStore()
	env := newTestEnv(t, hotCfg)
	ctx := context.Background()

	const senderUID = "sender-bug004"
	env.wallet.SetBalance(senderUID, 100000)

	// AC-1: Client tampering unit_price_cents=1 for a 18800-cent rocket is rejected.
	if _, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-bug004",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-1",
		GiftId:         "rocket",
		Quantity:       1,
		UnitPriceCents: 1, //nolint:staticcheck // intentional tamper test (BUG-004)
		IdempotencyKey: "idem-tamper-1",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("tampered price error = %v, want INVALID_ARGUMENT", err)
	}
	if got := env.wallet.Balance(senderUID); got != 100000 {
		t.Fatalf("balance changed on tampered gift: %d, want 100000", got)
	}
	if env.kafka.Count() != 0 || len(env.pub.MessagesByChannel(centrifugo.GiftChannel("room-bug004"))) != 0 {
		t.Fatalf("tampered gift emitted unexpected side effects")
	}

	// Unknown gift_id is rejected even with positive client price.
	if _, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-bug004",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-1",
		GiftId:         "unknown-sku",
		Quantity:       1,
		UnitPriceCents: 100, //nolint:staticcheck // intentional legacy field test (BUG-004)
		IdempotencyKey: "idem-unknown-1",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("unknown gift error = %v, want INVALID_ARGUMENT", err)
	}

	// AC-2: Omitting unit_price_cents charges authoritative server catalog price (18800 * 2 = 37600).
	first, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-bug004",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-1",
		GiftId:         "rocket",
		Quantity:       2,
		IdempotencyKey: "idem-server-price-1",
	})
	if err != nil {
		t.Fatalf("SendGift without unit_price_cents failed: %v", err)
	}
	if first.GetRemainingBalanceCents() != 62400 {
		t.Fatalf("remaining balance = %d, want 62400", first.GetRemainingBalanceCents())
	}
	events := env.kafka.Events()
	if len(events) != 1 || events[0].UnitPriceCents != 18800 || events[0].TotalCents != 37600 || events[0].CatalogVersion != 1 {
		t.Fatalf("unexpected ledger event: %+v", events)
	}

	// AC-3: Hot-updating catalog changes live price immediately without affecting idempotent replays.
	if err := hotCfg.UpdateJSON(biz.GiftCatalogConfigKey, map[string]any{
		"version": 2,
		"items": []map[string]any{
			{"id": "rocket", "name": "火箭", "price_cents": 20000, "enabled": true},
			{"id": "heart", "name": "心动", "price_cents": 100, "enabled": false},
		},
	}); err != nil {
		t.Fatalf("hot update gift catalog failed: %v", err)
	}

	// Disabled gift SKU is rejected.
	if _, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-bug004",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-1",
		GiftId:         "heart",
		Quantity:       1,
		IdempotencyKey: "idem-disabled-1",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("disabled gift error = %v, want INVALID_ARGUMENT", err)
	}

	// Stale client price (old 18800) is rejected after price changed to 20000.
	if _, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-bug004",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-1",
		GiftId:         "rocket",
		Quantity:       1,
		UnitPriceCents: 18800, //nolint:staticcheck // intentional stale client-price test (BUG-004)
		IdempotencyKey: "idem-stale-price",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("stale client price error = %v, want INVALID_ARGUMENT", err)
	}

	// Replay with original idempotency key still returns original ledger without re-charging.
	replay, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-bug004",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-1",
		GiftId:         "rocket",
		Quantity:       2,
		IdempotencyKey: "idem-server-price-1",
	})
	if err != nil {
		t.Fatalf("idempotent replay after price change failed: %v", err)
	}
	if !replay.GetDeduplicated() || replay.GetLedgerId() != first.GetLedgerId() || replay.GetRemainingBalanceCents() != 62400 {
		t.Fatalf("unexpected replay after price change: %+v", replay)
	}

	// New gift uses updated server price (20000) and catalog version 2.
	second, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-bug004",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-1",
		GiftId:         "rocket",
		Quantity:       1,
		IdempotencyKey: "idem-new-price-2",
	})
	if err != nil {
		t.Fatalf("SendGift after hot price update failed: %v", err)
	}
	if second.GetRemainingBalanceCents() != 42400 {
		t.Fatalf("remaining balance = %d, want 42400", second.GetRemainingBalanceCents())
	}
	events = env.kafka.Events()
	if len(events) != 2 || events[1].UnitPriceCents != 20000 || events[1].TotalCents != 20000 || events[1].CatalogVersion != 2 {
		t.Fatalf("unexpected second ledger event: %+v", events[1])
	}

	// Invalid hot update is rejected and rolls back cleanly.
	if err := hotCfg.UpdateJSON(biz.GiftCatalogConfigKey, map[string]any{
		"version": 1,
		"prices":  map[string]int64{"rocket": 500},
	}); err == nil {
		t.Fatalf("expected regressed catalog version to be rejected")
	}
	if got := env.uc.GiftCatalog(); got.Version != 2 || got.Items["rocket"].PriceCents != 20000 {
		t.Fatalf("rejected update mutated catalog: %+v", got)
	}
}
