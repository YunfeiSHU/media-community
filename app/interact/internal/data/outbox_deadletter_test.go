package data

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/media-project/media-project/app/interact/internal/biz"
)

func TestDeductGiftOutboxLuaScriptAndParser(t *testing.T) {
	for _, token := range []string{"DECRBY", "SETEX", "XADD", "ledger_id", "event", "broadcast"} {
		if !strings.Contains(DeductGiftOutboxLuaScript, token) {
			t.Fatalf("DeductGiftOutboxLuaScript missing required atomic token %q", token)
		}
	}

	okRes, entryID, err := ParseDeductOutboxLuaResult([]any{int64(1), int64(4800), "ledger_1", "1700000000-0"})
	if err != nil || okRes.Status != biz.DeductStatusSuccess || okRes.BalanceCents != 4800 || okRes.LedgerID != "ledger_1" || entryID != "1700000000-0" {
		t.Fatalf("unexpected success parse: res=%+v entryID=%q err=%v", okRes, entryID, err)
	}
	dupRes, dupEntry, err := ParseDeductOutboxLuaResult([]any{int64(0), int64(4800), "ledger_1", ""})
	if err != nil || dupRes.Status != biz.DeductStatusDuplicate || dupEntry != "" {
		t.Fatalf("unexpected duplicate parse: res=%+v entryID=%q err=%v", dupRes, dupEntry, err)
	}
	if _, _, err := ParseDeductOutboxLuaResult([]any{int64(1)}); err == nil {
		t.Fatalf("expected error on truncated outbox lua reply")
	}
}

type fakeMirrorWalletStore struct {
	wallets     map[string]int64
	ledgers     map[string]biz.GiftLedgerEvent
	deadLetters map[string]string
}

func newFakeMirrorWalletStore(balances map[string]int64) *fakeMirrorWalletStore {
	w := make(map[string]int64, len(balances))
	for k, v := range balances {
		w[k] = v
	}
	return &fakeMirrorWalletStore{
		wallets:     w,
		ledgers:     make(map[string]biz.GiftLedgerEvent),
		deadLetters: make(map[string]string),
	}
}

func (f *fakeMirrorWalletStore) ApplyGiftLedgerStrict(_ context.Context, event biz.GiftLedgerEvent) (bool, error) {
	if _, dup := f.ledgers[event.IdempotencyKey]; dup {
		return false, nil
	}
	if event.TotalCents > 0 && f.wallets[event.SenderUID] < event.TotalCents {
		// Mirror transaction rolled back: neither ledger nor receiver credit applies.
		return true, nil
	}
	f.ledgers[event.IdempotencyKey] = event
	f.wallets[event.SenderUID] -= event.TotalCents
	f.wallets[event.ReceiverUID] += event.TotalCents
	return false, nil
}

func (f *fakeMirrorWalletStore) RecordDeadLetter(_ context.Context, event biz.GiftLedgerEvent, reason string) error {
	f.deadLetters[event.IdempotencyKey] = reason
	return nil
}

func TestApplyGiftLedgerWithDeadLetter_StrictRollbackOnInsufficientMirror(t *testing.T) {
	// PG mirror sender balance (50) lags behind Redis deduction (200).
	store := newFakeMirrorWalletStore(map[string]int64{
		"sender-lag":   50,
		"receiver-lag": 1000,
	})
	ev := biz.GiftLedgerEvent{
		LedgerID:       "ledger_lag_1",
		IdempotencyKey: "idem_lag_1",
		RoomID:         "room_1",
		SenderUID:      "sender-lag",
		ReceiverUID:    "receiver-lag",
		GiftID:         "heart",
		Quantity:       2,
		UnitPriceCents: 100,
		TotalCents:     200,
		CatalogVersion: 1,
	}

	err := ApplyGiftLedgerWithDeadLetter(context.Background(), store, ev)
	if !errors.Is(err, ErrLedgerDeadLettered) {
		t.Fatalf("expected ErrLedgerDeadLettered, got %v", err)
	}
	// Crucial DT-014 invariant: receiver must NOT be credited when sender debit fails.
	if got := store.wallets["receiver-lag"]; got != 1000 {
		t.Fatalf("receiver balance = %d, want unchanged 1000", got)
	}
	if got := store.wallets["sender-lag"]; got != 50 {
		t.Fatalf("sender balance = %d, want unchanged 50", got)
	}
	if len(store.ledgers) != 0 {
		t.Fatalf("rolled-back ledger must not commit: %+v", store.ledgers)
	}
	if reason := store.deadLetters["idem_lag_1"]; reason != DeadLetterReasonInsufficientMirrorBalance {
		t.Fatalf("dead-letter reason = %q, want %q", reason, DeadLetterReasonInsufficientMirrorBalance)
	}

	// Normal event with sufficient PG mirror balance commits both sides atomically.
	okEvent := ev
	okEvent.LedgerID = "ledger_ok_1"
	okEvent.IdempotencyKey = "idem_ok_1"
	okEvent.TotalCents = 50
	if err := ApplyGiftLedgerWithDeadLetter(context.Background(), store, okEvent); err != nil {
		t.Fatalf("expected sufficient mirror event to commit, got %v", err)
	}
	if store.wallets["sender-lag"] != 0 || store.wallets["receiver-lag"] != 1050 || len(store.ledgers) != 1 {
		t.Fatalf("unexpected post-commit mirror state: wallets=%+v ledgers=%+v", store.wallets, store.ledgers)
	}
}
