package biz_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/app/interact/internal/data"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

const testTokenSecret = "interact-test-secret"

type testEnv struct {
	uc     *biz.InteractUsecase
	agg    *biz.LikeAggregator
	pub    *centrifugo.MemoryPublisher
	wallet *data.MemoryWalletEngine
	kafka  *data.MemoryKafkaProducer
}

func newTestEnv(t *testing.T, hotCfg *config.HotConfigStore) *testEnv {
	t.Helper()
	pub := centrifugo.NewMemoryPublisher()
	wallet := data.NewMemoryWalletEngine()
	kafka := data.NewMemoryKafkaProducer()
	agg := biz.NewLikeAggregator(pub)
	uc, err := biz.NewInteractUsecase(wallet, kafka, pub, agg, hotCfg, biz.InteractConfig{
		WSURL:       "wss://ws.example/connection/websocket",
		TokenSecret: testTokenSecret,
		TokenTTL:    time.Minute,
	})
	if err != nil {
		t.Fatalf("NewInteractUsecase failed: %v", err)
	}
	return &testEnv{uc: uc, agg: agg, pub: pub, wallet: wallet, kafka: kafka}
}

func TestSendGift_Concurrent100ZeroOverdraft(t *testing.T) {
	env := newTestEnv(t, nil)
	const (
		balance      = int64(5000)
		giftPrice    = int64(100)
		goroutines   = 100
		expectedWins = 50
		roomID       = "room-gift-concurrent"
		senderUID    = "sender-1"
		receiverUID  = "anchor-1"
		giftID       = "heart"
	)
	env.wallet.SetBalance(senderUID, balance)

	start := make(chan struct{})
	resps := make([]*interactv1.SendGiftResponse, goroutines)
	errs := make([]error, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			resps[idx], errs[idx] = env.uc.SendGift(context.Background(), &interactv1.SendGiftRequest{
				RoomId:         roomID,
				SenderUid:      senderUID,
				ReceiverUid:    receiverUID,
				GiftId:         giftID,
				Quantity:       1,
				UnitPriceCents: giftPrice,
				IdempotencyKey: fmt.Sprintf("idem-concurrent-%d", idx),
			})
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	insufficient := 0
	ledgerIDs := make(map[string]struct{}, expectedWins)
	for i := 0; i < goroutines; i++ {
		if errs[i] != nil {
			if !commonv1.IsErrorReasonInsufficientBalance(errs[i]) {
				t.Fatalf("goroutine %d unexpected error: %v", i, errs[i])
			}
			if code := kerrors.FromError(errs[i]).Code; code != 402 {
				t.Fatalf("goroutine %d insufficient balance code = %d, want 402", i, code)
			}
			insufficient++
			continue
		}
		resp := resps[i]
		if resp == nil {
			t.Fatalf("goroutine %d returned nil response", i)
		}
		if resp.GetDeduplicated() {
			t.Fatalf("goroutine %d unexpectedly deduplicated with distinct idempotency key", i)
		}
		if resp.GetLedgerId() == "" {
			t.Fatalf("goroutine %d missing ledger id", i)
		}
		if resp.GetRemainingBalanceCents() < 0 || resp.GetRemainingBalanceCents() > balance-giftPrice {
			t.Fatalf("goroutine %d invalid remaining balance %d", i, resp.GetRemainingBalanceCents())
		}
		if _, dup := ledgerIDs[resp.GetLedgerId()]; dup {
			t.Fatalf("goroutine %d duplicate ledger id %s", i, resp.GetLedgerId())
		}
		ledgerIDs[resp.GetLedgerId()] = struct{}{}
		successes++
	}

	if successes != expectedWins || insufficient != goroutines-expectedWins {
		t.Fatalf("successes=%d insufficient=%d, want %d/%d", successes, insufficient, expectedWins, goroutines-expectedWins)
	}
	if got := env.wallet.Balance(senderUID); got != 0 {
		t.Fatalf("final balance = %d, want 0 (no overdraft)", got)
	}
	if got := env.kafka.Count(); got != expectedWins {
		t.Fatalf("kafka ledger events = %d, want %d", got, expectedWins)
	}
	events := env.kafka.Events()
	var eventTotal int64
	for _, ev := range events {
		if ev.TotalCents != giftPrice {
			t.Fatalf("event total = %d, want %d", ev.TotalCents, giftPrice)
		}
		if ev.SenderUID != senderUID || ev.ReceiverUID != receiverUID || ev.GiftID != giftID || ev.RoomID != roomID {
			t.Fatalf("unexpected ledger event: %+v", ev)
		}
		eventTotal += ev.TotalCents
	}
	if eventTotal != balance {
		t.Fatalf("sum of ledger events = %d, want %d", eventTotal, balance)
	}
	giftMsgs := env.pub.MessagesByChannel(centrifugo.GiftChannel(roomID))
	if len(giftMsgs) != expectedWins {
		t.Fatalf("gift broadcasts = %d, want %d", len(giftMsgs), expectedWins)
	}
}

func TestSendGift_IdempotentReplayConcurrent100(t *testing.T) {
	env := newTestEnv(t, nil)
	const (
		senderUID      = "sender-idem"
		idempotencyKey = "idem-same-key"
		giftPrice      = int64(100)
		goroutines     = 100
	)
	env.wallet.SetBalance(senderUID, 10000)

	start := make(chan struct{})
	resps := make([]*interactv1.SendGiftResponse, goroutines)
	errs := make([]error, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			resps[idx], errs[idx] = env.uc.SendGift(context.Background(), &interactv1.SendGiftRequest{
				RoomId:         "room-idem",
				SenderUid:      senderUID,
				ReceiverUid:    "anchor-idem",
				GiftId:         "heart",
				Quantity:       1,
				UnitPriceCents: giftPrice,
				IdempotencyKey: idempotencyKey,
			})
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	deduplicated := 0
	firstLedgerID := ""
	for i := 0; i < goroutines; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d unexpected error: %v", i, errs[i])
		}
		resp := resps[i]
		if resp.GetLedgerId() == "" {
			t.Fatalf("goroutine %d missing ledger id", i)
		}
		if firstLedgerID == "" {
			firstLedgerID = resp.GetLedgerId()
		} else if resp.GetLedgerId() != firstLedgerID {
			t.Fatalf("goroutine %d ledger id = %q, want %q", i, resp.GetLedgerId(), firstLedgerID)
		}
		if resp.GetRemainingBalanceCents() != 9900 {
			t.Fatalf("goroutine %d remaining balance = %d, want 9900", i, resp.GetRemainingBalanceCents())
		}
		if resp.GetDeduplicated() {
			deduplicated++
		} else {
			successes++
		}
	}
	if successes != 1 || deduplicated != goroutines-1 {
		t.Fatalf("successes=%d deduplicated=%d, want 1/%d", successes, deduplicated, goroutines-1)
	}
	if got := env.wallet.Balance(senderUID); got != 9900 {
		t.Fatalf("balance = %d, want 9900 (deducted exactly once)", got)
	}
	if got := env.kafka.Count(); got != 1 {
		t.Fatalf("kafka ledger events = %d, want 1", got)
	}
	if got := len(env.pub.MessagesByChannel(centrifugo.GiftChannel("room-idem"))); got != 1 {
		t.Fatalf("gift broadcasts = %d, want 1", got)
	}
}

