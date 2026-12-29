package biz_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/app/interact/internal/data"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

type toggleKafkaProducer struct {
	down   atomic.Bool
	jitter atomic.Bool
	calls  atomic.Int64

	mu     sync.Mutex
	seen   map[string]struct{}
	events []biz.GiftLedgerEvent
}

func newToggleKafkaProducer() *toggleKafkaProducer {
	return &toggleKafkaProducer{
		seen: make(map[string]struct{}),
	}
}

func (p *toggleKafkaProducer) ProduceGiftLedger(_ context.Context, event biz.GiftLedgerEvent) error {
	n := p.calls.Add(1)
	if p.down.Load() {
		return errors.New("kafka broker unavailable")
	}
	if p.jitter.Load() && n%2 == 1 {
		return errors.New("transient kafka timeout")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, dup := p.seen[event.IdempotencyKey]; !dup {
		p.seen[event.IdempotencyKey] = struct{}{}
		p.events = append(p.events, event)
	}
	return nil
}

func (p *toggleKafkaProducer) Events() []biz.GiftLedgerEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]biz.GiftLedgerEvent(nil), p.events...)
}

func TestGiftOutbox_KafkaOutageRecoversWithZeroLossAndIdempotentReplay(t *testing.T) {
	pub := centrifugo.NewMemoryPublisher()
	wallet := data.NewMemoryWalletEngine()
	kafka := newToggleKafkaProducer()
	agg := biz.NewLikeAggregator(pub)
	uc, err := biz.NewInteractUsecase(wallet, kafka, pub, agg, nil, biz.InteractConfig{
		WSURL:       "wss://ws.example/connection/websocket",
		TokenSecret: testTokenSecret,
		TokenTTL:    time.Minute,
	})
	if err != nil {
		t.Fatalf("NewInteractUsecase failed: %v", err)
	}
	uc.WithOutboxStore(wallet)
	relay := biz.NewGiftOutboxRelay(wallet, kafka, pub, nil).WithInterval(20 * time.Millisecond)

	const (
		senderUID = "sender-outbox"
		gifts     = 50
		giftPrice = int64(100)
	)
	wallet.SetBalance(senderUID, gifts*giftPrice)
	ctx := context.Background()

	// Simulate full Kafka outage during gift sending.
	kafka.down.Store(true)
	ledgerIDs := make([]string, gifts)
	for i := 0; i < gifts; i++ {
		key := fmt.Sprintf("outbox-key-%d", i)
		resp, err := uc.SendGift(ctx, &interactv1.SendGiftRequest{
			RoomId:         "room-outbox",
			SenderUid:      senderUID,
			ReceiverUid:    "anchor-outbox",
			GiftId:         "heart",
			Quantity:       1,
			IdempotencyKey: key,
		})
		if err != nil {
			t.Fatalf("SendGift[%d] during Kafka outage should queue in outbox, got error: %v", i, err)
		}
		if resp.GetDeduplicated() || resp.GetLedgerId() == "" {
			t.Fatalf("unexpected first SendGift[%d] resp: %+v", i, resp)
		}
		ledgerIDs[i] = resp.GetLedgerId()

		// Retry with same idempotency key returns Deduplicated=true with matching ledger_id.
		retryResp, err := uc.SendGift(ctx, &interactv1.SendGiftRequest{
			RoomId:         "room-outbox",
			SenderUid:      senderUID,
			ReceiverUid:    "anchor-outbox",
			GiftId:         "heart",
			Quantity:       1,
			IdempotencyKey: key,
		})
		if err != nil {
			t.Fatalf("retry SendGift[%d] failed: %v", i, err)
		}
		if !retryResp.GetDeduplicated() || retryResp.GetLedgerId() != ledgerIDs[i] {
			t.Fatalf("retry[%d] = %+v, want deduplicated ledger=%s", i, retryResp, ledgerIDs[i])
		}
	}

	if pending, err := wallet.PendingCount(ctx); err != nil || pending != gifts {
		t.Fatalf("outbox pending = %d (err=%v), want %d", pending, err, gifts)
	}
	if got := len(kafka.Events()); got != 0 {
		t.Fatalf("kafka events during outage = %d, want 0", got)
	}

	// Recover Kafka and flush via relay.
	kafka.down.Store(false)
	flushed, err := relay.FlushOnce(ctx)
	if err != nil {
		t.Fatalf("relay FlushOnce after recovery failed: %v", err)
	}
	if flushed != gifts {
		t.Fatalf("flushed = %d, want %d", flushed, gifts)
	}
	if pending, err := wallet.PendingCount(ctx); err != nil || pending != 0 {
		t.Fatalf("outbox pending after flush = %d (err=%v), want 0", pending, err)
	}
	events := kafka.Events()
	if len(events) != gifts {
		t.Fatalf("kafka events after flush = %d, want %d", len(events), gifts)
	}
	gotByID := make(map[string]struct{}, len(events))
	for _, ev := range events {
		gotByID[ev.LedgerID] = struct{}{}
	}
	for i, wantID := range ledgerIDs {
		if _, ok := gotByID[wantID]; !ok {
			t.Fatalf("missing ledger_id[%d]=%s in kafka after outbox recovery", i, wantID)
		}
	}
	if got := wallet.Balance(senderUID); got != 0 {
		t.Fatalf("final wallet balance = %d, want 0", got)
	}
}

