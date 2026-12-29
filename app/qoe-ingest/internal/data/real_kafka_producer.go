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

	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/segmentio/kafka-go"
)

// QoeMetricRow is the ClickHouse JSONEachRow row shape for qoe_player_metrics.
type QoeMetricRow struct {
	EventID         string `json:"event_id,omitempty"`
	PlayMs          int64  `json:"play_ms,omitempty"`
	Kind            string `json:"kind,omitempty"`
	EventTime       string `json:"event_time,omitempty"`
	SessionID       string `json:"session_id"`
	ResourceID      string `json:"resource_id"`
	UserUID         string `json:"user_uid"`
	CdnProvider     string `json:"cdn_provider"`
	Region          string `json:"region"`
	ISP             string `json:"isp"`
	PlayerKernel    string `json:"player_kernel"`
	Codec           string `json:"codec"`
	TTFFMs          uint64 `json:"ttff_ms"`
	StallCount      uint32 `json:"stall_count"`
	StallDurationMs uint64 `json:"stall_duration_ms"`
	ErrorCode       int32  `json:"error_code"`
	SwitchedCDN     uint8  `json:"switched_cdn"`
	TimestampMs     int64  `json:"timestamp_ms"`
}

// QoeMetricBatch is the JSON batch envelope published to Kafka.
type QoeMetricBatch struct {
	Events []QoeMetricRow `json:"events"`
}

// NewQoeMetricRowFromEvent converts a sanitized QoeEvent into a ClickHouse row.
func NewQoeMetricRowFromEvent(event *qoev1.QoeEvent) QoeMetricRow {
	if event == nil {
		return QoeMetricRow{}
	}
	timestampMs := event.GetTimestampMs()
	if timestampMs <= 0 {
		timestampMs = time.Now().UnixMilli()
	}
	ttff := event.GetTtffMs()
	if ttff < 0 {
		ttff = 0
	}
	stallCount := event.GetStallCount()
	if stallCount < 0 {
		stallCount = 0
	}
	stallDuration := event.GetStallDurationMs()
	if stallDuration < 0 {
		stallDuration = 0
	}
	errorCode := event.GetErrorCode()
	if errorCode < 0 {
		errorCode = 0
	}
	var switched uint8
	if event.GetSwitchedCdn() {
		switched = 1
	}
	row := QoeMetricRow{EventID: event.EventId, PlayMs: event.PlayMs, Kind: event.Kind,
		EventTime:       time.UnixMilli(timestampMs).UTC().Format("2006-01-02 15:04:05.000"),
		SessionID:       strings.TrimSpace(event.GetSessionId()),
		ResourceID:      strings.TrimSpace(event.GetResourceId()),
		UserUID:         strings.TrimSpace(event.GetUserUid()),
		CdnProvider:     strings.TrimSpace(event.GetCdnProvider()),
		Region:          strings.TrimSpace(event.GetRegion()),
		ISP:             strings.TrimSpace(event.GetIsp()),
		PlayerKernel:    strings.TrimSpace(event.GetPlayerKernel()),
		Codec:           strings.TrimSpace(event.GetCodec()),
		TTFFMs:          uint64(ttff),
		StallCount:      uint32(stallCount),
		StallDurationMs: uint64(stallDuration),
		ErrorCode:       errorCode,
		SwitchedCDN:     switched,
		TimestampMs:     timestampMs,
	}
	return row
}

// Normalize fills the ClickHouse event_time when absent.
func (r *QoeMetricRow) Normalize() {
	if r == nil {
		return
	}
	if r.TimestampMs <= 0 {
		r.TimestampMs = time.Now().UnixMilli()
	}
	if strings.TrimSpace(r.EventTime) == "" {
		r.EventTime = time.UnixMilli(r.TimestampMs).UTC().Format("2006-01-02 15:04:05.000")
	}
}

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

// RealKafkaBatchProducer publishes JSON QoE batches to Kafka.
type RealKafkaBatchProducer struct {
	brokers []string

	mu      sync.Mutex
	writers map[string]*kafka.Writer
	closed  bool
}

var _ biz.KafkaBatchProducer = (*RealKafkaBatchProducer)(nil)

// NewRealKafkaBatchProducer constructs a producer from KAFKA_BROKERS.
func NewRealKafkaBatchProducer() *RealKafkaBatchProducer {
	return NewRealKafkaBatchProducerWithBrokers(ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS")))
}

// NewRealKafkaBatchProducerWithBrokers constructs a producer with explicit brokers.
func NewRealKafkaBatchProducerWithBrokers(brokers []string) *RealKafkaBatchProducer {
	filtered := make([]string, 0, len(brokers))
	for _, b := range brokers {
		if b = strings.TrimSpace(b); b != "" {
			filtered = append(filtered, b)
		}
	}
	return &RealKafkaBatchProducer{brokers: filtered, writers: make(map[string]*kafka.Writer)}
}

func (p *RealKafkaBatchProducer) writer(topic string) (*kafka.Writer, error) {
	if p == nil || len(p.brokers) == 0 {
		return nil, errors.New("qoe: KAFKA_BROKERS is not configured")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("qoe: kafka producer is closed")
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

// ProduceQoeBatch serializes rows and publishes one JSON batch message.
func (p *RealKafkaBatchProducer) ProduceQoeBatch(ctx context.Context, topic string, events []*qoev1.QoeEvent) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	} else {
		ctx = context.Background()
	}
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return fmt.Errorf("qoe: kafka topic is required")
	}
	rows := make([]QoeMetricRow, 0, len(events))
	for _, event := range events {
		if event == nil {
			continue
		}
		row := NewQoeMetricRowFromEvent(event)
		row.Normalize()
		rows = append(rows, row)
	}
	payload, err := json.Marshal(QoeMetricBatch{Events: rows})
	if err != nil {
		return fmt.Errorf("qoe: marshal kafka batch: %w", err)
	}
	w, err := p.writer(topic)
	if err != nil {
		return err
	}
	if err := w.WriteMessages(ctx, kafka.Message{
		Key:   []byte(topic),
		Value: payload,
		Time:  time.Now(),
	}); err != nil {
		return fmt.Errorf("qoe: kafka produce %s: %w", topic, err)
	}
	return nil
}

// Close releases all Kafka writers.
func (p *RealKafkaBatchProducer) Close() error {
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
