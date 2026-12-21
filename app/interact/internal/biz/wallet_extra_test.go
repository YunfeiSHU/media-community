package biz_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
)

func TestWalletBalanceAndRechargeIdempotency(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	env.wallet.SetBalance("user-1", 5200)

	balanceResp, err := env.uc.GetWalletBalance(ctx, &interactv1.GetWalletBalanceRequest{UserUid: " user-1 "})
	if err != nil {
		t.Fatalf("GetWalletBalance failed: %v", err)
	}
	if balanceResp.GetBalanceCents() != 5200 {
		t.Fatalf("balance = %d, want 5200", balanceResp.GetBalanceCents())
	}
	if _, err := env.uc.GetWalletBalance(ctx, &interactv1.GetWalletBalanceRequest{}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for empty user_uid, got %v", err)
	}

	first, err := env.uc.RechargeWallet(ctx, &interactv1.RechargeWalletRequest{
		UserUid:        "user-1",
		AmountCents:    10000,
		IdempotencyKey: "recharge-key-1",
	})
	if err != nil {
		t.Fatalf("RechargeWallet failed: %v", err)
	}
	if first.GetBalanceCents() != 15200 || first.GetDeduplicated() {
		t.Fatalf("unexpected first recharge response: %+v", first)
	}
	replay, err := env.uc.RechargeWallet(ctx, &interactv1.RechargeWalletRequest{
		UserUid:        "user-1",
		AmountCents:    10000,
		IdempotencyKey: "recharge-key-1",
	})
	if err != nil {
		t.Fatalf("replay RechargeWallet failed: %v", err)
	}
	if replay.GetBalanceCents() != 15200 || !replay.GetDeduplicated() {
		t.Fatalf("unexpected replay response: %+v", replay)
	}
	if got := env.wallet.Balance("user-1"); got != 15200 {
		t.Fatalf("balance after replay = %d, want 15200", got)
	}

	for _, tc := range []struct {
		name   string
		amount int64
		key    string
	}{
		{name: "zero amount", amount: 0, key: "bad-1"},
		{name: "over max", amount: biz.MaxWalletAmountCents + 1, key: "bad-2"},
		{name: "negative", amount: -1, key: "bad-3"},
		{name: "missing key", amount: 100, key: ""},
	} {
		if _, err := env.uc.RechargeWallet(ctx, &interactv1.RechargeWalletRequest{
			UserUid:        "user-1",
			AmountCents:    tc.amount,
			IdempotencyKey: tc.key,
		}); !commonv1.IsErrorReasonInvalidArgument(err) {
			t.Fatalf("%s: expected invalid argument, got %v", tc.name, err)
		}
	}
}

func TestRechargeWalletConcurrentSameKeyDeduplicates(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	const goroutines = 32
	start := make(chan struct{})
	errs := make([]error, goroutines)
	dedups := make([]bool, goroutines)
	balances := make([]int64, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			resp, err := env.uc.RechargeWallet(ctx, &interactv1.RechargeWalletRequest{
				UserUid:        "user-concurrent",
				AmountCents:    10000,
				IdempotencyKey: "same-recharge-key",
			})
			errs[idx] = err
			if resp != nil {
				balances[idx] = resp.GetBalanceCents()
				dedups[idx] = resp.GetDeduplicated()
			}
		}(i)
	}
	close(start)
	wg.Wait()
	nonDedup := 0
	for i := 0; i < goroutines; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d failed: %v", i, errs[i])
		}
		if balances[i] != 10000 {
			t.Fatalf("goroutine %d balance = %d, want 10000", i, balances[i])
		}
		if !dedups[i] {
			nonDedup++
		}
	}
	if nonDedup != 1 {
		t.Fatalf("non-deduplicated replays = %d, want 1", nonDedup)
	}
	if got := env.wallet.Balance("user-concurrent"); got != 10000 {
		t.Fatalf("final balance = %d, want 10000", got)
	}
}