func TestGiftOutbox_HighConcurrencyWithKafkaJitterConservesMoney(t *testing.T) {
	pub := centrifugo.NewMemoryPublisher()
	wallet := data.NewMemoryWalletEngine()
	kafka := newToggleKafkaProducer()
	kafka.jitter.Store(true)
	agg := biz.NewLikeAggregator(pub)
	uc, err := biz.NewInteractUsecase(wallet, kafka, pub, agg, nil, biz.InteractConfig{
		WSURL:       "wss://ws.example/connection/websocket",
		TokenSecret: testTokenSecret,
		TokenTTL:    time.Minute,
	})
	if err != nil {
		t.Fatalf("NewInteractUsecase failed: %v", err)
	}
	uc.WithOutboxStore(wallet)
	relay := biz.NewGiftOutboxRelay(wallet, kafka, pub, nil).WithInterval(10 * time.Millisecond)

	runCtx, cancel := context.WithCancel(context.Background())
	startDone := make(chan error, 1)
	go func() { startDone <- relay.Start(runCtx) }()

	const (
		senderUID      = "sender-jitter"
		uniqueKeys     = 200
		totalRequests  = 400
		giftPrice      = int64(100)
		initialBalance = uniqueKeys * giftPrice
	)
	wallet.SetBalance(senderUID, initialBalance)

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, totalRequests)
	for i := 0; i < totalRequests; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, errs[idx] = uc.SendGift(context.Background(), &interactv1.SendGiftRequest{
				RoomId:         "room-jitter",
				SenderUid:      senderUID,
				ReceiverUid:    "anchor-jitter",
				GiftId:         "heart",
				Quantity:       1,
				IdempotencyKey: fmt.Sprintf("jitter-key-%d", idx%uniqueKeys),
			})
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent request[%d] failed: %v", i, err)
		}
	}

	// Stop jitter and wait for relay graceful stop flush.
	kafka.jitter.Store(false)
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopCancel()
	if err := relay.Stop(stopCtx); err != nil {
		t.Fatalf("relay Stop failed: %v", err)
	}
	cancel()
	if err := <-startDone; err != nil {
		t.Fatalf("relay Start returned error: %v", err)
	}
	// Drain any residual batch in case more than default batch size was pending.
	for i := 0; i < 10; i++ {
		pending, _ := wallet.PendingCount(context.Background())
		if pending == 0 {
			break
		}
		_, _ = relay.FlushOnce(context.Background())
	}

	if pending, _ := wallet.PendingCount(context.Background()); pending != 0 {
		t.Fatalf("residual pending outbox entries = %d, want 0", pending)
	}
	events := kafka.Events()
	if len(events) != uniqueKeys {
		t.Fatalf("delivered kafka events = %d, want %d", len(events), uniqueKeys)
	}
	if got := wallet.Balance(senderUID); got != 0 {
		t.Fatalf("final wallet balance = %d, want 0", got)
	}
}