func TestSendGift_IdempotencyReplayAndInsufficientBalance402(t *testing.T) {
	env := newTestEnv(t, nil)
	const senderUID = "sender-seq"
	env.wallet.SetBalance(senderUID, 500)
	ctx := context.Background()
	req := &interactv1.SendGiftRequest{
		RoomId:         "room-seq",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-seq",
		GiftId:         "heart",
		Quantity:       2,
		IdempotencyKey: "idem-seq-1",
	}

	first, err := env.uc.SendGift(ctx, req)
	if err != nil {
		t.Fatalf("first SendGift failed: %v", err)
	}
	if first.GetDeduplicated() || first.GetRemainingBalanceCents() != 300 || first.GetLedgerId() == "" {
		t.Fatalf("unexpected first response: %+v", first)
	}
	if env.kafka.Count() != 1 || len(env.pub.MessagesByChannel(centrifugo.GiftChannel("room-seq"))) != 1 {
		t.Fatalf("expected one ledger event and one broadcast after first gift")
	}
	event := env.kafka.Events()[0]
	if event.LedgerID != first.GetLedgerId() || event.TotalCents != 200 || event.UnitPriceCents != 100 || event.Quantity != 2 || event.CatalogVersion != 1 {
		t.Fatalf("unexpected ledger event: %+v", event)
	}
	giftMsgs := env.pub.MessagesByChannel(centrifugo.GiftChannel("room-seq"))
	var broadcast map[string]any
	if err := json.Unmarshal([]byte(giftMsgs[0].Payload), &broadcast); err != nil {
		t.Fatalf("unmarshal gift broadcast: %v", err)
	}
	if broadcast["ledger_id"] != first.GetLedgerId() || broadcast["total_cents"] != float64(200) || broadcast["unit_price_cents"] != float64(100) || broadcast["type"] != "gift" {
		t.Fatalf("unexpected gift broadcast payload: %+v", broadcast)
	}

	// Exact same idempotency key replays without deducting again or emitting side effects.
	replay, err := env.uc.SendGift(ctx, req)
	if err != nil {
		t.Fatalf("replay SendGift failed: %v", err)
	}
	if !replay.GetDeduplicated() {
		t.Fatalf("expected replay to be deduplicated")
	}
	if replay.GetLedgerId() != first.GetLedgerId() || replay.GetRemainingBalanceCents() != 300 {
		t.Fatalf("unexpected replay response: %+v", replay)
	}
	if env.wallet.Balance(senderUID) != 300 {
		t.Fatalf("balance after replay = %d, want 300", env.wallet.Balance(senderUID))
	}
	if env.kafka.Count() != 1 || len(env.pub.MessagesByChannel(centrifugo.GiftChannel("room-seq"))) != 1 {
		t.Fatalf("replay must not emit duplicate ledger events or broadcasts")
	}

	// A new key costing more than remaining balance returns 402 insufficient balance.
	_, err = env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-seq",
		SenderUid:      senderUID,
		ReceiverUid:    "anchor-seq",
		GiftId:         "mic",
		Quantity:       1,
		IdempotencyKey: "idem-seq-2",
	})
	if err == nil {
		t.Fatalf("expected insufficient balance error")
	}
	if !commonv1.IsErrorReasonInsufficientBalance(err) {
		t.Fatalf("expected insufficient balance reason, got %v", err)
	}
	if code := kerrors.FromError(err).Code; code != 402 {
		t.Fatalf("error code = %d, want 402", code)
	}
	if env.wallet.Balance(senderUID) != 300 {
		t.Fatalf("balance changed on insufficient gift: %d", env.wallet.Balance(senderUID))
	}
	if env.kafka.Count() != 1 || len(env.pub.MessagesByChannel(centrifugo.GiftChannel("room-seq"))) != 1 {
		t.Fatalf("failed gift must not emit ledger events or broadcasts")
	}
}

