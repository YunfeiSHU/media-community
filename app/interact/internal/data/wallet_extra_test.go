package data

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-project/media-project/app/interact/internal/biz"
)

func TestMemoryWalletEngine_GetBalanceAndRecharge(t *testing.T) {
	engine := NewMemoryWalletEngineWithBalances(map[string]int64{"u1": 500})
	ctx := context.Background()
	balance, err := engine.GetBalance(ctx, "u1")
	if err != nil || balance != 500 {
		t.Fatalf("GetBalance = %d err=%v, want 500", balance, err)
	}
	if _, err := engine.GetBalance(ctx, "  "); err == nil {
		t.Fatalf("expected error for empty uid")
	}

	balance, dedup, err := engine.Recharge(ctx, "u1", 1000, "recharge-1")
	if err != nil || dedup || balance != 1500 {
		t.Fatalf("Recharge = balance %d dedup %v err=%v, want 1500 false", balance, dedup, err)
	}
	balance, dedup, err = engine.Recharge(ctx, "u1", 1000, "recharge-1")
	if err != nil || !dedup || balance != 1500 {
		t.Fatalf("Recharge replay = balance %d dedup %v err=%v, want 1500 true", balance, dedup, err)
	}
	if _, _, err := engine.Recharge(ctx, "u1", 0, "bad"); err == nil {
		t.Fatalf("expected error for non-positive recharge amount")
	}
	if _, _, err := engine.Recharge(ctx, "u1", biz.MaxWalletAmountCents+1, "bad-max"); err == nil {
		t.Fatalf("expected error for over-max recharge amount")
	}
	if _, _, err := engine.Recharge(ctx, "u1", 100, ""); err == nil {
		t.Fatalf("expected error for missing idempotency key")
	}
}

func TestMemoryContributionStore_IdempotentOrderingAndLimit(t *testing.T) {
	store := NewMemoryContributionStore()
	ctx := context.Background()
	events := []biz.GiftLedgerEvent{
		{LedgerID: "l1", IdempotencyKey: "k1", RoomID: "r1", SenderUID: "u-b", TotalCents: 200},
		{LedgerID: "l2", IdempotencyKey: "k2", RoomID: "r1", SenderUID: "u-a", TotalCents: 200},
		{LedgerID: "l3", IdempotencyKey: "k3", RoomID: "r1", SenderUID: "u-c", TotalCents: 500},
	}
	for _, event := range events {
		if err := store.RecordGift(ctx, event); err != nil {
			t.Fatalf("RecordGift failed: %v", err)
		}
	}
	// Duplicate idempotency key must be ignored.
	if err := store.RecordGift(ctx, events[0]); err != nil {
		t.Fatalf("duplicate RecordGift failed: %v", err)
	}
	entries, err := store.ListTopContributions(ctx, "r1", 10)
	if err != nil {
		t.Fatalf("ListTopContributions failed: %v", err)
	}
	want := []biz.RoomContribution{
		{UserUID: "u-c", TotalCents: 500},
		{UserUID: "u-a", TotalCents: 200},
		{UserUID: "u-b", TotalCents: 200},
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %+v, want %+v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Fatalf("entry[%d] = %+v, want %+v", i, entries[i], want[i])
		}
	}
	limited, err := store.ListTopContributions(ctx, "r1", 2)
	if err != nil || len(limited) != 2 || limited[0].UserUID != "u-c" {
		t.Fatalf("limited entries = %+v err=%v", limited, err)
	}
	if err := store.RecordGift(ctx, biz.GiftLedgerEvent{}); err == nil {
		t.Fatalf("expected validation error for empty event")
	}
}

func TestPostgresWalletAndContributionStores_RequirePool(t *testing.T) {
	wallet := NewPostgresWalletEngineWithSeeds(nil, nil)
	if err := wallet.Initialize(context.Background()); err == nil {
		t.Fatalf("expected Initialize error without pool")
	}
	if _, err := wallet.GetBalance(context.Background(), "u1"); err == nil {
		t.Fatalf("expected GetBalance error without pool")
	}
	if _, _, err := wallet.Recharge(context.Background(), "u1", 100, "k1"); err == nil {
		t.Fatalf("expected Recharge error without pool")
	}
	if _, err := wallet.DeductGift(context.Background(), "u1", "k1", 100, "l1"); err == nil {
		t.Fatalf("expected DeductGift error without pool")
	}
	store := NewPostgresContributionStore(nil)
	if err := store.RecordGift(context.Background(), biz.GiftLedgerEvent{}); err == nil {
		t.Fatalf("expected RecordGift error without pool")
	}
	if _, err := store.ListTopContributions(context.Background(), "r1", 10); err == nil {
		t.Fatalf("expected ListTopContributions error without pool")
	}
}

