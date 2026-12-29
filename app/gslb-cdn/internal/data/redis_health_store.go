package data

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
	"github.com/redis/go-redis/v9"
)

const (
	defaultGslbHealthHashKey       = "gslb:health:states"
	defaultGslbHealthVersionKey    = "gslb:health:version"
	defaultGslbHealthNotifyChannel = "gslb:health:invalidate"
	redisHealthOpTimeout           = 2 * time.Second
)

// SharedGslbHealthBackend abstracts Redis Hash + Version + Pub/Sub operations
// so both live *redis.Client and deterministic 3-replica tests share one path.
type SharedGslbHealthBackend interface {
	HSetState(ctx context.Context, field string, payload []byte) (version int64, err error)
	HGetState(ctx context.Context, field string) ([]byte, bool, error)
	HGetAllStates(ctx context.Context) (map[string][]byte, error)
	PublishInvalidate(ctx context.Context, version int64) error
	SubscribeInvalidate(ctx context.Context, onInvalidate func(version int64)) (cancel func())
}

type goRedisGslbHealthBackend struct {
	client     *redis.Client
	hashKey    string
	versionKey string
	channel    string
}

func (b *goRedisGslbHealthBackend) HSetState(ctx context.Context, field string, payload []byte) (int64, error) {
	pipe := b.client.Pipeline()
	pipe.HSet(ctx, b.hashKey, field, payload)
	verCmd := pipe.Incr(ctx, b.versionKey)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	return verCmd.Val(), nil
}

func (b *goRedisGslbHealthBackend) HGetState(ctx context.Context, field string) ([]byte, bool, error) {
	val, err := b.client.HGet(ctx, b.hashKey, field).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return val, true, nil
}

func (b *goRedisGslbHealthBackend) HGetAllStates(ctx context.Context) (map[string][]byte, error) {
	raw, err := b.client.HGetAll(ctx, b.hashKey).Result()
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(raw))
	for k, v := range raw {
		out[k] = []byte(v)
	}
	return out, nil
}

func (b *goRedisGslbHealthBackend) PublishInvalidate(ctx context.Context, version int64) error {
	return b.client.Publish(ctx, b.channel, strconv.FormatInt(version, 10)).Err()
}

func (b *goRedisGslbHealthBackend) SubscribeInvalidate(ctx context.Context, onInvalidate func(version int64)) func() {
	subCtx, cancel := context.WithCancel(ctx)
	ps := b.client.Subscribe(subCtx, b.channel)
	go func() {
		defer func() { _ = ps.Close() }()
		ch := ps.Channel()
		for {
			select {
			case <-subCtx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				ver, _ := strconv.ParseInt(strings.TrimSpace(msg.Payload), 10, 64)
				onInvalidate(ver)
			}
		}
	}()
	return cancel
}

// RedisGslbHealthStore synchronizes GSLB provider/region health across replicas
// via Redis Hash + monotonic version + Pub/Sub cache invalidation (DT-015).
type RedisGslbHealthStore struct {
	backend   SharedGslbHealthBackend
	cancelSub func()

	mu           sync.RWMutex
	localVersion int64
	states       map[string]biz.HealthEvent
	events       []biz.HealthEvent
}

var _ biz.HealthStateStore = (*RedisGslbHealthStore)(nil)

// NewRedisGslbHealthStore creates a live Redis-backed health store.
func NewRedisGslbHealthStore(client *redis.Client) (*RedisGslbHealthStore, error) {
	if client == nil {
		return nil, errors.New("gslb: redis client is required")
	}
	backend := &goRedisGslbHealthBackend{
		client:     client,
		hashKey:    defaultGslbHealthHashKey,
		versionKey: defaultGslbHealthVersionKey,
		channel:    defaultGslbHealthNotifyChannel,
	}
	return NewRedisGslbHealthStoreWithBackend(backend), nil
}