func TestLikeAggregator_300msWindowBatchBroadcast(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	start := time.Now()

	for i := 0; i < 3; i++ {
		resp, err := env.uc.SendLike(ctx, &interactv1.SendLikeRequest{
			RoomId:  "room-like-1",
			UserUid: "viewer-1",
			Count:   int32(i + 1),
		})
		if err != nil {
			t.Fatalf("SendLike failed: %v", err)
		}
		want := int64((i + 1) * (i + 2) / 2)
		if resp.GetAggregatedWindowCount() != want {
			t.Fatalf("aggregated window count = %d, want %d", resp.GetAggregatedWindowCount(), want)
		}
	}
	if _, err := env.uc.SendLike(ctx, &interactv1.SendLikeRequest{
		RoomId:  "room-like-2",
		UserUid: "viewer-2",
		Count:   5,
	}); err != nil {
		t.Fatalf("SendLike room2 failed: %v", err)
	}

	// Within the 300ms window likes must not be published individually.
	if got := len(env.pub.MessagesByChannel(centrifugo.ChatChannel("room-like-1"))); got != 0 {
		t.Fatalf("likes were broadcast before window elapsed: %d messages", got)
	}

	deadline := time.Now().Add(3 * time.Second)
	var room1Msgs, room2Msgs []centrifugo.PublishedMessage
	for time.Now().Before(deadline) {
		room1Msgs = env.pub.MessagesByChannel(centrifugo.ChatChannel("room-like-1"))
		room2Msgs = env.pub.MessagesByChannel(centrifugo.ChatChannel("room-like-2"))
		if len(room1Msgs) > 0 && len(room2Msgs) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if elapsed := time.Since(start); elapsed < biz.DefaultLikeWindow {
		t.Fatalf("like batch flushed after %s, before %s window", elapsed, biz.DefaultLikeWindow)
	}
	if len(room1Msgs) != 1 {
		t.Fatalf("room1 like batches = %d, want 1 aggregated batch", len(room1Msgs))
	}
	if len(room2Msgs) != 1 {
		t.Fatalf("room2 like batches = %d, want 1 aggregated batch", len(room2Msgs))
	}

	var batch1 struct {
		Type     string `json:"type"`
		RoomID   string `json:"room_id"`
		Count    int64  `json:"count"`
		WindowMs int64  `json:"window_ms"`
	}
	if err := json.Unmarshal([]byte(room1Msgs[0].Payload), &batch1); err != nil {
		t.Fatalf("unmarshal like batch: %v", err)
	}
	if batch1.Type != "like_batch" || batch1.RoomID != "room-like-1" || batch1.Count != 6 || batch1.WindowMs != 300 {
		t.Fatalf("unexpected like batch payload: %+v", batch1)
	}
	var batch2 struct {
		Count int64 `json:"count"`
	}
	if err := json.Unmarshal([]byte(room2Msgs[0].Payload), &batch2); err != nil {
		t.Fatalf("unmarshal room2 like batch: %v", err)
	}
	if batch2.Count != 5 {
		t.Fatalf("room2 like count = %d, want 5", batch2.Count)
	}
}

func TestLikeAggregator_GracefulStopFlushesResidualLikes(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()

	startDone := make(chan error, 1)
	go func() {
		startDone <- env.agg.Start(ctx)
	}()
	// Give Start goroutine a chance to enter its wait loop.
	time.Sleep(10 * time.Millisecond)

	if got := env.agg.AddLike("room-flush-1", 4); got != 4 {
		t.Fatalf("pending likes = %d, want 4", got)
	}
	if got := env.agg.AddLike("room-flush-1", 6); got != 10 {
		t.Fatalf("pending likes = %d, want 10", got)
	}
	if got := env.agg.AddLike("room-flush-2", 3); got != 3 {
		t.Fatalf("pending likes room2 = %d, want 3", got)
	}
	if got := len(env.pub.Messages()); got != 0 {
		t.Fatalf("expected no published likes before Stop, got %d", got)
	}

	if err := env.agg.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("Start did not return after Stop")
	}

	room1Msgs := env.pub.MessagesByChannel(centrifugo.ChatChannel("room-flush-1"))
	room2Msgs := env.pub.MessagesByChannel(centrifugo.ChatChannel("room-flush-2"))
	if len(room1Msgs) != 1 || len(room2Msgs) != 1 {
		t.Fatalf("expected 1 flushed batch per room, got room1=%d room2=%d", len(room1Msgs), len(room2Msgs))
	}
	var payload1 struct {
		Count int64 `json:"count"`
	}
	if err := json.Unmarshal([]byte(room1Msgs[0].Payload), &payload1); err != nil {
		t.Fatalf("unmarshal flushed payload: %v", err)
	}
	if payload1.Count != 10 {
		t.Fatalf("flushed room1 count = %d, want 10", payload1.Count)
	}

	// Stop is idempotent and no new likes/timers fire after shutdown.
	if err := env.agg.Stop(ctx); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
	if got := env.agg.AddLike("room-flush-1", 100); got != 0 {
		t.Fatalf("AddLike after Stop = %d, want 0", got)
	}
	time.Sleep(50 * time.Millisecond)
	if got := len(env.pub.Messages()); got != 2 {
		t.Fatalf("unexpected messages after Stop: %d, want 2", got)
	}
}

