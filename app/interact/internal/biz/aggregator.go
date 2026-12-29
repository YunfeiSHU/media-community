package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v2/transport"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

const (
	// PolicyConfigKey is the Nacos/HotConfigStore key for interact hot policies.
	PolicyConfigKey = "interact.policy"

	// DefaultLikeWindow is the default in-memory like aggregation window.
	DefaultLikeWindow = 300 * time.Millisecond
	// MinLikeWindow is the minimum allowed like aggregation window.
	MinLikeWindow = 200 * time.Millisecond
	// MaxLikeWindow is the maximum allowed like aggregation window.
	MaxLikeWindow = 500 * time.Millisecond
	// DefaultDanmakuMaxPerSec is the default per-room danmaku rate limit.
	DefaultDanmakuMaxPerSec = 30

	likeFlushTimeout = 2 * time.Second
)

// InteractPolicy holds runtime-adjustable interact aggregation and throttling
// settings. It is updated atomically from the "interact.policy" hot config.
type InteractPolicy struct {
	LikeWindow       time.Duration
	DanmakuMaxPerSec int
	DisableDanmaku   bool
}

// DefaultInteractPolicy returns the baseline production policy.
func DefaultInteractPolicy() InteractPolicy {
	return InteractPolicy{
		LikeWindow:       DefaultLikeWindow,
		DanmakuMaxPerSec: DefaultDanmakuMaxPerSec,
		DisableDanmaku:   false,
	}
}

type interactPolicyPatch struct {
	LikeWindowMs            *int  `json:"like_window_ms"`
	WindowMs                *int  `json:"window_ms"`
	AggregationWindowMs     *int  `json:"aggregation_window_ms"`
	DanmakuMaxPerSec        *int  `json:"danmaku_max_per_sec"`
	MaxPerSec               *int  `json:"max_per_sec"`
	MaxDanmakuPerSec        *int  `json:"max_danmaku_per_sec"`
	DanmakuPerSec           *int  `json:"danmaku_per_sec"`
	DisableDanmaku          *bool `json:"disable_danmaku"`
	DanmakuDisabled         *bool `json:"danmaku_disabled"`
	DisableNormalDanmaku    *bool `json:"disable_normal_danmaku"`
	EmergencyDisableDanmaku *bool `json:"emergency_disable_danmaku"`
	EmergencyDisable        *bool `json:"emergency_disable"`
}

// ParseInteractPolicy merges a JSON policy patch onto base and validates the
// resulting values. Invalid payloads return an error so HotConfigStore can roll
// back its snapshot without applying partial updates.
func ParseInteractPolicy(raw []byte, base InteractPolicy) (InteractPolicy, error) {
	next := base
	if next.LikeWindow <= 0 {
		next.LikeWindow = DefaultLikeWindow
	}
	if next.DanmakuMaxPerSec <= 0 {
		next.DanmakuMaxPerSec = DefaultDanmakuMaxPerSec
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return base, errors.New("interact: policy payload is empty")
	}
	var patch interactPolicyPatch
	if err := json.Unmarshal(raw, &patch); err != nil {
		return base, fmt.Errorf("interact: decode policy: %w", err)
	}
	if ms := firstIntPtr(patch.LikeWindowMs, patch.WindowMs, patch.AggregationWindowMs); ms != nil {
		window := time.Duration(*ms) * time.Millisecond
		if window < MinLikeWindow || window > MaxLikeWindow {
			return base, fmt.Errorf("interact: like_window_ms %d out of range [%d,%d]",
				*ms, MinLikeWindow/time.Millisecond, MaxLikeWindow/time.Millisecond)
		}
		next.LikeWindow = window
	}
	if maxPerSec := firstIntPtr(patch.DanmakuMaxPerSec, patch.MaxPerSec, patch.MaxDanmakuPerSec, patch.DanmakuPerSec); maxPerSec != nil {
		if *maxPerSec <= 0 {
			return base, fmt.Errorf("interact: danmaku_max_per_sec must be positive, got %d", *maxPerSec)
		}
		next.DanmakuMaxPerSec = *maxPerSec
	}
	if disabled := firstBoolPtr(patch.DisableDanmaku, patch.DanmakuDisabled, patch.DisableNormalDanmaku, patch.EmergencyDisableDanmaku, patch.EmergencyDisable); disabled != nil {
		next.DisableDanmaku = *disabled
	}
	return next, nil
}