func TestWalletReconciler_ZeroDiffAndDriftDetection(t *testing.T) {
	seeds := map[string]int64{
		"viewer-1": 10000,
		"anchor-1": 500,
	}
	ledgers := []biz.GiftLedgerEvent{
		{LedgerID: "ledger_1", IdempotencyKey: "k1", SenderUID: "viewer-1", ReceiverUID: "anchor-1", GiftID: "heart", Quantity: 2, TotalCents: 200},
		{LedgerID: "ledger_2", IdempotencyKey: "k2", SenderUID: "viewer-1", ReceiverUID: "anchor-1", GiftID: "mic", Quantity: 1, TotalCents: 1000},
		{LedgerID: "recharge_1", IdempotencyKey: "r1", SenderUID: "viewer-1", ReceiverUID: "viewer-1", GiftID: biz.WalletRechargeGiftID, Quantity: 1, TotalCents: 5000},
		// Duplicate idempotency key in raw ledger input is ignored cleanly.
		{LedgerID: "ledger_2", IdempotencyKey: "k2", SenderUID: "viewer-1", ReceiverUID: "anchor-1", GiftID: "mic", Quantity: 1, TotalCents: 1000},
	}

	// Consistent state: viewer-1 = 10000 - 1200 + 5000 = 13800; anchor-1 = 500 + 1200 = 1700.
	consistentRedis := map[string]int64{"viewer-1": 13800, "anchor-1": 1700}
	consistentPG := map[string]int64{"viewer-1": 13800, "anchor-1": 1700}
	okReport := biz.ReconcileWallets(seeds, consistentRedis, consistentPG, ledgers)
	if !okReport.Consistent() || okReport.UsersChecked != 2 || okReport.LedgersCount != 3 {
		t.Fatalf("expected consistent reconcile report, got %+v", okReport)
	}

	// Inject 200-cent drift on PG mirror for viewer-1 (e.g., missed debit / post-24h replay).
	driftedPG := map[string]int64{"viewer-1": 14000, "anchor-1": 1700}
	driftReport := biz.ReconcileWallets(seeds, consistentRedis, driftedPG, ledgers)
	if driftReport.Consistent() {
		t.Fatalf("expected drift report to detect mismatch")
	}
	if len(driftReport.Discrepancies) != 1 {
		t.Fatalf("discrepancies = %d, want 1: %+v", len(driftReport.Discrepancies), driftReport.Discrepancies)
	}
	d := driftReport.Discrepancies[0]
	if d.UserUID != "viewer-1" || d.PGDeltaCents != 200 || d.RedisDeltaCents != 0 || len(d.RelatedLedgerIDs) != 3 {
		t.Fatalf("unexpected discrepancy detail: %+v", d)
	}
}

func TestIdempotencyKeyExpiryAfter24hBehaviorDocumented(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	wallet := data.NewMemoryWalletEngine()
	wallet.SetClock(func() time.Time { return now })
	wallet.SetBalance("u-ttl", 500)

	first, _, err := wallet.DeductGiftWithOutbox(context.Background(), biz.GiftLedgerEvent{
		LedgerID: "ledger_ttl_1", IdempotencyKey: "idem-24h", SenderUID: "u-ttl", TotalCents: 100,
	}, "{}")
	if err != nil || first.Status != biz.DeductStatusSuccess {
		t.Fatalf("first deduction failed: %+v err=%v", first, err)
	}

	// Within 24h: deduplicated.
	now = now.Add(23 * time.Hour)
	within, _, err := wallet.DeductGiftWithOutbox(context.Background(), biz.GiftLedgerEvent{
		LedgerID: "ledger_ttl_2", IdempotencyKey: "idem-24h", SenderUID: "u-ttl", TotalCents: 100,
	}, "{}")
	if err != nil || within.Status != biz.DeductStatusDuplicate || within.LedgerID != "ledger_ttl_1" {
		t.Fatalf("within 24h should deduplicate: %+v err=%v", within, err)
	}

	// After 24h TTL expiry: Redis/memory hot key expires, so WalletReconciler flags
	// any discrepancy if PG permanently dedupes on idempotency_key (DT-014).
	now = now.Add(2 * time.Hour)
	after, _, err := wallet.DeductGiftWithOutbox(context.Background(), biz.GiftLedgerEvent{
		LedgerID: "ledger_ttl_3", IdempotencyKey: "idem-24h", SenderUID: "u-ttl", TotalCents: 100,
	}, "{}")
	if err != nil || after.Status != biz.DeductStatusSuccess || wallet.Balance("u-ttl") != 300 {
		t.Fatalf("after 24h expiry expected new deduction: %+v bal=%d err=%v", after, wallet.Balance("u-ttl"), err)
	}
}
