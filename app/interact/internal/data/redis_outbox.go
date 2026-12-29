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
	"github.com/redis/go-redis/v9"
)

const (
	defaultOutboxGroup      = "interact-gift-outbox"
	defaultOutboxMinIdle    = 5 * time.Second
)

var _ biz.OutboxWalletEngine = (*RedisWalletEngine)(nil)

// DeductGiftWithOutbox atomically deducts from Redis wallet, writes the
// idempotency key and enqueues a Redis Stream outbox message in one Lua eval.
func (e *RedisWalletEngine) DeductGiftWithOutbox(ctx context.Context, event biz.GiftLedgerEvent, broadcastPayload string) (biz.DeductResult, string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return biz.DeductResult{}, "", err
		}
	} else {
		ctx = context.Background()
	}
	if event.SenderUID == "" || event.IdempotencyKey == "" || event.LedgerID == "" {
		return biz.DeductResult{}, "", fmt.Errorf("interact: sender uid, idempotency key and ledger id are required")
	}
	if event.TotalCents <= 0 || event.TotalCents > biz.MaxWalletAmountCents {
		return biz.DeductResult{}, "", fmt.Errorf("interact: total cents out of range")
	}
	if e == nil {
		return biz.DeductResult{}, "", errors.New("interact: redis wallet engine is nil")
	}
	if e.initErr != nil {
		return biz.DeductResult{}, "", e.initErr
	}
	if e.client == nil {
		return biz.DeductResult{}, "", errors.New("interact: REDIS_ADDR is not configured")
	}
	if err := e.Initialize(ctx); err != nil {
		return biz.DeductResult{}, "", err
	}
	eventBytes, err := json.Marshal(event)
	if err != nil {
		return biz.DeductResult{}, "", fmt.Errorf("interact: marshal outbox event: %w", err)
	}
	ttl := e.ttl
	if ttl <= 0 {
		ttl = DefaultIdempotencyTTL
	}
	raw, err := e.client.Eval(ctx, DeductGiftOutboxLuaScript,
		[]string{WalletKeyPrefix + event.SenderUID, GiftIdemKeyPrefix + event.IdempotencyKey, GiftOutboxStreamKey},
		event.TotalCents, event.LedgerID, int(ttl.Seconds()), string(eventBytes), broadcastPayload,
	).Result()
	if err != nil {
		return biz.DeductResult{}, "", fmt.Errorf("interact: redis deduct gift with outbox: %w", err)
	}
	return ParseDeductOutboxLuaResult(raw)
}

// ParseDeductOutboxLuaResult normalizes the 4-element Lua reply into DeductResult + stream entry ID.
func ParseDeductOutboxLuaResult(raw any) (biz.DeductResult, string, error) {
	values, ok := raw.([]any)
	if !ok || len(values) < 4 {
		return biz.DeductResult{}, "", fmt.Errorf("interact: unexpected outbox lua result %T %v", raw, raw)
	}
	res, err := ParseDeductLuaResult(values[:3])
	if err != nil {
		return biz.DeductResult{}, "", err
	}
	entryID := ""
	if values[3] != nil {
		switch v := values[3].(type) {
		case string:
			entryID = v
		case []byte:
			entryID = string(v)
		default:
			entryID = fmt.Sprint(v)
		}
	}
	return res, entryID, nil
}

// RedisGiftOutboxStore consumes and acknowledges gift outbox records from the
// Redis Stream "interact:gift:outbox" via a durable Consumer Group.
type RedisGiftOutboxStore struct {
	client   *redis.Client
	stream   string
	group    string
	consumer string
	minIdle  time.Duration

	mu          sync.Mutex
	groupReady  bool
}

var _ biz.GiftOutboxStore = (*RedisGiftOutboxStore)(nil)

// NewRedisGiftOutboxStore constructs a Redis Stream-backed GiftOutboxStore.
func NewRedisGiftOutboxStore(client *redis.Client, consumer string) *RedisGiftOutboxStore {
	consumer = strings.TrimSpace(consumer)
	if consumer == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "interact"
		}
		consumer = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	return &RedisGiftOutboxStore{
		client:   client,
		stream:   GiftOutboxStreamKey,
		group:    defaultOutboxGroup,
		consumer: consumer,
		minIdle:  defaultOutboxMinIdle,
	}
}

func (s *RedisGiftOutboxStore) ensureGroup(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupReady {
		return nil
	}
	err := s.client.XGroupCreateMkStream(ctx, s.stream, s.group, "0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		return fmt.Errorf("interact: create outbox consumer group: %w", err)
	}
	s.groupReady = true
	return nil
}

// ClaimPending reclaims idle unacked entries (from crashed pods) and reads new
// entries from the Redis Stream consumer group.
func (s *RedisGiftOutboxStore) ClaimPending(ctx context.Context, limit int) ([]biz.GiftOutboxEntry, error) {
	if s == nil || s.client == nil {
		return nil, errors.New("interact: redis outbox client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 64
	}
	if err := s.ensureGroup(ctx); err != nil {
		return nil, err
	}

	var rawMsgs []redis.XMessage
	if claimed, _, err := s.client.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream:   s.stream,
		Group:    s.group,
		Consumer: s.consumer,
		MinIdle:  s.minIdle,
		Start:    "0-0",
		Count:    int64(limit),
	}).Result(); err == nil && len(claimed) > 0 {
		rawMsgs = append(rawMsgs, claimed...)
	}

	remaining := limit - len(rawMsgs)
	if remaining > 0 {
		streams, err := s.client.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    s.group,
			Consumer: s.consumer,
			Streams:  []string{s.stream, ">"},
			Count:    int64(remaining),
			Block:    10 * time.Millisecond,
		}).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return nil, fmt.Errorf("interact: read gift outbox stream: %w", err)
		}
		for _, st := range streams {
			rawMsgs = append(rawMsgs, st.Messages...)
		}
	}

	entries := make([]biz.GiftOutboxEntry, 0, len(rawMsgs))
	for _, msg := range rawMsgs {
		rawEvent, _ := msg.Values["event"].(string)
		if rawEvent == "" {
			continue
		}
		var ev biz.GiftLedgerEvent
		if err := json.Unmarshal([]byte(rawEvent), &ev); err != nil {
			continue
		}
		broadcast, _ := msg.Values["broadcast"].(string)
		entries = append(entries, biz.GiftOutboxEntry{
			ID:               msg.ID,
			Event:            ev,
			BroadcastPayload: broadcast,
		})
	}
	return entries, nil
}

// Ack acknowledges and trims one delivered outbox stream entry.
func (s *RedisGiftOutboxStore) Ack(ctx context.Context, entryID string) error {
	if s == nil || s.client == nil || strings.TrimSpace(entryID) == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.ensureGroup(ctx); err != nil {
		return err
	}
	if err := s.client.XAck(ctx, s.stream, s.group, entryID).Err(); err != nil {
		return fmt.Errorf("interact: xack gift outbox %s: %w", entryID, err)
	}
	_ = s.client.XDel(ctx, s.stream, entryID).Err()
	return nil
}

// PendingCount returns the current stream length for monitoring/tests.
func (s *RedisGiftOutboxStore) PendingCount(ctx context.Context) (int, error) {
	if s == nil || s.client == nil {
		return 0, errors.New("interact: redis outbox client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	n, err := s.client.XLen(ctx, s.stream).Result()
	return int(n), err
}
