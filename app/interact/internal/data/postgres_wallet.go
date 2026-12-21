package data

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-project/media-project/app/interact/internal/biz"
)

const (
	pendingGiftID        = "__pending__"
	walletRechargeGiftID = "__wallet_recharge__"
)

// PostgresWalletEngine implements atomic wallet deduction, idempotency checks,
// balance reads and idempotent recharges directly on PostgreSQL billing tables.
type PostgresWalletEngine struct {
	pool         *pgxpool.Pool
	seedBalances map[string]int64
	seeded       map[string]bool
	mu           sync.Mutex
}

var _ biz.WalletEngine = (*PostgresWalletEngine)(nil)

// NewPostgresWalletEngine constructs an engine reading INTERACT_SEED_BALANCES.
func NewPostgresWalletEngine(pool *pgxpool.Pool) *PostgresWalletEngine {
	return NewPostgresWalletEngineWithSeeds(pool, ParseSeedBalances(os.Getenv("INTERACT_SEED_BALANCES")))
}

// NewPostgresWalletEngineWithSeeds constructs an engine with explicit seeds.
func NewPostgresWalletEngineWithSeeds(pool *pgxpool.Pool, seeds map[string]int64) *PostgresWalletEngine {
	if seeds == nil {
		seeds = make(map[string]int64)
	}
	return &PostgresWalletEngine{
		pool:         pool,
		seedBalances: seeds,
		seeded:       make(map[string]bool),
	}
}

// Initialize idempotently seeds configured wallets without overwriting live balances.
func (e *PostgresWalletEngine) Initialize(ctx context.Context) error {
	if e == nil {
		return errors.New("interact: postgres wallet engine is nil")
	}
	if e.pool == nil {
		return errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.seeded == nil {
		e.seeded = make(map[string]bool)
	}
	for uid, cents := range e.seedBalances {
		if e.seeded[uid] {
			continue
		}
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO billing.wallets (user_uid, balance_cents)
			VALUES ($1, $2)
			ON CONFLICT (user_uid) DO NOTHING`, uid, cents); err != nil {
			return fmt.Errorf("interact: seed postgres wallet %s: %w", uid, err)
		}
		e.seeded[uid] = true
	}
	return nil
}

// GetBalance reads the current PostgreSQL wallet balance for uid.
func (e *PostgresWalletEngine) GetBalance(ctx context.Context, uid string) (int64, error) {
	if e == nil || e.pool == nil {
		return 0, errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return 0, fmt.Errorf("interact: user uid is required")
	}
	if err := e.Initialize(ctx); err != nil {
		return 0, err
	}
	var balance int64
	err := e.pool.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1`, uid).Scan(&balance)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("interact: query postgres wallet %s: %w", uid, err)
	}
	return balance, nil
}

