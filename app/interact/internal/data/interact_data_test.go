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
	"github.com/redis/go-redis/v9"
)

func TestParseSeedBalances(t *testing.T) {
	seeds := ParseSeedBalances(" guest:52000 , anchor:1000,bad,neg:-5,zero:0 ")
	if seeds["guest"] != 52000 || seeds["anchor"] != 1000 || seeds["zero"] != 0 {
		t.Fatalf("unexpected seeds: %+v", seeds)
	}
	if _, ok := seeds["bad"]; ok {
		t.Fatalf("malformed seed should be skipped")
	}
	if _, ok := seeds["neg"]; ok {
		t.Fatalf("negative seed should be skipped")
	}
}

func TestParseDeductLuaResult(t *testing.T) {
	success, err := ParseDeductLuaResult([]any{int64(1), int64(4900), "ledger_1"})
	if err != nil {
		t.Fatalf("parse success failed: %v", err)
	}
	if success.Status != biz.DeductStatusSuccess || success.BalanceCents != 4900 || success.LedgerID != "ledger_1" {
		t.Fatalf("unexpected success: %+v", success)
	}
	dup, err := ParseDeductLuaResult([]any{int64(0), int64(4900), "ledger_existing"})
	if err != nil || dup.Status != biz.DeductStatusDuplicate || dup.LedgerID != "ledger_existing" {
		t.Fatalf("unexpected duplicate: %+v err=%v", dup, err)
	}
	insufficient, err := ParseDeductLuaResult([]any{int64(-1), int64(10), ""})
	if err != nil || insufficient.Status != biz.DeductStatusInsufficient || insufficient.BalanceCents != 10 {
		t.Fatalf("unexpected insufficient: %+v err=%v", insufficient, err)
	}
	if _, err := ParseDeductLuaResult("bad"); err == nil {
		t.Fatalf("expected error for malformed lua result")
	}
}

func TestValidateAndDecodeGiftLedgerEvent(t *testing.T) {
	valid := biz.GiftLedgerEvent{
		LedgerID: "ledger_1", IdempotencyKey: "idem_1", RoomID: "room_1",
		SenderUID: "u1", ReceiverUID: "u2", GiftID: "gift_1", Quantity: 1,
		UnitPriceCents: 100, TotalCents: 100, CreatedAtUnixMs: time.Now().UnixMilli(),
	}
	if err := ValidateGiftLedgerEvent(valid); err != nil {
		t.Fatalf("valid event rejected: %v", err)
	}
	if err := ValidateGiftLedgerEvent(biz.GiftLedgerEvent{}); err == nil {
		t.Fatalf("empty event should be rejected")
	}
	if err := ValidateGiftLedgerEvent(biz.GiftLedgerEvent{
		LedgerID: "l", IdempotencyKey: "i", SenderUID: "s", ReceiverUID: "r", Quantity: 1, TotalCents: -1,
	}); err == nil {
		t.Fatalf("negative total should be rejected")
	}
	decoded, err := DecodeGiftLedgerEvent([]byte(`{
		"ledger_id":"ledger_1","idempotency_key":"idem_1","room_id":"room_1",
		"sender_uid":"u1","receiver_uid":"u2","gift_id":"gift_1",
		"quantity":2,"total_cents":200
	}`))
	if err != nil {
		t.Fatalf("decode valid failed: %v", err)
	}
	if decoded.LedgerID != "ledger_1" || decoded.Quantity != 2 || decoded.TotalCents != 200 {
		t.Fatalf("unexpected decoded event: %+v", decoded)
	}
	if _, err := DecodeGiftLedgerEvent([]byte(`{"ledger_id":"only"}`)); err == nil {
		t.Fatalf("incomplete event should be rejected")
	}
}

