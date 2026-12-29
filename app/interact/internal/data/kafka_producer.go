package data

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
	"github.com/segmentio/kafka-go"
)

// ParseKafkaBrokers splits a comma-separated KAFKA_BROKERS value.
func ParseKafkaBrokers(raw string) []string {
	var brokers []string
	for _, part := range strings.Split(raw, ",") {
		if b := strings.TrimSpace(part); b != "" {
			brokers = append(brokers, b)
		}
	}
	return brokers
}

// RealKafkaProducer publishes gift ledger events to Kafka topic
// "interact.gift.ledger" using segmentio/kafka-go with acks=all.
type RealKafkaProducer struct {
	brokers []string

	mu      sync.Mutex
	writers map[string]*kafka.Writer
	closed  bool
}

var _ biz.KafkaProducer = (*RealKafkaProducer)(nil)

// NewRealKafkaProducer constructs a producer from KAFKA_BROKERS.
func NewRealKafkaProducer() *RealKafkaProducer {
	return NewRealKafkaProducerWithBrokers(ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS")))
}

// NewRealKafkaProducerWithBrokers constructs a producer for explicit brokers.
func NewRealKafkaProducerWithBrokers(brokers []string) *RealKafkaProducer {
	filtered := make([]string, 0, len(brokers))
	for _, b := range brokers {
		if b = strings.TrimSpace(b); b != "" {
			filtered = append(filtered, b)
		}
	}
	return &RealKafkaProducer{brokers: filtered, writers: make(map[string]*kafka.Writer)}
}

func (p *RealKafkaProducer) writer(topic string) (*kafka.Writer, error) {
	if p == nil || len(p.brokers) == 0 {
		return nil, errors.New("interact: KAFKA_BROKERS is not configured")
	}
	if strings.TrimSpace(topic) == "" {
		topic = GiftLedgerTopic
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("interact: kafka producer is closed")
	}
	if p.writers == nil {
		p.writers = make(map[string]*kafka.Writer)
	}
	if w, ok := p.writers[topic]; ok {
		return w, nil
	}
	w := &kafka.Writer{
		Addr:         kafka.TCP(p.brokers...),
		Topic:        topic,
		Balancer:     &kafka.LeastBytes{},
		RequiredAcks: kafka.RequireAll,
		MaxAttempts:  3,
		BatchTimeout: 10 * time.Millisecond,
		WriteTimeout: 10 * time.Second,
		ReadTimeout:  10 * time.Second,
	}
	p.writers[topic] = w
	return w, nil
}

// ProduceGiftLedger serializes and writes one real Kafka ledger message.
func (p *RealKafkaProducer) ProduceGiftLedger(ctx context.Context, event biz.GiftLedgerEvent) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	} else {
		ctx = context.Background()
	}
	if err := ValidateGiftLedgerEvent(event); err != nil {
		return err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("interact: marshal gift ledger event: %w", err)
	}
	w, err := p.writer(GiftLedgerTopic)
	if err != nil {
		return err
	}
	msg := kafka.Message{
		Key:   []byte(event.LedgerID),
		Value: payload,
		Time:  time.Now(),
	}
	if err := w.WriteMessages(ctx, msg); err != nil {
		middleware.RecordKafkaPublishError(GiftLedgerTopic)
		return fmt.Errorf("interact: kafka produce %s: %w", GiftLedgerTopic, err)
	}
	return nil
}

// ValidateGiftLedgerEvent checks required fields shared by producer and consumer.
func ValidateGiftLedgerEvent(event biz.GiftLedgerEvent) error {
	if strings.TrimSpace(event.LedgerID) == "" || strings.TrimSpace(event.IdempotencyKey) == "" {
		return fmt.Errorf("interact: ledger_id and idempotency_key are required")
	}
	if strings.TrimSpace(event.SenderUID) == "" || strings.TrimSpace(event.ReceiverUID) == "" {
		return fmt.Errorf("interact: sender_uid and receiver_uid are required")
	}
	if event.Quantity <= 0 {
		return fmt.Errorf("interact: quantity must be positive")
	}
	if event.TotalCents < 0 {
		return fmt.Errorf("interact: total_cents must be non-negative")
	}
	return nil
}

// Close releases all Kafka writers.
func (p *RealKafkaProducer) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	writers := p.writers
	p.writers = nil
	p.mu.Unlock()
	var errs []error
	for _, w := range writers {
		if err := w.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
