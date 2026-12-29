package biz

import (
	"sort"
	"strings"
)

const WalletRechargeGiftID = "__wallet_recharge__"

// WalletDiscrepancy captures a reconciliation mismatch for one user UID.
type WalletDiscrepancy struct {
	UserUID          string
	ExpectedCents    int64
	RedisCents       int64
	PGCents          int64
	RedisDeltaCents  int64
	PGDeltaCents     int64
	RelatedLedgerIDs []string
}

// ReconcileReport summarizes dual-wallet consistency against billing ledgers.
type ReconcileReport struct {
	UsersChecked  int
	LedgersCount  int
	RedisTotal    int64
	PGTotal       int64
	ExpectedTotal int64
	Discrepancies []WalletDiscrepancy
}

// Consistent reports whether all checked users have zero Redis/PG drift against ledgers.
func (r ReconcileReport) Consistent() bool {
	return len(r.Discrepancies) == 0 && r.RedisTotal == r.ExpectedTotal && r.PGTotal == r.ExpectedTotal
}

// ReconcileWallets replays authoritative billing ledgers on top of seed balances
// and compares the expected per-user balances against Redis and PostgreSQL wallets.
func ReconcileWallets(
	seeds map[string]int64,
	redisBalances map[string]int64,
	pgBalances map[string]int64,
	ledgers []GiftLedgerEvent,
) ReconcileReport {
	expected := make(map[string]int64)
	users := make(map[string]struct{})
	related := make(map[string][]string)

	for uid, cents := range seeds {
		uid = strings.TrimSpace(uid)
		if uid == "" {
			continue
		}
		expected[uid] += cents
		users[uid] = struct{}{}
	}
	for uid := range redisBalances {
		if uid = strings.TrimSpace(uid); uid != "" {
			users[uid] = struct{}{}
		}
	}
	for uid := range pgBalances {
		if uid = strings.TrimSpace(uid); uid != "" {
			users[uid] = struct{}{}
		}
	}

	seenIdem := make(map[string]struct{}, len(ledgers))
	appliedLedgers := 0
	for _, ev := range ledgers {
		if ev.IdempotencyKey != "" {
			if _, dup := seenIdem[ev.IdempotencyKey]; dup {
				continue
			}
			seenIdem[ev.IdempotencyKey] = struct{}{}
		}
		appliedLedgers++
		if ev.GiftID == WalletRechargeGiftID {
			if uid := strings.TrimSpace(ev.ReceiverUID); uid != "" {
				expected[uid] += ev.TotalCents
				users[uid] = struct{}{}
				if ev.LedgerID != "" {
					related[uid] = append(related[uid], ev.LedgerID)
				}
			}
			continue
		}
		if sender := strings.TrimSpace(ev.SenderUID); sender != "" {
			expected[sender] -= ev.TotalCents
			users[sender] = struct{}{}
			if ev.LedgerID != "" {
				related[sender] = append(related[sender], ev.LedgerID)
			}
		}
		if receiver := strings.TrimSpace(ev.ReceiverUID); receiver != "" {
			expected[receiver] += ev.TotalCents
			users[receiver] = struct{}{}
			if ev.LedgerID != "" {
				related[receiver] = append(related[receiver], ev.LedgerID)
			}
		}
	}

	sortedUIDs := make([]string, 0, len(users))
	for uid := range users {
		sortedUIDs = append(sortedUIDs, uid)
	}
	sort.Strings(sortedUIDs)

	report := ReconcileReport{
		UsersChecked: len(sortedUIDs),
		LedgersCount: appliedLedgers,
	}
	for _, uid := range sortedUIDs {
		exp := expected[uid]
		rdb := redisBalances[uid]
		pg := pgBalances[uid]
		report.ExpectedTotal += exp
		report.RedisTotal += rdb
		report.PGTotal += pg
		if rdb != exp || pg != exp || rdb != pg {
			report.Discrepancies = append(report.Discrepancies, WalletDiscrepancy{
				UserUID:          uid,
				ExpectedCents:    exp,
				RedisCents:       rdb,
				PGCents:          pg,
				RedisDeltaCents:  rdb - exp,
				PGDeltaCents:     pg - exp,
				RelatedLedgerIDs: append([]string(nil), related[uid]...),
			})
		}
	}
	return report
}
