package biz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

const (
	defaultOutboxPollInterval = 200 * time.Millisecond
	defaultOutboxBatchSize    = 64
)

// GiftOutboxEntry represents one durably queued gift side-effect record written
// atomically alongside wallet deduction.
type GiftOutboxEntry struct {
	ID               string
	Event            GiftLedgerEvent
	BroadcastPayload string
	CreatedAt        time.Time
}

// OutboxWalletEngine is an optional WalletEngine extension that atomically
// writes an outbox record inside the same transaction / Lua script as the
// wallet deduction and idempotency key.
type OutboxWalletEngine interface {
	DeductGiftWithOutbox(ctx context.Context, event GiftLedgerEvent, broadcastPayload string) (DeductResult, string, error)
}

// GiftOutboxStore manages durable pending gift side-effect records.
type GiftOutboxStore interface {
	ClaimPending(ctx context.Context, limit int) ([]GiftOutboxEntry, error)
	Ack(ctx context.Context, entryID string) error
	PendingCount(ctx context.Context) (int, error)
}

// GiftOutboxRelay implements Kratos transport.Server to asynchronously flush
// pending gift outbox records to Kafka, contributions and Centrifugo until
// durably delivered and acknowledged.
type GiftOutboxRelay struct {
	store         GiftOutboxStore
	kafka         KafkaProducer
	publisher     centrifugo.Publisher
	contributions ContributionStore
	interval      time.Duration
	batchSize     int
	logger        *slog.Logger

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
}

var _ transport.Server = (*GiftOutboxRelay)(nil)

// NewGiftOutboxRelay constructs a GiftOutboxRelay.
func NewGiftOutboxRelay(
	store GiftOutboxStore,
	kafka KafkaProducer,
	publisher centrifugo.Publisher,
	contributions ContributionStore,
) *GiftOutboxRelay {
	return &GiftOutboxRelay{
		store:         store,
		kafka:         kafka,
		publisher:     publisher,
		contributions: contributions,
		interval:      defaultOutboxPollInterval,
		batchSize:     defaultOutboxBatchSize,
		logger:        slog.Default(),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
}

// WithInterval overrides the polling cadence (useful in unit tests).
func (r *GiftOutboxRelay) WithInterval(d time.Duration) *GiftOutboxRelay {
	if d > 0 {
		r.interval = d
	}
	return r
}

// FlushOnce claims up to batchSize pending entries and delivers each entry to
// Kafka (required for ack) plus best-effort contribution/broadcast sinks.
func (r *GiftOutboxRelay) FlushOnce(ctx context.Context) (int, error) {
	if r == nil || r.store == nil || r.kafka == nil {
		return 0, errors.New("interact: outbox relay store and kafka producer are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	entries, err := r.store.ClaimPending(ctx, r.batchSize)
	if err != nil {
		return 0, err
	}
	flushed := 0
	var firstErr error
	for _, entry := range entries {
		if err := r.deliverEntry(ctx, entry); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := r.store.Ack(ctx, entry.ID); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("interact: ack gift outbox %s: %w", entry.ID, err)
			}
			continue
		}
		flushed++
	}
	return flushed, firstErr
}

func (r *GiftOutboxRelay) deliverEntry(ctx context.Context, entry GiftOutboxEntry) error {
	if err := r.kafka.ProduceGiftLedger(ctx, entry.Event); err != nil {
		return fmt.Errorf("interact: outbox produce kafka %s: %w", entry.Event.LedgerID, err)
	}
	if r.contributions != nil {
		if err := r.contributions.RecordGift(ctx, entry.Event); err != nil && r.logger != nil {
			r.logger.Warn("gift outbox contribution replay failed", "ledger_id", entry.Event.LedgerID, "error", err)
		}
	}
	if r.publisher != nil && entry.BroadcastPayload != "" {
		if err := r.publisher.Publish(ctx, centrifugo.GiftChannel(entry.Event.RoomID), entry.BroadcastPayload); err != nil && r.logger != nil {
			r.logger.Warn("gift outbox broadcast replay failed", "ledger_id", entry.Event.LedgerID, "error", err)
		}
	}
	return nil
}

// Start runs the relay loop until Stop is called or ctx is cancelled.
func (r *GiftOutboxRelay) Start(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	defer close(r.doneCh)
	interval := r.interval
	if interval <= 0 {
		interval = defaultOutboxPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if _, err := r.FlushOnce(ctx); err != nil && ctx.Err() == nil && r.logger != nil {
			r.logger.Warn("gift outbox flush error", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-r.stopCh:
			flushCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = r.FlushOnce(flushCtx)
			cancel()
			return nil
		case <-ticker.C:
		}
	}
}

// Stop signals the relay to flush residual records and exit gracefully.
func (r *GiftOutboxRelay) Stop(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})
	select {
	case <-r.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
