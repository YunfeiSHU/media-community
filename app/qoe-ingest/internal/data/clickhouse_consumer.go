package data

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/segmentio/kafka-go"
)

const clickHouseInsertQuery = "INSERT INTO qoe_player_metrics FORMAT JSONEachRow"

// QoeInsertURL builds the ClickHouse HTTP insert URL with the exact encoded query.
func QoeInsertURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return base + "/?query=INSERT%20INTO%20qoe_player_metrics%20FORMAT%20JSONEachRow"
}

// BuildQoeJSONEachRow serializes rows as newline-delimited JSONEachRow payload.
func BuildQoeJSONEachRow(rows []QoeMetricRow) ([]byte, error) {
	var buf bytes.Buffer
	for i := range rows {
		row := rows[i]
		row.Normalize()
		encoded, err := json.Marshal(row)
		if err != nil {
			return nil, fmt.Errorf("qoe: marshal clickhouse row: %w", err)
		}
		buf.Write(encoded)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// DecodeQoeMetricBatch accepts {"events":[...]}, a bare JSON array, or a single row.
func DecodeQoeMetricBatch(payload []byte) ([]QoeMetricRow, error) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var rows []QoeMetricRow
		if err := json.Unmarshal(trimmed, &rows); err != nil {
			return nil, fmt.Errorf("qoe: decode row array: %w", err)
		}
		return filterValidRows(rows), nil
	}
	var envelope QoeMetricBatch
	if err := json.Unmarshal(trimmed, &envelope); err == nil && envelope.Events != nil {
		return filterValidRows(envelope.Events), nil
	}
	var single QoeMetricRow
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return nil, fmt.Errorf("qoe: decode metric batch: %w", err)
	}
	return filterValidRows([]QoeMetricRow{single}), nil
}

func filterValidRows(rows []QoeMetricRow) []QoeMetricRow {
	out := make([]QoeMetricRow, 0, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(row.ResourceID) == "" || strings.TrimSpace(row.CdnProvider) == "" {
			continue
		}
		out = append(out, row)
	}
	return out
}

// ClickHouseQoeConsumer consumes qoe.player.metrics and inserts rows into
// ClickHouse through its HTTP interface.
type ClickHouseQoeConsumer struct {
	reader interface {
		FetchMessage(context.Context) (kafka.Message, error)
		CommitMessages(context.Context, ...kafka.Message) error
		Close() error
	}
	baseURL   string
	insertURL string
	user      string
	password  string
	client    *http.Client
	group     string
	logger    *slog.Logger

	closeOnce sync.Once
	stopCh    chan struct{}
}

// NewClickHouseQoeConsumer constructs a consumer with explicit dependencies.
func NewClickHouseQoeConsumer(clickHouseURL string, brokers []string, groupID string) (*ClickHouseQoeConsumer, error) {
	base := strings.TrimRight(strings.TrimSpace(clickHouseURL), "/")
	if base == "" {
		return nil, errors.New("qoe: CLICKHOUSE_HTTP_URL is required")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	if strings.TrimSpace(groupID) == "" {
		groupID = "qoe-clickhouse"
	}
	filtered := make([]string, 0, len(brokers))
	for _, b := range brokers {
		if b = strings.TrimSpace(b); b != "" {
			filtered = append(filtered, b)
		}
	}
	return &ClickHouseQoeConsumer{
		reader: kafka.NewReader(kafka.ReaderConfig{
			Brokers:        filtered,
			GroupID:        groupID,
			Topic:          biz.QoeMetricsTopic,
			MinBytes:       1,
			MaxBytes:       10 << 20,
			MaxWait:        500 * time.Millisecond,
			StartOffset:    kafka.FirstOffset,
			CommitInterval: 0,
		}),
		baseURL:   base,
		insertURL: QoeInsertURL(base),
		user:      strings.TrimSpace(os.Getenv("CLICKHOUSE_USER")),
		password:  strings.TrimSpace(os.Getenv("CLICKHOUSE_PASSWORD")),
		client:    &http.Client{Timeout: 15 * time.Second},
		group:     groupID,
		logger:    slog.Default(),
		stopCh:    make(chan struct{}),
	}, nil
}

// NewClickHouseQoeConsumerFromEnv constructs a consumer from env configuration.
func NewClickHouseQoeConsumerFromEnv() (*ClickHouseQoeConsumer, error) {
	groupID := strings.TrimSpace(os.Getenv("KAFKA_CONSUMER_GROUP"))
	if groupID == "" {
		groupID = "qoe-clickhouse"
	}
	return NewClickHouseQoeConsumer(
		os.Getenv("CLICKHOUSE_HTTP_URL"),
		ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS")),
		groupID,
	)
}

// WriteRows inserts rows using HTTP POST /?query=INSERT%20INTO%20qoe_player_metrics%20FORMAT%20JSONEachRow.
func (c *ClickHouseQoeConsumer) WriteRows(ctx context.Context, rows []QoeMetricRow) error {
	if c == nil {
		return errors.New("qoe: clickhouse consumer is nil")
	}
	if len(rows) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := BuildQoeJSONEachRow(rows)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.insertURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	client := c.client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("qoe: clickhouse insert: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("qoe: clickhouse insert failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// InsertQoeBatch decodes a Kafka payload and writes all valid rows to ClickHouse.
func (c *ClickHouseQoeConsumer) InsertQoeBatch(ctx context.Context, payload []byte) (int, error) {
	rows, err := DecodeQoeMetricBatch(payload)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	if err := c.WriteRows(ctx, rows); err != nil {
		return 0, err
	}
	return len(rows), nil
}

func (c *ClickHouseQoeConsumer) stopped() bool {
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
func (c *ClickHouseQoeConsumer) Start(ctx context.Context) error {
	if c == nil || c.reader == nil {
		return errors.New("qoe: clickhouse consumer is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("clickhouse qoe consumer started", "topic", biz.QoeMetricsTopic, "group", c.group, "clickhouse", c.baseURL)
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
			logger.Warn("qoe kafka fetch failed", "error", err)
			if !sleepQoeContext(ctx, backoff) {
				return nil
			}
			continue
		}
		// Never advance this reader over an unpersisted offset.
		for !c.stopped() {
			if _, err := c.InsertQoeBatch(ctx, msg.Value); err == nil {
				break
			} else {
				logger.Warn("qoe insert blocked", "partition", msg.Partition, "offset", msg.Offset, "error", err)
			}
			if !sleepQoeContext(ctx, backoff) {
				return nil
			}
			backoff = min(5*time.Second, 2*backoff)
		}
		if c.stopped() || ctx.Err() != nil {
			return nil
		}
		if err := c.reader.CommitMessages(ctx, msg); err != nil && ctx.Err() == nil {
			logger.Warn("qoe kafka commit failed", "error", err)
		}
		backoff = 200 * time.Millisecond
	}
}

// Stop implements Kratos transport.Server.
func (c *ClickHouseQoeConsumer) Stop(ctx context.Context) error {
	if c == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var closeErr error
	c.closeOnce.Do(func() {
		if c.stopCh != nil {
			close(c.stopCh)
		}
		if c.reader != nil {
			closeErr = c.reader.Close()
		}
	})
	return closeErr
}

func sleepQoeContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
