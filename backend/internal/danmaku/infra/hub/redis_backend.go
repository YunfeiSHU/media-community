package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	roomChannelPrefix = "danmaku:room:"
	ctrlChannelPrefix = "danmaku:ctrl:"
	connRegistryPref  = "danmaku:conn:"
)

type ctrlCommand struct {
	Action   string `json:"action"`
	Subject  string `json:"subject"`
	ClientID string `json:"clientId"`
	Reason   string `json:"reason"`
}

// RedisBackend 基于 Redis Pub/Sub 实现跨边缘节点按需房间订阅、广播及跨节点 4001 踢旧。
type RedisBackend struct {
	rdb     *redis.Client
	hub     *Hub
	nodeID  string
	maxConn int
	log     *slog.Logger

	mu         sync.Mutex
	roomSubs   map[string]int
	pubsub     *redis.PubSub
	cancelFunc context.CancelFunc
}

// NewRedisBackend 构造跨节点广播与会话控制后端，并把生命周期钩子绑定到 Hub。
func NewRedisBackend(rdb *redis.Client, h *Hub, nodeID string, maxConnsPerUser int, log *slog.Logger) *RedisBackend {
	if log == nil {
		log = slog.Default()
	}
	if maxConnsPerUser <= 0 {
		maxConnsPerUser = 3
	}
	b := &RedisBackend{
		rdb:      rdb,
		hub:      h,
		nodeID:   nodeID,
		maxConn:  maxConnsPerUser,
		log:      log,
		roomSubs: make(map[string]int),
	}
	h.SetBackend(b)
	h.SetLifecycleHooks(
		func(subject string) { b.SubscribeRoom(subject) },
		func(subject string) { b.UnsubscribeRoom(subject) },
		func(c *Client) { b.onRegister(c) },
		func(c *Client) { b.onUnregister(c) },
	)
	return b
}

// Name 返回后端名称（/readyz 展示用）。
func (b *RedisBackend) Name() string { return "redis-pubsub:" + b.nodeID }

// Start 启动节点控制频道与房间按需订阅循环。
func (b *RedisBackend) Start(ctx context.Context) error {
	loopCtx, cancel := context.WithCancel(ctx)
	b.mu.Lock()
	b.cancelFunc = cancel
	b.pubsub = b.rdb.Subscribe(loopCtx, ctrlChannelPrefix+b.nodeID)
	ps := b.pubsub
	b.mu.Unlock()

	go func() {
		defer func() { _ = ps.Close() }()
		ch := ps.Channel()
		for {
			select {
			case <-loopCtx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				b.handleMessage(msg)
			}
		}
	}()
	return nil
}

// Close 停止订阅。
func (b *RedisBackend) Close() error {
	b.mu.Lock()
	cancel := b.cancelFunc
	ps := b.pubsub
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if ps != nil {
		return ps.Close()
	}
	return nil
}

// Broadcast 发布弹幕/系统帧到房间公共频道，所有订阅了该房间的边缘节点都会收到并下发本地客户端。
func (b *RedisBackend) Broadcast(roomID string, msg []byte) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := b.rdb.Publish(ctx, roomChannelPrefix+roomID, msg).Err(); err != nil {
		b.log.Warn("redis_pubsub_publish_failed", "subject", roomID, "error", err)
		// 发布失败时至少在本机兜底投递，防止本地观众也丢失消息
		return b.hub.DeliverLocal(roomID, msg)
	}
	return 0
}

// SubscribeRoom 在本地房间从 0 -> 1 激活时按需订阅 Redis 频道。
func (b *RedisBackend) SubscribeRoom(subject string) {
	if subject == "" {
		return
	}
	b.mu.Lock()
	b.roomSubs[subject]++
	needSub := b.roomSubs[subject] == 1
	ps := b.pubsub
	b.mu.Unlock()

	if needSub && ps != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := ps.Subscribe(ctx, roomChannelPrefix+subject); err != nil {
			b.log.Warn("redis_pubsub_subscribe_failed", "subject", subject, "error", err)
		}
	}
}

// UnsubscribeRoom 在空闲房间被 janitor 回收时退订频道，避免无关房间流量广播到本边缘节点。
func (b *RedisBackend) UnsubscribeRoom(subject string) {
	if subject == "" {
		return
	}
	b.mu.Lock()
	delete(b.roomSubs, subject)
	ps := b.pubsub
	b.mu.Unlock()

	if ps != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := ps.Unsubscribe(ctx, roomChannelPrefix+subject); err != nil {
			b.log.Warn("redis_pubsub_unsubscribe_failed", "subject", subject, "error", err)
		}
	}
}

func (b *RedisBackend) handleMessage(msg *redis.Message) {
	if strings.HasPrefix(msg.Channel, roomChannelPrefix) {
		subject := strings.TrimPrefix(msg.Channel, roomChannelPrefix)
		b.hub.DeliverLocal(subject, []byte(msg.Payload))
		return
	}
	if msg.Channel == ctrlChannelPrefix+b.nodeID {
		var cmd ctrlCommand
		if err := json.Unmarshal([]byte(msg.Payload), &cmd); err != nil {
			return
		}
		if cmd.Action == "kick" {
			b.hub.KickClient(cmd.Subject, cmd.ClientID, cmd.Reason)
		}
	}
}

func (b *RedisBackend) onRegister(c *Client) {
	if c.UID == "" || b.maxConn <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	key := connRegistryPref + c.UID + ":" + c.Subject
	member := fmt.Sprintf("%s:%s", b.nodeID, c.ID)
	score := float64(time.Now().UnixNano())

	if err := b.rdb.ZAdd(ctx, key, redis.Z{Score: score, Member: member}).Err(); err != nil {
		b.log.Warn("redis_conn_register_failed", "key", key, "error", err)
		return
	}
	_ = b.rdb.Expire(ctx, key, 2*time.Hour).Err()

	total, err := b.rdb.ZCard(ctx, key).Result()
	if err != nil || int(total) <= b.maxConn {
		return
	}
	excess := total - int64(b.maxConn)
	evicted, err := b.rdb.ZPopMin(ctx, key, excess).Result()
	if err != nil {
		return
	}
	for _, z := range evicted {
		raw, _ := z.Member.(string)
		idx := strings.IndexByte(raw, ':')
		if idx <= 0 {
			continue
		}
		targetNode := raw[:idx]
		targetClient := raw[idx+1:]
		if targetNode == b.nodeID {
			b.hub.KickClient(c.Subject, targetClient, "在其他地方打开")
			continue
		}
		payload, _ := json.Marshal(ctrlCommand{
			Action:   "kick",
			Subject:  c.Subject,
			ClientID: targetClient,
			Reason:   "在其他地方打开",
		})
		_ = b.rdb.Publish(ctx, ctrlChannelPrefix+targetNode, payload).Err()
	}
}

func (b *RedisBackend) onUnregister(c *Client) {
	if c.UID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	key := connRegistryPref + c.UID + ":" + c.Subject
	member := fmt.Sprintf("%s:%s", b.nodeID, c.ID)
	_ = b.rdb.ZRem(ctx, key, member).Err()
}