func firstIntPtr(ptrs ...*int) *int {
	for _, p := range ptrs {
		if p != nil {
			return p
		}
	}
	return nil
}

func firstBoolPtr(ptrs ...*bool) *bool {
	for _, p := range ptrs {
		if p != nil {
			return p
		}
	}
	return nil
}

type roomLikeState struct {
	count int64
	timer *time.Timer
}

type likeBatchPayload struct {
	Type        string `json:"type"`
	RoomID      string `json:"room_id"`
	Count       int64  `json:"count"`
	WindowMs    int64  `json:"window_ms"`
	TimestampMs int64  `json:"timestamp_ms"`
}

// LikeWindowStore externalizes per-room pending like counters (e.g. Redis
// HINCRBY + atomic Lua HGET/HDEL drain) so multi-replica interact pods merge
// likes cleanly across instances without double-counting (DT-015).
type LikeWindowStore interface {
	IncrLike(ctx context.Context, roomID string, delta int64) (int64, error)
	DrainLikes(ctx context.Context, roomID string) (int64, error)
}

// LikeAggregator merges high-frequency likes per room inside a configurable
// time window (default 300ms, hot-updatable within 200~500ms) and publishes a
// single batch message to room_chat:<room_id>. It implements Kratos
// transport.Server so Stop flushes residual pending likes on graceful shutdown.
type LikeAggregator struct {
	publisher centrifugo.Publisher
	store     LikeWindowStore

	mu       sync.Mutex
	window   time.Duration
	rooms    map[string]*roomLikeState
	stopped  bool
	stopCh   chan struct{}
	stopOnce sync.Once
}

var _ transport.Server = (*LikeAggregator)(nil)

// NewLikeAggregator constructs a LikeAggregator with the default 300ms window.
func NewLikeAggregator(publisher centrifugo.Publisher) *LikeAggregator {
	if publisher == nil {
		publisher = centrifugo.NewMemoryPublisher()
	}
	return &LikeAggregator{
		publisher: publisher,
		window:    DefaultLikeWindow,
		rooms:     make(map[string]*roomLikeState),
		stopCh:    make(chan struct{}),
	}
}

// WithDistributedStore attaches an external LikeWindowStore (such as Redis)
// for multi-replica like aggregation.
func (a *LikeAggregator) WithDistributedStore(store LikeWindowStore) *LikeAggregator {
	if a != nil {
		a.mu.Lock()
		a.store = store
		a.mu.Unlock()
	}
	return a
}

// AddLike accumulates count likes for roomID and returns the pending count in
// the current aggregation window. It returns 0 for invalid input or after Stop.
func (a *LikeAggregator) AddLike(roomID string, count int32) int64 {
	if strings.TrimSpace(roomID) == "" || count <= 0 {
		return 0
	}
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return 0
	}
	store := a.store
	if a.rooms == nil {
		a.rooms = make(map[string]*roomLikeState)
	}
	state, ok := a.rooms[roomID]
	if !ok {
		state = &roomLikeState{}
		a.rooms[roomID] = state
	}
	state.count += int64(count)
	pending := state.count
	if state.timer == nil {
		window := a.window
		if window <= 0 {
			window = DefaultLikeWindow
		}
		room := roomID
		state.timer = time.AfterFunc(window, func() {
			a.flushRoom(room)
		})
	}
	a.mu.Unlock()

	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), likeFlushTimeout)
		defer cancel()
		if total, err := store.IncrLike(ctx, roomID, int64(count)); err == nil && total > 0 {
			return total
		}
	}
	return pending
}

func (a *LikeAggregator) flushRoom(roomID string) {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return
	}
	state, ok := a.rooms[roomID]
	if !ok {
		a.mu.Unlock()
		return
	}
	localCount := state.count
	window := a.window
	store := a.store
	delete(a.rooms, roomID)
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), likeFlushTimeout)
	defer cancel()

	count := localCount
	if store != nil {
		drained, err := store.DrainLikes(ctx, roomID)
		if err == nil {
			count = drained
		}
	}
	if count <= 0 {
		return
	}
	_ = a.publishBatch(ctx, roomID, count, window)
}

