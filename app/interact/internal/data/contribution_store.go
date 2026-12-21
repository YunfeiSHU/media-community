package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-project/media-project/app/interact/internal/biz"
)

// MemoryContributionStore aliases the pure in-memory implementation in biz so
// both packages expose the same constructor/type for tests and local wiring.
type MemoryContributionStore = biz.MemoryContributionStore

// NewMemoryContributionStore constructs an empty MemoryContributionStore.
func NewMemoryContributionStore() *MemoryContributionStore {
	return biz.NewMemoryContributionStore()
}

// PostgresContributionStore persists gift ledger rows and serves aggregated
// room contribution rankings directly from PostgreSQL.
type PostgresContributionStore struct {
	pool *pgxpool.Pool
}

var _ biz.ContributionStore = (*PostgresContributionStore)(nil)

// NewPostgresContributionStore constructs a PostgreSQL-backed contribution store.
func NewPostgresContributionStore(pool *pgxpool.Pool) *PostgresContributionStore {
	return &PostgresContributionStore{pool: pool}
}

// RecordGift inserts one idempotent ledger row. When the wallet engine already
// reserved the idempotency key with a pending ledger row, the real gift fields
// are filled in; repeated rows remain untouched.
func (s *PostgresContributionStore) RecordGift(ctx context.Context, event biz.GiftLedgerEvent) error {
	if s == nil || s.pool == nil {
		return errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ValidateGiftLedgerEvent(event); err != nil {
		return err
	}
	createdAt := time.Now()
	if event.CreatedAtUnixMs > 0 {
		createdAt = time.UnixMilli(event.CreatedAtUnixMs)
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO billing.gift_ledgers (
			ledger_id, idempotency_key, room_id, sender_uid, receiver_uid,
			gift_id, quantity, total_cents, created_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		event.LedgerID,
		event.IdempotencyKey,
		event.RoomID,
		event.SenderUID,
		event.ReceiverUID,
		event.GiftID,
		event.Quantity,
		event.TotalCents,
		createdAt,
	)
	if err != nil {
		return fmt.Errorf("interact: insert gift ledger: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.pool.Exec(ctx, `
			UPDATE billing.gift_ledgers
			SET room_id = $2,
				receiver_uid = $3,
				gift_id = $4,
				quantity = $5,
				total_cents = $6,
				created_at = $7
			WHERE idempotency_key = $1 AND gift_id = $8`,
			event.IdempotencyKey,
			event.RoomID,
			event.ReceiverUID,
			event.GiftID,
			event.Quantity,
			event.TotalCents,
			createdAt,
			pendingGiftID,
		); err != nil {
			return fmt.Errorf("interact: complete pending gift ledger: %w", err)
		}
	}
	return nil
}

// ListTopContributions returns room contributors aggregated by sender UID.
func (s *PostgresContributionStore) ListTopContributions(ctx context.Context, roomID string, limit int) ([]biz.RoomContribution, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	roomID = strings.TrimSpace(roomID)
	if roomID == "" || limit <= 0 {
		return []biz.RoomContribution{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT sender_uid, SUM(total_cents)
		FROM billing.gift_ledgers
		WHERE room_id = $1
		GROUP BY sender_uid
		ORDER BY SUM(total_cents) DESC, sender_uid ASC
		LIMIT $2`,
		roomID,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("interact: query room contributions: %w", err)
	}
	defer rows.Close()
	entries := make([]biz.RoomContribution, 0)
	for rows.Next() {
		var entry biz.RoomContribution
		if err := rows.Scan(&entry.UserUID, &entry.TotalCents); err != nil {
			return nil, fmt.Errorf("interact: scan room contribution: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("interact: iterate room contributions: %w", err)
	}
	return entries, nil
}