// NewRedisGslbHealthStoreWithBackend creates a store over a custom backend.
func NewRedisGslbHealthStoreWithBackend(backend SharedGslbHealthBackend) *RedisGslbHealthStore {
	s := &RedisGslbHealthStore{
		backend: backend,
		states:  make(map[string]biz.HealthEvent),
		events:  make([]biz.HealthEvent, 0),
	}
	_ = s.Refresh(context.Background())
	if backend != nil {
		s.cancelSub = backend.SubscribeInvalidate(context.Background(), func(version int64) {
			s.mu.RLock()
			stale := version == 0 || version > s.localVersion
			s.mu.RUnlock()
			if stale {
				_ = s.Refresh(context.Background())
			}
		})
	}
	return s
}

// Close cancels the Pub/Sub invalidation listener.
func (s *RedisGslbHealthStore) Close() {
	if s != nil && s.cancelSub != nil {
		s.cancelSub()
		s.cancelSub = nil
	}
}

// Refresh reloads the full health snapshot from the shared Redis hash.
func (s *RedisGslbHealthStore) Refresh(ctx context.Context) error {
	if s == nil || s.backend == nil {
		return nil
	}
	opCtx, cancel := context.WithTimeout(ctx, redisHealthOpTimeout)
	defer cancel()
	rawMap, err := s.backend.HGetAllStates(opCtx)
	if err != nil {
		return fmt.Errorf("gslb: refresh redis health states: %w", err)
	}
	next := make(map[string]biz.HealthEvent, len(rawMap))
	var maxVer int64
	for k, payload := range rawMap {
		var evt biz.HealthEvent
		if err := json.Unmarshal(payload, &evt); err != nil {
			continue
		}
		next[k] = evt
		if evt.Version > maxVer {
			maxVer = evt.Version
		}
	}
	s.mu.Lock()
	s.states = next
	if maxVer > s.localVersion {
		s.localVersion = maxVer
	}
	s.mu.Unlock()
	return nil
}

// RecordHealthEvent writes the updated state to Redis, bumps the monotonic
// version, and broadcasts invalidation to sibling pods.
func (s *RedisGslbHealthStore) RecordHealthEvent(event biz.HealthEvent) {
	if s == nil {
		return
	}
	region := strings.TrimSpace(event.Region)
	if region == "" {
		region = "*"
	}
	event.Region = region
	key := healthKey(event.Provider, region)

	if s.backend != nil {
		ctx, cancel := context.WithTimeout(context.Background(), redisHealthOpTimeout)
		defer cancel()
		if payload, err := json.Marshal(event); err == nil {
			if ver, err := s.backend.HSetState(ctx, key, payload); err == nil {
				event.Version = ver
				// Re-store payload with authoritative version if needed.
				if updatedPayload, err := json.Marshal(event); err == nil {
					_, _ = s.backend.HSetState(ctx, key, updatedPayload)
				}
				_ = s.backend.PublishInvalidate(ctx, ver)
			}
		}
	}

	s.mu.Lock()
	if s.states == nil {
		s.states = make(map[string]biz.HealthEvent)
	}
	s.states[key] = event
	if event.Version > s.localVersion {
		s.localVersion = event.Version
	}
	s.events = append(s.events, event)
	s.mu.Unlock()
}

// GetHealthState returns the latest health event from local cache (falling back
// to direct Redis HGET on miss to guarantee read-your-writes across pods).
func (s *RedisGslbHealthStore) GetHealthState(provider, region string) (biz.HealthEvent, bool) {
	if s == nil {
		return biz.HealthEvent{}, false
	}
	key := healthKey(provider, region)
	s.mu.RLock()
	evt, ok := s.states[key]
	s.mu.RUnlock()
	if ok {
		return evt, true
	}
	if s.backend == nil {
		return biz.HealthEvent{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisHealthOpTimeout)
	defer cancel()
	payload, found, err := s.backend.HGetState(ctx, key)
	if err != nil || !found {
		return biz.HealthEvent{}, false
	}
	var decoded biz.HealthEvent
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return biz.HealthEvent{}, false
	}
	s.mu.Lock()
	s.states[key] = decoded
	s.mu.Unlock()
	return decoded, true
}

// ListHealthEvents returns recorded health events observed by this store.
func (s *RedisGslbHealthStore) ListHealthEvents() []biz.HealthEvent {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]biz.HealthEvent, len(s.events))
	copy(out, s.events)
	return out
}