func TestRoomContributionsAggregateSortAndFilter(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	const roomID = "room-rank"
	env.wallet.SetBalance("u-a", 10000)
	env.wallet.SetBalance("u-b", 10000)
	env.wallet.SetBalance("u-c", 10000)

	send := func(uid string, price int64, key string) {
		t.Helper()
		if _, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
			RoomId:         roomID,
			SenderUid:      uid,
			ReceiverUid:    "anchor-rank",
			GiftId:         "heart",
			Quantity:       1,
			UnitPriceCents: price,
			IdempotencyKey: key,
		}); err != nil {
			t.Fatalf("SendGift %s failed: %v", key, err)
		}
	}
	send("u-a", 100, "k-a-1")
	send("u-a", 100, "k-a-2")
	send("u-b", 300, "k-b-1")
	send("u-c", 150, "k-c-1")
	send("u-c", 150, "k-c-2")
	// Duplicate idempotency key must not double-count the contribution.
	send("u-b", 300, "k-b-1")

	resp, err := env.uc.GetRoomContributions(ctx, &interactv1.GetRoomContributionsRequest{
		RoomId: roomID,
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("GetRoomContributions failed: %v", err)
	}
	entries := resp.GetEntries()
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	// u-b and u-c tie at 300; tie-break by user_uid ascending.
	want := []struct {
		uid   string
		total int64
	}{
		{uid: "u-b", total: 300},
		{uid: "u-c", total: 300},
		{uid: "u-a", total: 200},
	}
	for i, expected := range want {
		if entries[i].GetUserUid() != expected.uid || entries[i].GetTotalCents() != expected.total {
			t.Fatalf("entry[%d] = %+v, want %+v", i, entries[i], expected)
		}
	}
	top2, err := env.uc.GetRoomContributions(ctx, &interactv1.GetRoomContributionsRequest{
		RoomId: roomID,
		Limit:  2,
	})
	if err != nil {
		t.Fatalf("GetRoomContributions limit failed: %v", err)
	}
	if len(top2.GetEntries()) != 2 {
		t.Fatalf("limit=2 entries = %d, want 2", len(top2.GetEntries()))
	}

	// Failed gifts must not create contribution records.
	if _, err := env.uc.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         "room-rank-fail",
		SenderUid:      "u-poor",
		ReceiverUid:    "anchor-rank",
		GiftId:         "heart",
		Quantity:       1,
		UnitPriceCents: 100,
		IdempotencyKey: "k-poor",
	}); !commonv1.IsErrorReasonInsufficientBalance(err) {
		t.Fatalf("expected insufficient balance, got %v", err)
	}
	empty, err := env.uc.GetRoomContributions(ctx, &interactv1.GetRoomContributionsRequest{
		RoomId: "room-rank-fail",
	})
	if err != nil {
		t.Fatalf("GetRoomContributions empty failed: %v", err)
	}
	if len(empty.GetEntries()) != 0 {
		t.Fatalf("failed gift leaked contributions: %+v", empty.GetEntries())
	}
	if _, err := env.uc.GetRoomContributions(ctx, &interactv1.GetRoomContributionsRequest{}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for empty room_id, got %v", err)
	}
}

func TestSendGiftContributionStoreFailureSurfacesError(t *testing.T) {
	env := newTestEnv(t, nil)
	env.wallet.SetBalance("u-fail-sink", 1000)
	uc := env.uc.WithContributionStore(failingContributionStore{})
	_, err := uc.SendGift(context.Background(), &interactv1.SendGiftRequest{
		RoomId:         "room-fail-sink",
		SenderUid:      "u-fail-sink",
		ReceiverUid:    "anchor",
		GiftId:         "heart",
		Quantity:       1,
		UnitPriceCents: 100,
		IdempotencyKey: "k-fail-sink",
	})
	if err == nil {
		t.Fatalf("expected contribution sink failure to surface")
	}
	if !commonv1.IsErrorReasonOverloaded(err) {
		t.Fatalf("expected overloaded error, got %v", err)
	}
}

type failingContributionStore struct{}

func (failingContributionStore) RecordGift(context.Context, biz.GiftLedgerEvent) error {
	return fmt.Errorf("contribution store unavailable")
}

func (failingContributionStore) ListTopContributions(context.Context, string, int) ([]biz.RoomContribution, error) {
	return nil, fmt.Errorf("contribution store unavailable")
}
