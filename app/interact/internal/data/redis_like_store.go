package data

import (
	"context"
	"errors"
	"strings"

	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/redis/go-redis/v9"
)

const defaultRedisLikeHashKey = "interact:like:pending"

// drainRoomLikesScript atomically fetches and deletes one room's pending like count.
var drainRoomLikesScript = redis.NewScript(`
local val = redis.call("HGET", KEYS[1], ARGV[1])
if not val then
  return 0
end
redis.call("HDEL", KEYS[1], ARGV[1])
return tonumber(val) or 0
`)

// RedisLikeWindowStore externalizes per-room like counters into a shared Redis
// hash with atomic Lua HGET+HDEL draining across interact replicas (DT-015).
type RedisLikeWindowStore struct {
	client  *redis.Client
	hashKey string
}

var _ biz.LikeWindowStore = (*RedisLikeWindowStore)(nil)

// NewRedisLikeWindowStore builds a RedisLikeWindowStore over client.
func NewRedisLikeWindowStore(client *redis.Client, hashKey string) *RedisLikeWindowStore {
	key := strings.TrimSpace(hashKey)
	if key == "" {
		key = defaultRedisLikeHashKey
	}
	return &RedisLikeWindowStore{client: client, hashKey: key}
}

// IncrLike atomically increments the room's pending like counter in Redis.
func (s *RedisLikeWindowStore) IncrLike(ctx context.Context, roomID string, delta int64) (int64, error) {
	if s == nil || s.client == nil {
		return 0, errors.New("interact: redis like store not configured")
	}
	if strings.TrimSpace(roomID) == "" || delta <= 0 {
		return 0, nil
	}
	return s.client.HIncrBy(ctx, s.hashKey, roomID, delta).Result()
}

// DrainLikes atomically reads and resets the room's pending like counter so
// only one replica publishes the aggregated batch.
func (s *RedisLikeWindowStore) DrainLikes(ctx context.Context, roomID string) (int64, error) {
	if s == nil || s.client == nil {
		return 0, errors.New("interact: redis like store not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return 0, nil
	}
	return drainRoomLikesScript.Run(ctx, s.client, []string{s.hashKey}, roomID).Int64()
}