func TestPostgresWalletAndContributionStores_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run PostgreSQL wallet/contribution integration test")
	}
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://app:app_dev_password@127.0.0.1:5432/video_platform?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pg pool: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("pg ping: %v", err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	uid := "it_pg_wallet_" + suffix
	otherUID := "it_pg_wallet_other_" + suffix
	roomID := "room_it_pg_" + suffix
	rechargeKey := "it_recharge_" + suffix
	giftKey1 := "it_gift_1_" + suffix
	giftKey2 := "it_gift_2_" + suffix
	ledgerID1 := "ledger_it_1_" + suffix
	ledgerID2 := "ledger_it_2_" + suffix
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM billing.gift_ledgers WHERE idempotency_key = ANY($1)`, []string{rechargeKey, giftKey1, giftKey2})
		_, _ = pool.Exec(context.Background(), `DELETE FROM billing.wallets WHERE user_uid = ANY($1)`, []string{uid, otherUID})
	}()

	engine := NewPostgresWalletEngineWithSeeds(pool, map[string]int64{uid: 0})
	if err := engine.Initialize(ctx); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if err := engine.Initialize(ctx); err != nil {
		t.Fatalf("second Initialize failed: %v", err)
	}
	balance, dedup, err := engine.Recharge(ctx, uid, 1000, rechargeKey)
	if err != nil || dedup || balance != 1000 {
		t.Fatalf("Recharge = %d %v %v, want 1000 false nil", balance, dedup, err)
	}
	balance, dedup, err = engine.Recharge(ctx, uid, 1000, rechargeKey)
	if err != nil || !dedup || balance != 1000 {
		t.Fatalf("Recharge replay = %d %v %v, want 1000 true nil", balance, dedup, err)
	}
	got, err := engine.GetBalance(ctx, uid)
	if err != nil || got != 1000 {
		t.Fatalf("GetBalance = %d err=%v, want 1000", got, err)
	}

	res, err := engine.DeductGift(ctx, uid, giftKey1, 300, ledgerID1)
	if err != nil || res.Status != biz.DeductStatusSuccess || res.BalanceCents != 700 {
		t.Fatalf("DeductGift = %+v err=%v", res, err)
	}
	dup, err := engine.DeductGift(ctx, uid, giftKey1, 300, ledgerID1)
	if err != nil || dup.Status != biz.DeductStatusDuplicate || dup.BalanceCents != 700 || dup.LedgerID != ledgerID1 {
		t.Fatalf("duplicate DeductGift = %+v err=%v", dup, err)
	}
	insufficient, err := engine.DeductGift(ctx, uid, giftKey2, 5000, ledgerID2)
	if err != nil || insufficient.Status != biz.DeductStatusInsufficient || insufficient.BalanceCents != 700 {
		t.Fatalf("insufficient DeductGift = %+v err=%v", insufficient, err)
	}

	store := NewPostgresContributionStore(pool)
	event1 := biz.GiftLedgerEvent{
		LedgerID: ledgerID1, IdempotencyKey: giftKey1, RoomID: roomID,
		SenderUID: uid, ReceiverUID: otherUID, GiftID: "heart",
		Quantity: 1, UnitPriceCents: 300, TotalCents: 300,
		CreatedAtUnixMs: time.Now().UnixMilli(),
	}
	if err := store.RecordGift(ctx, event1); err != nil {
		t.Fatalf("RecordGift failed: %v", err)
	}
	if err := store.RecordGift(ctx, event1); err != nil {
		t.Fatalf("duplicate RecordGift failed: %v", err)
	}
	event2 := biz.GiftLedgerEvent{
		LedgerID: "ledger_it_extra_" + suffix, IdempotencyKey: "it_extra_" + suffix, RoomID: roomID,
		SenderUID: otherUID, ReceiverUID: uid, GiftID: "mic",
		Quantity: 1, UnitPriceCents: 500, TotalCents: 500,
		CreatedAtUnixMs: time.Now().UnixMilli(),
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM billing.gift_ledgers WHERE idempotency_key = $1`, event2.IdempotencyKey)
	}()
	if err := store.RecordGift(ctx, event2); err != nil {
		t.Fatalf("RecordGift second failed: %v", err)
	}
	entries, err := store.ListTopContributions(ctx, roomID, 10)
	if err != nil {
		t.Fatalf("ListTopContributions failed: %v", err)
	}
	if len(entries) != 2 || entries[0].UserUID != otherUID || entries[0].TotalCents != 500 ||
		entries[1].UserUID != uid || entries[1].TotalCents != 300 {
		t.Fatalf("unexpected contributions: %+v", entries)
	}
}
