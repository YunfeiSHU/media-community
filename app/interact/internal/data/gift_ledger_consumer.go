package data

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/segmentio/kafka-go"
)

// GiftLedgerConsumer consumes Kafka topic "interact.gift.ledger" and persists
// idempotent ledger rows plus billing.wallets synchronization into PostgreSQL.
type GiftLedgerConsumer struct {
	reader *kafka.Reader
	pool   *pgxpool.Pool
	group  string
	logger *slog.Logger

	closeOnce sync.Once
	closeDone chan struct{}
	closeErr  error
	stopCh    chan struct{}
}

// NewGiftLedgerConsumer constructs a consumer with explicit dependencies.
func NewGiftLedgerConsumer(pool *pgxpool.Pool, brokers []string, groupID string) *GiftLedgerConsumer {
	if strings.TrimSpace(groupID) == "" {
		groupID = "interact-billing"
	}
	filtered := make([]string, 0, len(brokers))
	for _, b := range brokers {
		if b = strings.TrimSpace(b); b != "" {
			filtered = append(filtered, b)
		}
	}
	return &GiftLedgerConsumer{
		reader: kafka.NewReader(kafka.ReaderConfig{
			Brokers:        filtered,
			GroupID:        groupID,
			Topic:          GiftLedgerTopic,
			MinBytes:       1,
			MaxBytes:       10 << 20,
			MaxWait:        500 * time.Millisecond,
			StartOffset:    kafka.FirstOffset,
			CommitInterval: 0,
		}),
		pool:      pool,
		group:     groupID,
		logger:    slog.Default(),
		closeDone: make(chan struct{}),
		stopCh:    make(chan struct{}),
	}
}

// NewGiftLedgerConsumerFromEnv constructs a consumer from env configuration.
func NewGiftLedgerConsumerFromEnv(pool *pgxpool.Pool) *GiftLedgerConsumer {
	groupID := strings.TrimSpace(os.Getenv("KAFKA_CONSUMER_GROUP"))
	if groupID == "" {
		groupID = "interact-billing"
	}
	return NewGiftLedgerConsumer(pool, ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS")), groupID)
}

// DecodeGiftLedgerEvent parses and validates one Kafka JSON message.
func DecodeGiftLedgerEvent(payload []byte) (biz.GiftLedgerEvent, error) {
	var event biz.GiftLedgerEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return biz.GiftLedgerEvent{}, fmt.Errorf("interact: decode gift ledger event: %w", err)
	}
	if err := ValidateGiftLedgerEvent(event); err != nil {
		return biz.GiftLedgerEvent{}, err
	}
	return event, nil
}

// ProcessGiftLedgerEvent writes the ledger row (ON CONFLICT DO NOTHING) and
// synchronizes billing.wallets in a single PostgreSQL transaction.
func ProcessGiftLedgerEvent(ctx context.Context, pool *pgxpool.Pool, event biz.GiftLedgerEvent) error {
	if pool == nil {
		return errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("interact: begin gift ledger tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO billing.gift_ledgers (
			ledger_id, idempotency_key, room_id, sender_uid, receiver_uid,
			gift_id, quantity, total_cents, unit_price_cents, catalog_version
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		event.LedgerID,
		event.IdempotencyKey,
		event.RoomID,
		event.SenderUID,
		event.ReceiverUID,
		event.GiftID,
		event.Quantity,
		event.TotalCents,
		event.UnitPriceCents,
		event.CatalogVersion,
	)
	if err != nil {
		return fmt.Errorf("interact: insert gift ledger: %w", err)
	}
	if tag.RowsAffected() > 0 && event.TotalCents > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE billing.wallets
			SET balance_cents = balance_cents - $2, updated_at = NOW()
			WHERE user_uid = $1 AND balance_cents >= $2`,
			event.SenderUID, event.TotalCents,
		); err != nil {
			return fmt.Errorf("interact: debit sender wallet: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO billing.wallets (user_uid, balance_cents)
			VALUES ($1, $2)
			ON CONFLICT (user_uid) DO UPDATE
			SET balance_cents = billing.wallets.balance_cents + EXCLUDED.balance_cents,
				updated_at = NOW()`,
			event.ReceiverUID, event.TotalCents,
		); err != nil {
			return fmt.Errorf("interact: credit receiver wallet: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("interact: commit gift ledger tx: %w", err)
	}
	return nil
}

func (c *GiftLedgerConsumer) stopped() bool {
	if c.stopCh == nil {
		return false
	}
	select {
	case <-c.stopCh:
		return true
	default:
		return false
	}
}

// Start implements Kratos transport.Server and consumes until ctx is done.
func (c *GiftLedgerConsumer) Start(ctx context.Context) error {
	if c == nil || c.reader == nil {
		return errors.New("interact: gift ledger consumer is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("gift ledger consumer started", "topic", GiftLedgerTopic, "group", c.group)
	backoff := 200 * time.Millisecond
	for {
		if c.stopped() {
			return nil
		}
		msg, err := c.reader.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil || c.stopped() {
				return nil
			}
			logger.Warn("gift ledger kafka fetch failed", "error", err)
			if !sleepContext(ctx, backoff) {
				return nil
			}
			continue
		}
		event, err := DecodeGiftLedgerEvent(msg.Value)
		if err == nil {
			err = ProcessGiftLedgerEvent(ctx, c.pool, event)
		}
		if err != nil {
			logger.Warn("gift ledger message failed", "error", err)
			if !sleepContext(ctx, backoff) {
				return nil
			}
			continue
		}
		if err := c.reader.CommitMessages(ctx, msg); err != nil && ctx.Err() == nil {
			logger.Warn("gift ledger commit failed", "error", err)
		}
		backoff = 200 * time.Millisecond
	}
}

// Stop implements Kratos transport.Server.
func (c *GiftLedgerConsumer) Stop(ctx context.Context) error {
	if c == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.closeOnce.Do(func() {
		if c.stopCh != nil {
			close(c.stopCh)
		}
		go func() {
			if c.reader != nil {
				c.closeErr = c.reader.Close()
			}
			close(c.closeDone)
		}()
	})
	select {
	case <-c.closeDone:
		return c.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
