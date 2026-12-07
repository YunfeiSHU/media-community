package edge

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/example/media-platform/internal/danmaku/infra/hub"
	"github.com/redis/go-redis/v9"
)

const (
	wsOnlineNodesPrefix = "live:ws:nodes:"
	wsOnlineEntryMaxAge = 35 * time.Second
)

// OnlineReporter 定期把本边缘节点持有的直播间 WSS 连接数聚合上报到 Redis，
// 并向房间推送 ROOM_STATS 系统帧，替代前端 20s HTTP 心跳与 8s /online 轮询。
type OnlineReporter struct {
	rdb          *redis.Client
	hub          *hub.Hub
	nodeID       string
	interval     time.Duration
	log          *slog.Logger
	activeRooms  map[string]struct{}
	lastPushed   map[string]int64
}

// NewOnlineReporter 构造在线人数聚合上报器。
func NewOnlineReporter(rdb *redis.Client, h *hub.Hub, nodeID string, interval time.Duration, log *slog.Logger) *OnlineReporter {
	if log == nil {
		log = slog.Default()
	}
	if interval <= 0 {
		interval = 10 * time.Second
	}
	return &OnlineReporter{
		rdb:         rdb,
		hub:         h,
		nodeID:      nodeID,
		interval:    interval,
		log:         log,
		activeRooms: make(map[string]struct{}),
		lastPushed:  make(map[string]int64),
	}
}

// Run 启动周期上报与 ROOM_STATS 推送循环；退出时清理本节点在线计数条目。
func (r *OnlineReporter) Run(ctx context.Context) {
	if r.rdb == nil || r.hub == nil {
		return
	}
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			r.cleanup()
			return
		case <-ticker.C:
			r.ReportOnce(ctx)
		}
	}
}

// ReportOnce 执行一次本节点在线人数写入并向房间推送聚合总人数。
func (r *OnlineReporter) ReportOnce(ctx context.Context) {
	now := time.Now()
	stats := r.hub.Stats()
	currentRooms := make(map[string]int)

	for subject, cnt := range stats {
		if !strings.HasPrefix(subject, "r:") || cnt <= 0 {
			continue
		}
		roomID := strings.TrimPrefix(subject, "r:")
		currentRooms[roomID] = cnt
		r.activeRooms[roomID] = struct{}{}

		key := wsOnlineNodesPrefix + roomID
		val := fmt.Sprintf("%d:%d", cnt, now.Unix())
		if err := r.rdb.HSet(ctx, key, r.nodeID, val).Err(); err != nil {
			r.log.Warn("edge_online_report_failed", "roomId", roomID, "error", err)
			continue
		}
		_ = r.rdb.Expire(ctx, key, 60*time.Second).Err()
	}

	// 已归零的房间清掉本节点登记，避免短暂空房后仍残留旧人数
	for roomID := range r.activeRooms {
		if _, ok := currentRooms[roomID]; ok {
			continue
		}
		_ = r.rdb.HDel(ctx, wsOnlineNodesPrefix+roomID, r.nodeID).Err()
		delete(r.activeRooms, roomID)
		delete(r.lastPushed, roomID)
	}

	// 读取各活跃房间的全网聚合人数，向本地连接下发 ROOM_STATS 系统帧
	for roomID := range currentRooms {
		total := ReadAggregatedOnline(ctx, r.rdb, roomID, now)
		if prev, exists := r.lastPushed[roomID]; exists && prev == total {
			continue
		}
		r.lastPushed[roomID] = total
		if frame, err := hub.NewFrame(hub.TypeSystem, hub.SystemData{
			Event:       hub.EventRoomStats,
			RoomID:      roomID,
			OnlineCount: total,
			At:          now,
		}); err == nil {
			r.hub.DeliverLocal("r:"+roomID, frame)
		}
	}
}

func (r *OnlineReporter) cleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for roomID := range r.activeRooms {
		_ = r.rdb.HDel(ctx, wsOnlineNodesPrefix+roomID, r.nodeID).Err()
	}
}

// ReadAggregatedOnline 汇总全部未过期边缘节点上报的连接数与兼容 HTTP 心跳 ZSet 人数（取大值防双计）。
func ReadAggregatedOnline(ctx context.Context, rdb *redis.Client, roomID string, now time.Time) int64 {
	if rdb == nil {
		return 0
	}
	entries, err := rdb.HGetAll(ctx, wsOnlineNodesPrefix+roomID).Result()
	var wsTotal int64
	if err == nil {
		cutoff := now.Add(-wsOnlineEntryMaxAge).Unix()
		for _, raw := range entries {
			parts := strings.SplitN(raw, ":", 2)
			if len(parts) != 2 {
				continue
			}
			cnt, err1 := strconv.ParseInt(parts[0], 10, 64)
			ts, err2 := strconv.ParseInt(parts[1], 10, 64)
			if err1 == nil && err2 == nil && ts >= cutoff && cnt > 0 {
				wsTotal += cnt
			}
		}
	}
	httpCount, _ := rdb.ZCard(ctx, "live:online:"+roomID).Result()
	if httpCount > wsTotal {
		return httpCount
	}
	return wsTotal
}
