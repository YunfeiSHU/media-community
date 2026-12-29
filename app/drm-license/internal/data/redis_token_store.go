package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/media-project/media-project/app/drm-license/internal/biz"
	"github.com/redis/go-redis/v9"
)

const (
	defaultPlayTokenKeyPrefix = "drm:playtoken:"
	unboundTokenSentinel      = "*"
)

// consumeUnboundPlayTokenScript atomically reads and deletes a one-time token.
var consumeUnboundPlayTokenScript = redis.NewScript(`
local val = redis.call("GET", KEYS[1])
if not val then
  return 0
end
redis.call("DEL", KEYS[1])
return 1
`)

// consumeBoundPlayTokenScript atomically verifies that the stored video_id
// matches ARGV[1] and deletes the token only on an exact match. Mismatched
// video_ids leave the token untouched and return 0.
var consumeBoundPlayTokenScript = redis.NewScript(`
local val = redis.call("GET", KEYS[1])
if not val then
  return 0
end
if val ~= ARGV[1] then
  return 0
end
redis.call("DEL", KEYS[1])
return 1
`)

// RedisPlayTokenBackend abstracts atomic single-use token operations so both
// real *redis.Client and deterministic multi-replica test backends work identically.
type RedisPlayTokenBackend interface {
	SetToken(ctx context.Context, key, value string, ttl time.Duration) error
	ConsumeUnbound(ctx context.Context, key string) (bool, error)
	ConsumeBound(ctx context.Context, key, expectedValue string) (bool, error)
}

type goRedisPlayTokenBackend struct {
	client *redis.Client
}

func (b *goRedisPlayTokenBackend) SetToken(ctx context.Context, key, value string, ttl time.Duration) error {
	return b.client.Set(ctx, key, value, ttl).Err()
}

func (b *goRedisPlayTokenBackend) ConsumeUnbound(ctx context.Context, key string) (bool, error) {
	n, err := consumeUnboundPlayTokenScript.Run(ctx, b.client, []string{key}).Int64()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (b *goRedisPlayTokenBackend) ConsumeBound(ctx context.Context, key, expectedValue string) (bool, error) {
	n, err := consumeBoundPlayTokenScript.Run(ctx, b.client, []string{key}, expectedValue).Int64()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RedisPlayTokenStore externalizes one-time DRM PlayTokens into Redis so
// multi-replica drm-license pods share atomic single-use burn semantics (DT-015).
type RedisPlayTokenStore struct {
	backend RedisPlayTokenBackend
	prefix  string
}

var (
	_ biz.PlayTokenStore      = (*RedisPlayTokenStore)(nil)
	_ biz.BoundPlayTokenStore = (*RedisPlayTokenStore)(nil)
)

// NewRedisPlayTokenStore builds a RedisPlayTokenStore over a live *redis.Client.
func NewRedisPlayTokenStore(client *redis.Client, keyPrefix string) (*RedisPlayTokenStore, error) {
	if client == nil {
		return nil, errors.New("drm: redis client is required")
	}
	return NewRedisPlayTokenStoreWithBackend(&goRedisPlayTokenBackend{client: client}, keyPrefix), nil
}

// NewRedisPlayTokenStoreWithBackend constructs a RedisPlayTokenStore over a custom backend.
func NewRedisPlayTokenStoreWithBackend(backend RedisPlayTokenBackend, keyPrefix string) *RedisPlayTokenStore {
	prefix := strings.TrimSpace(keyPrefix)
	if prefix == "" {
		prefix = defaultPlayTokenKeyPrefix
	}
	return &RedisPlayTokenStore{
		backend: backend,
		prefix:  prefix,
	}
}

func (s *RedisPlayTokenStore) tokenKey(token string) string {
	return s.prefix + token
}

// SaveOneTimeToken persists an unbound PlayToken with TTL.
func (s *RedisPlayTokenStore) SaveOneTimeToken(ctx context.Context, token string, ttl time.Duration) error {
	if s == nil || s.backend == nil {
		return errors.New("drm: redis play token backend is not configured")
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("drm: play token is required")
	}
	if ttl <= 0 {
		return errors.New("drm: play token ttl must be positive")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.backend.SetToken(ctx, s.tokenKey(token), unboundTokenSentinel, ttl); err != nil {
		return fmt.Errorf("drm: save play token in redis: %w", err)
	}
	return nil
}

// SaveBoundPlayToken persists a video-bound PlayToken with TTL.
func (s *RedisPlayTokenStore) SaveBoundPlayToken(ctx context.Context, token, videoID string, ttl time.Duration) error {
	if s == nil || s.backend == nil {
		return errors.New("drm: redis play token backend is not configured")
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("drm: play token is required")
	}
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return errors.New("drm: video_id is required to bind play token")
	}
	if ttl <= 0 {
		return errors.New("drm: play token ttl must be positive")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.backend.SetToken(ctx, s.tokenKey(token), videoID, ttl); err != nil {
		return fmt.Errorf("drm: save bound play token in redis: %w", err)
	}
	return nil
}

// ConsumeOneTimeToken atomically burns an unexpired PlayToken across all replicas.
func (s *RedisPlayTokenStore) ConsumeOneTimeToken(ctx context.Context, token string) (bool, error) {
	if s == nil || s.backend == nil || strings.TrimSpace(token) == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.backend.ConsumeUnbound(ctx, s.tokenKey(token))
}

// ConsumeBoundPlayToken atomically verifies video_id and burns the PlayToken once.
func (s *RedisPlayTokenStore) ConsumeBoundPlayToken(ctx context.Context, token, videoID string) (bool, error) {
	if s == nil || s.backend == nil || strings.TrimSpace(token) == "" || strings.TrimSpace(videoID) == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.backend.ConsumeBound(ctx, s.tokenKey(token), strings.TrimSpace(videoID))
}