func TestDanmakuThrottleAndHotPolicy(t *testing.T) {
	hotCfg := config.NewHotConfigStore()
	env := newTestEnv(t, hotCfg)
	ctx := context.Background()

	if got := env.uc.Policy(); got.LikeWindow != 300*time.Millisecond || got.DanmakuMaxPerSec != 30 || got.DisableDanmaku {
		t.Fatalf("unexpected default policy: %+v", got)
	}

	// Default quota: 30 accepted per room per second, 31st throttled.
	for i := 0; i < 30; i++ {
		resp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
			RoomId:  "room-dm-1",
			UserUid: "viewer-1",
			Content: fmt.Sprintf("hello-%d", i),
			Color:   "#ffffff",
			Mode:    1,
		})
		if err != nil {
			t.Fatalf("danmaku %d failed: %v", i, err)
		}
		if !resp.GetAccepted() || resp.GetThrottled() || resp.GetMessageId() == "" {
			t.Fatalf("danmaku %d unexpected response: %+v", i, resp)
		}
	}
	throttled, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  "room-dm-1",
		UserUid: "viewer-1",
		Content: "over-limit",
	})
	if err != nil {
		t.Fatalf("throttled danmaku returned error: %v", err)
	}
	if throttled.GetAccepted() || !throttled.GetThrottled() || throttled.GetMessageId() != "" {
		t.Fatalf("unexpected throttled response: %+v", throttled)
	}
	if got := len(env.pub.MessagesByChannel(centrifugo.ChatChannel("room-dm-1"))); got != 30 {
		t.Fatalf("published danmaku = %d, want 30", got)
	}

	// Per-room isolation: another room starts with its own quota.
	if resp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  "room-dm-2",
		UserUid: "viewer-2",
		Content: "other room",
	}); err != nil || !resp.GetAccepted() {
		t.Fatalf("other room danmaku failed: resp=%+v err=%v", resp, err)
	}

	// Hot-update aggregation window and danmaku quota.
	if err := hotCfg.UpdateJSON(biz.PolicyConfigKey, map[string]any{
		"like_window_ms":      200,
		"danmaku_max_per_sec": 3,
		"disable_danmaku":     false,
	}); err != nil {
		t.Fatalf("UpdateJSON valid policy failed: %v", err)
	}
	if got := env.uc.Policy(); got.LikeWindow != 200*time.Millisecond || got.DanmakuMaxPerSec != 3 || got.DisableDanmaku {
		t.Fatalf("policy not hot updated: %+v", got)
	}
	if got := env.agg.Window(); got != 200*time.Millisecond {
		t.Fatalf("aggregator window = %s, want 200ms", got)
	}
	for i := 0; i < 3; i++ {
		resp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
			RoomId:  "room-dm-hot",
			UserUid: "viewer-hot",
			Content: fmt.Sprintf("hot-%d", i),
		})
		if err != nil || !resp.GetAccepted() {
			t.Fatalf("hot quota danmaku %d failed: resp=%+v err=%v", i, resp, err)
		}
	}
	resp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  "room-dm-hot",
		UserUid: "viewer-hot",
		Content: "hot-over",
	})
	if err != nil || resp.GetAccepted() || !resp.GetThrottled() {
		t.Fatalf("expected 4th danmaku throttled under new quota: resp=%+v err=%v", resp, err)
	}
	if got := len(env.pub.MessagesByChannel(centrifugo.ChatChannel("room-dm-hot"))); got != 3 {
		t.Fatalf("hot room published danmaku = %d, want 3", got)
	}

	// Emergency disable switch rejects normal danmaku without broadcast.
	if err := hotCfg.UpdateJSON(biz.PolicyConfigKey, map[string]any{
		"disable_danmaku": true,
	}); err != nil {
		t.Fatalf("UpdateJSON disable failed: %v", err)
	}
	if got := env.uc.Policy(); !got.DisableDanmaku || got.LikeWindow != 200*time.Millisecond || got.DanmakuMaxPerSec != 3 {
		t.Fatalf("partial policy update did not preserve previous fields: %+v", got)
	}
	disabledResp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  "room-dm-off",
		UserUid: "viewer-off",
		Content: "should be dropped",
	})
	if err != nil || disabledResp.GetAccepted() || !disabledResp.GetThrottled() {
		t.Fatalf("expected disabled danmaku throttled: resp=%+v err=%v", disabledResp, err)
	}
	if got := len(env.pub.MessagesByChannel(centrifugo.ChatChannel("room-dm-off"))); got != 0 {
		t.Fatalf("disabled danmaku must not broadcast, got %d", got)
	}

	// Out-of-range hot update is rejected and rolled back without mutating policy.
	if err := hotCfg.UpdateJSON(biz.PolicyConfigKey, map[string]any{
		"like_window_ms":      900,
		"danmaku_max_per_sec": 5,
	}); err == nil {
		t.Fatalf("expected out-of-range like_window_ms to be rejected")
	}
	if got := env.uc.Policy(); got.LikeWindow != 200*time.Millisecond || got.DanmakuMaxPerSec != 3 || !got.DisableDanmaku {
		t.Fatalf("rejected policy update mutated state: %+v", got)
	}
	if err := hotCfg.UpdateJSON(biz.PolicyConfigKey, map[string]any{
		"danmaku_max_per_sec": 0,
	}); err == nil {
		t.Fatalf("expected non-positive danmaku_max_per_sec to be rejected")
	}
	if err := hotCfg.UpdateJSON(biz.PolicyConfigKey, map[string]any{
		"like_window_ms": 100,
	}); err == nil {
		t.Fatalf("expected below-range like_window_ms to be rejected")
	}

	// Re-enable danmaku with a raised quota.
	if err := hotCfg.UpdateJSON(biz.PolicyConfigKey, map[string]any{
		"danmaku_max_per_sec": 5,
		"disable_danmaku":     false,
	}); err != nil {
		t.Fatalf("UpdateJSON re-enable failed: %v", err)
	}
	for i := 0; i < 5; i++ {
		resp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
			RoomId:  "room-dm-reenabled",
			UserUid: "viewer-re",
			Content: fmt.Sprintf("re-%d", i),
		})
		if err != nil || !resp.GetAccepted() {
			t.Fatalf("re-enabled danmaku %d failed: resp=%+v err=%v", i, resp, err)
		}
	}
	resp, err = env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  "room-dm-reenabled",
		UserUid: "viewer-re",
		Content: "re-over",
	})
	if err != nil || resp.GetAccepted() || !resp.GetThrottled() {
		t.Fatalf("expected 6th danmaku throttled with quota 5: resp=%+v err=%v", resp, err)
	}

	// Invalid request input returns invalid argument.
	if _, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{RoomId: "room-x", UserUid: "u", Content: " "}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for empty content, got %v", err)
	}
}