// Recharge credits a wallet and records a recharge billing ledger idempotently.
func (e *PostgresWalletEngine) Recharge(ctx context.Context, uid string, amountCents int64, idempotencyKey string) (int64, bool, error) {
	if e == nil || e.pool == nil {
		return 0, false, errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	uid = strings.TrimSpace(uid)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if uid == "" || idempotencyKey == "" {
		return 0, false, fmt.Errorf("interact: user uid and idempotency key are required")
	}
	if amountCents < biz.MinWalletAmountCents || amountCents > biz.MaxWalletAmountCents {
		return 0, false, fmt.Errorf("interact: recharge amount out of range [%d,%d]", biz.MinWalletAmountCents, biz.MaxWalletAmountCents)
	}
	if err := e.Initialize(ctx); err != nil {
		return 0, false, err
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("interact: begin recharge tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO billing.gift_ledgers (
			ledger_id, idempotency_key, room_id, sender_uid, receiver_uid,
			gift_id, quantity, total_cents
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		newLedgerID("recharge"),
		idempotencyKey,
		"",
		uid,
		uid,
		walletRechargeGiftID,
		1,
		amountCents,
	)
	if err != nil {
		return 0, false, fmt.Errorf("interact: insert recharge ledger: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var balance int64
		err := tx.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1`, uid).Scan(&balance)
		if errors.Is(err, pgx.ErrNoRows) {
			balance = 0
		} else if err != nil {
			return 0, false, fmt.Errorf("interact: query duplicate recharge balance: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, false, fmt.Errorf("interact: commit duplicate recharge tx: %w", err)
		}
		return balance, true, nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO billing.wallets (user_uid, balance_cents)
		VALUES ($1, 0)
		ON CONFLICT (user_uid) DO NOTHING`, uid); err != nil {
		return 0, false, fmt.Errorf("interact: ensure recharge wallet: %w", err)
	}
	var current int64
	if err := tx.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1 FOR UPDATE`, uid).Scan(&current); err != nil {
		return 0, false, fmt.Errorf("interact: lock recharge wallet: %w", err)
	}
	newBalance := current + amountCents
	if _, err := tx.Exec(ctx, `
		UPDATE billing.wallets
		SET balance_cents = $2, updated_at = NOW()
		WHERE user_uid = $1`, uid, newBalance); err != nil {
		return 0, false, fmt.Errorf("interact: update recharge wallet: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("interact: commit recharge tx: %w", err)
	}
	return newBalance, false, nil
}

// DeductGift atomically reserves idempotency, locks the wallet row FOR UPDATE,
// verifies sufficient balance, and debits the wallet in one transaction.
func (e *PostgresWalletEngine) DeductGift(ctx context.Context, senderUID, idempotencyKey string, totalCents int64, ledgerID string) (biz.DeductResult, error) {
	if e == nil || e.pool == nil {
		return biz.DeductResult{}, errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	senderUID = strings.TrimSpace(senderUID)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	ledgerID = strings.TrimSpace(ledgerID)
	if senderUID == "" || idempotencyKey == "" || ledgerID == "" {
		return biz.DeductResult{}, fmt.Errorf("interact: sender uid, idempotency key and ledger id are required")
	}
	if totalCents < biz.MinWalletAmountCents || totalCents > biz.MaxWalletAmountCents {
		return biz.DeductResult{}, fmt.Errorf("interact: total cents out of range [%d,%d]", biz.MinWalletAmountCents, biz.MaxWalletAmountCents)
	}
	if err := e.Initialize(ctx); err != nil {
		return biz.DeductResult{}, err
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: begin gift deduction tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO billing.gift_ledgers (
			ledger_id, idempotency_key, room_id, sender_uid, receiver_uid,
			gift_id, quantity, total_cents
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		ledgerID,
		idempotencyKey,
		"",
		senderUID,
		"",
		pendingGiftID,
		1,
		totalCents,
	)
	if err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: reserve gift idempotency: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var existingLedgerID string
		if err := tx.QueryRow(ctx, `SELECT ledger_id FROM billing.gift_ledgers WHERE idempotency_key = $1`, idempotencyKey).Scan(&existingLedgerID); err != nil {
			return biz.DeductResult{}, fmt.Errorf("interact: query duplicate gift ledger: %w", err)
		}
		var balance int64
		err := tx.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1`, senderUID).Scan(&balance)
		if errors.Is(err, pgx.ErrNoRows) {
			balance = 0
		} else if err != nil {
			return biz.DeductResult{}, fmt.Errorf("interact: query duplicate wallet balance: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return biz.DeductResult{}, fmt.Errorf("interact: commit duplicate gift tx: %w", err)
		}
		return biz.DeductResult{
			Status:       biz.DeductStatusDuplicate,
			BalanceCents: balance,
			LedgerID:     existingLedgerID,
		}, nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO billing.wallets (user_uid, balance_cents)
		VALUES ($1, 0)
		ON CONFLICT (user_uid) DO NOTHING`, senderUID); err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: ensure sender wallet: %w", err)
	}
	var balance int64
	if err := tx.QueryRow(ctx, `SELECT balance_cents FROM billing.wallets WHERE user_uid = $1 FOR UPDATE`, senderUID).Scan(&balance); err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: lock sender wallet: %w", err)
	}
	if balance < totalCents {
		return biz.DeductResult{
			Status:       biz.DeductStatusInsufficient,
			BalanceCents: balance,
			LedgerID:     "",
		}, nil
	}
	newBalance := balance - totalCents
	if _, err := tx.Exec(ctx, `
		UPDATE billing.wallets
		SET balance_cents = $2, updated_at = NOW()
		WHERE user_uid = $1`, senderUID, newBalance); err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: debit sender wallet: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: commit gift deduction tx: %w", err)
	}
	return biz.DeductResult{
		Status:       biz.DeductStatusSuccess,
		BalanceCents: newBalance,
		LedgerID:     ledgerID,
	}, nil
}

func newLedgerID(prefix string) string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err == nil {
		return prefix + "_" + hex.EncodeToString(buf)
	}
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}