func (a *LikeAggregator) publishBatch(ctx context.Context, roomID string, count int64, window time.Duration) error {
	payload, err := json.Marshal(likeBatchPayload{
		Type:        "like_batch",
		RoomID:      roomID,
		Count:       count,
		WindowMs:    window.Milliseconds(),
		TimestampMs: time.Now().UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("interact: marshal like batch: %w", err)
	}
	return a.publisher.Publish(ctx, centrifugo.ChatChannel(roomID), string(payload))
}

// SetWindow hot-updates the aggregation window used by newly opened windows.
func (a *LikeAggregator) SetWindow(window time.Duration) error {
	if window < MinLikeWindow || window > MaxLikeWindow {
		return fmt.Errorf("interact: like aggregation window %s out of range [%s,%s]", window, MinLikeWindow, MaxLikeWindow)
	}
	a.mu.Lock()
	a.window = window
	a.mu.Unlock()
	return nil
}

// Window returns the currently configured aggregation window.
func (a *LikeAggregator) Window() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.window
}

// Start blocks until the application context is done or Stop is invoked.
func (a *LikeAggregator) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return nil
	case <-a.stopCh:
		return nil
	}
}

// Stop flushes all residual pending likes immediately and prevents new ones.
func (a *LikeAggregator) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	type batch struct {
		roomID string
		count  int64
		window time.Duration
	}
	var batches []batch

	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return nil
	}
	a.stopped = true
	for roomID, state := range a.rooms {
		if state.timer != nil {
			state.timer.Stop()
		}
		if state.count > 0 {
			batches = append(batches, batch{roomID: roomID, count: state.count, window: a.window})
		}
	}
	a.rooms = make(map[string]*roomLikeState)
	a.stopOnce.Do(func() { close(a.stopCh) })
	a.mu.Unlock()

	var errs []error
	for _, b := range batches {
		if err := a.publishBatch(ctx, b.roomID, b.count, b.window); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type roomTokenBucket struct {
	tokens float64
	last   time.Time
}

// DanmakuLimiter enforces a per-room token-bucket quota (tokens refill at
// maxPerSec per second, initial burst capped at maxPerSec) and supports an
// emergency switch that rejects all normal danmaku.
type DanmakuLimiter struct {
	mu        sync.Mutex
	maxPerSec int
	disabled  bool
	rooms     map[string]*roomTokenBucket
	nowFn     func() time.Time
}

// NewDanmakuLimiter constructs a DanmakuLimiter. Non-positive values fall back
// to DefaultDanmakuMaxPerSec.
func NewDanmakuLimiter(maxPerSec int) *DanmakuLimiter {
	if maxPerSec <= 0 {
		maxPerSec = DefaultDanmakuMaxPerSec
	}
	return &DanmakuLimiter{
		maxPerSec: maxPerSec,
		rooms:     make(map[string]*roomTokenBucket),
		nowFn:     time.Now,
	}
}

// ApplyPolicy hot-updates the per-room quota and emergency disable switch.
func (l *DanmakuLimiter) ApplyPolicy(maxPerSec int, disabled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if maxPerSec > 0 {
		l.maxPerSec = maxPerSec
	}
	l.disabled = disabled
	if l.rooms == nil {
		l.rooms = make(map[string]*roomTokenBucket)
	}
	capacity := float64(l.maxPerSec)
	for _, bucket := range l.rooms {
		if bucket.tokens > capacity {
			bucket.tokens = capacity
		}
	}
}

// Allow consumes one token for roomID and reports whether the danmaku is
// admitted. It returns false when the room is over quota or danmaku is disabled.
func (l *DanmakuLimiter) Allow(roomID string) bool {
	if strings.TrimSpace(roomID) == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.disabled || l.maxPerSec <= 0 {
		return false
	}
	if l.rooms == nil {
		l.rooms = make(map[string]*roomTokenBucket)
	}
	nowFn := l.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	bucket, ok := l.rooms[roomID]
	if !ok {
		bucket = &roomTokenBucket{tokens: float64(l.maxPerSec), last: now}
		l.rooms[roomID] = bucket
	}
	if elapsed := now.Sub(bucket.last).Seconds(); elapsed > 0 {
		bucket.tokens += elapsed * float64(l.maxPerSec)
		bucket.last = now
	}
	capacity := float64(l.maxPerSec)
	if bucket.tokens > capacity {
		bucket.tokens = capacity
	}
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}

// MaxPerSec returns the currently configured per-room quota.
func (l *DanmakuLimiter) MaxPerSec() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.maxPerSec
}

// Disabled reports whether the emergency danmaku disable switch is active.
func (l *DanmakuLimiter) Disabled() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.disabled
}