func TestIssueWsTokenAndBroadcastSystemEvent(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()

	// IssueWstoken binds the three isolated room channels.
	tokenResp, err := env.uc.IssueWsToken(ctx, &interactv1.IssueWsTokenRequest{
		RoomId:   "room-9",
		UserUid:  "user-9",
		Nickname: "alice",
	})
	if err != nil {
		t.Fatalf("IssueWsToken failed: %v", err)
	}
	wantChannels := []string{"room_chat:room-9", "room_gift:room-9", "room_sys:room-9"}
	if tokenResp.GetWsUrl() != "wss://ws.example/connection/websocket" {
		t.Fatalf("ws_url = %q", tokenResp.GetWsUrl())
	}
	if len(tokenResp.GetChannels()) != len(wantChannels) {
		t.Fatalf("channels = %v, want %v", tokenResp.GetChannels(), wantChannels)
	}
	for i, want := range wantChannels {
		if tokenResp.GetChannels()[i] != want {
			t.Fatalf("channel[%d] = %q, want %q", i, tokenResp.GetChannels()[i], want)
		}
	}
	if tokenResp.GetExpiresAtUnix() <= time.Now().Unix() {
		t.Fatalf("expires_at_unix = %d, want future", tokenResp.GetExpiresAtUnix())
	}
	claims, err := centrifugo.VerifyConnectionToken(testTokenSecret, tokenResp.GetToken())
	if err != nil {
		t.Fatalf("VerifyConnectionToken failed: %v", err)
	}
	if claims.Subject != "user-9" {
		t.Fatalf("token sub = %q, want user-9", claims.Subject)
	}
	if claims.ExpiresAt != tokenResp.GetExpiresAtUnix() {
		t.Fatalf("token exp = %d, response expires_at_unix = %d", claims.ExpiresAt, tokenResp.GetExpiresAtUnix())
	}
	if len(claims.Channels) != len(wantChannels) {
		t.Fatalf("token channels = %v, want %v", claims.Channels, wantChannels)
	}
	for i, want := range wantChannels {
		if claims.Channels[i] != want {
			t.Fatalf("token channel[%d] = %q, want %q", i, claims.Channels[i], want)
		}
	}
	if _, err := env.uc.IssueWsToken(ctx, &interactv1.IssueWsTokenRequest{RoomId: "", UserUid: "user-9"}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for missing room_id, got %v", err)
	}

	// BroadcastSystemEvent publishes to room_sys:<room_id>.
	eventResp, err := env.uc.BroadcastSystemEvent(ctx, &interactv1.BroadcastSystemEventRequest{
		RoomId:      "room-9",
		EventType:   "room_banned",
		PayloadJson: `{"reason":"violation","duration_sec":60}`,
	})
	if err != nil {
		t.Fatalf("BroadcastSystemEvent failed: %v", err)
	}
	if !eventResp.GetDelivered() {
		t.Fatalf("expected delivered=true")
	}
	sysMsgs := env.pub.MessagesByChannel(centrifugo.SystemChannel("room-9"))
	if len(sysMsgs) != 1 {
		t.Fatalf("system messages = %d, want 1", len(sysMsgs))
	}
	var sysPayload struct {
		Type      string         `json:"type"`
		EventType string         `json:"event_type"`
		RoomID    string         `json:"room_id"`
		Payload   map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(sysMsgs[0].Payload), &sysPayload); err != nil {
		t.Fatalf("unmarshal system event: %v", err)
	}
	if sysPayload.Type != "system_event" || sysPayload.EventType != "room_banned" || sysPayload.RoomID != "room-9" {
		t.Fatalf("unexpected system event payload: %+v", sysPayload)
	}
	if sysPayload.Payload["reason"] != "violation" || sysPayload.Payload["duration_sec"] != float64(60) {
		t.Fatalf("unexpected nested system payload: %+v", sysPayload.Payload)
	}

	if _, err := env.uc.BroadcastSystemEvent(ctx, &interactv1.BroadcastSystemEventRequest{
		RoomId:      "room-9",
		EventType:   "room_banned",
		PayloadJson: `{invalid`,
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for malformed payload_json, got %v", err)
	}
	if _, err := env.uc.BroadcastSystemEvent(ctx, &interactv1.BroadcastSystemEventRequest{
		RoomId:    "room-9",
		EventType: "",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for missing event_type, got %v", err)
	}
	if got := len(env.pub.MessagesByChannel(centrifugo.SystemChannel("room-9"))); got != 1 {
		t.Fatalf("failed system events must not broadcast, got %d", got)
	}
}