func TestRealKafkaProducer_RequiresBrokers(t *testing.T) {
	p := NewRealKafkaProducerWithBrokers(nil)
	err := p.ProduceGiftLedger(context.Background(), biz.GiftLedgerEvent{
		LedgerID: "l", IdempotencyKey: "i", SenderUID: "s", ReceiverUID: "r", Quantity: 1, TotalCents: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "KAFKA_BROKERS") {
		t.Fatalf("expected KAFKA_BROKERS error, got %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}

func TestPostgresModerationEventSink_RequiresPool(t *testing.T) {
	sink := NewPostgresModerationEventSink(nil)
	if err := sink.RecordModerationEvent(context.Background(), biz.ModerationEvent{}); err == nil {
		t.Fatalf("expected error without postgres pool")
	}
}

func TestRedisWalletEngine_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run Redis/PostgreSQL integration test")
	}
	redisAddr := strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	if redisAddr == "" {
		redisAddr = "127.0.0.1:6379"
	}
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://app:app_dev_password@127.0.0.1:5432/video_platform?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	opts, err := parseInteractRedisOptions(redisAddr)
	if err != nil {
		t.Fatalf("parse redis addr: %v", err)
	}
	rdb := redis.NewClient(opts)
	defer func() { _ = rdb.Close() }()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("redis ping: %v", err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pg pool: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("pg ping: %v", err)
	}

	uid := "it_sender_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	receiver := uid + "_recv"
	ledgerID := "ledger_" + uid
	idem := "idem_" + uid
	defer func() {
		_, _ = rdb.Del(context.Background(), WalletKeyPrefix+uid, GiftIdemKeyPrefix+idem).Result()
		_, _ = pool.Exec(context.Background(), `DELETE FROM billing.gift_ledgers WHERE idempotency_key = $1`, idem)
		_, _ = pool.Exec(context.Background(), `DELETE FROM billing.wallets WHERE user_uid = $1 OR user_uid = $2`, uid, receiver)
	}()

	engine := NewRedisWalletEngineWithClient(rdb, pool, map[string]int64{uid: 1000})
	if err := engine.Initialize(ctx); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	balance, err := engine.Balance(ctx, uid)
	if err != nil || balance != 1000 {
		t.Fatalf("balance = %d err=%v, want 1000", balance, err)
	}
	var pgBalance int64
	if err := pool.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1`, uid).Scan(&pgBalance); err != nil {
		t.Fatalf("query seeded pg wallet: %v", err)
	}
	if pgBalance != 1000 {
		t.Fatalf("pg seeded balance = %d, want 1000", pgBalance)
	}

	res, err := engine.DeductGift(ctx, uid, idem, 100, ledgerID)
	if err != nil {
		t.Fatalf("DeductGift success failed: %v", err)
	}
	if res.Status != biz.DeductStatusSuccess || res.BalanceCents != 900 || res.LedgerID != ledgerID {
		t.Fatalf("unexpected deduction: %+v", res)
	}
	dup, err := engine.DeductGift(ctx, uid, idem, 100, ledgerID+"_other")
	if err != nil {
		t.Fatalf("DeductGift duplicate failed: %v", err)
	}
	if dup.Status != biz.DeductStatusDuplicate || dup.BalanceCents != 900 || dup.LedgerID != ledgerID {
		t.Fatalf("unexpected duplicate deduction: %+v", dup)
	}
	insufficient, err := engine.DeductGift(ctx, uid, idem+"_big", 5000, ledgerID+"_big")
	if err != nil {
		t.Fatalf("DeductGift insufficient failed: %v", err)
	}
	if insufficient.Status != biz.DeductStatusInsufficient || insufficient.BalanceCents != 900 {
		t.Fatalf("unexpected insufficient deduction: %+v", insufficient)
	}

	event := biz.GiftLedgerEvent{
		LedgerID: ledgerID, IdempotencyKey: idem, RoomID: "room_it",
		SenderUID: uid, ReceiverUID: receiver, GiftID: "gift_1",
		Quantity: 1, UnitPriceCents: 100, TotalCents: 100,
		CreatedAtUnixMs: time.Now().UnixMilli(),
	}
	if err := ProcessGiftLedgerEvent(ctx, pool, event); err != nil {
		t.Fatalf("ProcessGiftLedgerEvent failed: %v", err)
	}
	if err := ProcessGiftLedgerEvent(ctx, pool, event); err != nil {
		t.Fatalf("ProcessGiftLedgerEvent duplicate failed: %v", err)
	}
	var senderAfter, receiverAfter int64
	if err := pool.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1`, uid).Scan(&senderAfter); err != nil {
		t.Fatalf("query sender wallet: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1`, receiver).Scan(&receiverAfter); err != nil {
		t.Fatalf("query receiver wallet: %v", err)
	}
	if senderAfter != 900 || receiverAfter != 100 {
		t.Fatalf("wallet sync sender=%d receiver=%d, want 900/100", senderAfter, receiverAfter)
	}
	sink := NewPostgresModerationEventSink(pool)
	targetID := "it_target_" + uid
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM interact.moderation_events WHERE target_id = $1`, targetID)
	}()
	if err := sink.RecordModerationEvent(ctx, biz.ModerationEvent{
		TargetType: biz.ModerationTargetDanmaku,
		TargetID:   targetID,
		UserUID:    uid,
		Action:     biz.ModerationActionBlocked,
		Reason:     "integration",
	}); err != nil {
		t.Fatalf("RecordModerationEvent failed: %v", err)
	}
	var moderationCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM interact.moderation_events WHERE target_id = $1`, targetID).Scan(&moderationCount); err != nil {
		t.Fatalf("query moderation event: %v", err)
	}
	if moderationCount != 1 {
		t.Fatalf("moderation event count = %d, want 1", moderationCount)
	}
}

func TestRealKafkaProducerAndGiftLedgerConsumer_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run Kafka integration test")
	}
	brokers := ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS"))
	if len(brokers) == 0 {
		brokers = []string{"127.0.0.1:9092"}
	}
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://app:app_dev_password@127.0.0.1:5432/video_platform?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pg pool: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("pg ping: %v", err)
	}
	uid := "it_kafka_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	event := biz.GiftLedgerEvent{
		LedgerID: "ledger_" + uid, IdempotencyKey: "idem_" + uid, RoomID: "room_it",
		SenderUID: uid, ReceiverUID: uid + "_recv", GiftID: "gift_it",
		Quantity: 1, UnitPriceCents: 50, TotalCents: 50, CreatedAtUnixMs: time.Now().UnixMilli(),
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM billing.gift_ledgers WHERE idempotency_key = $1`, event.IdempotencyKey)
		_, _ = pool.Exec(context.Background(), `DELETE FROM billing.wallets WHERE user_uid = $1 OR user_uid = $2`, uid, uid+"_recv")
	}()
	producer := NewRealKafkaProducerWithBrokers(brokers)
	defer func() { _ = producer.Close() }()
	if err := producer.ProduceGiftLedger(ctx, event); err != nil {
		t.Fatalf("ProduceGiftLedger failed: %v", err)
	}

	group := "it-group-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	consumer := NewGiftLedgerConsumer(pool, brokers, group)
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	go func() { _ = consumer.Start(runCtx) }()
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = consumer.Stop(stopCtx)
	}()

	deadline := time.Now().Add(15 * time.Second)
	for {
		var count int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM billing.gift_ledgers WHERE idempotency_key = $1`, event.IdempotencyKey).Scan(&count)
		if err == nil && count == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for kafka consumer to persist ledger (err=%v count=%d)", err, count)
		}
		time.Sleep(150 * time.Millisecond)
	}
}
