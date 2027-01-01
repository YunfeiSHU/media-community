package data

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-kratos/kratos/v2/transport"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/redis/go-redis/v9"
)

const (
	defaultShadowEvalInterval = 30 * time.Second
	defaultShadowLeaseTTL     = 25 * time.Second
	defaultShadowLeaseKey     = "qoe:evaluator:leader"
	shadowViewQuery           = "SELECT cdn_provider, region, media_type, sessions, resources, observed_ms, stall_ratio, error_ratio, coverage FROM v_qoe_shadow_3m FORMAT JSONEachRow"
)

// ShadowHealthRow mirrors migrations/clickhouse/003_qoe_shadow.sql v_qoe_shadow_3m.
type ShadowHealthRow struct {
	CdnProvider string  `json:"cdn_provider"`
	Region      string  `json:"region"`
	MediaType   string  `json:"media_type"`
	Sessions    uint64  `json:"sessions"`
	Resources   uint64  `json:"resources"`
	ObservedMs  int64   `json:"observed_ms"`
	StallRatio  float64 `json:"stall_ratio"`
	ErrorRatio  float64 `json:"error_ratio"`
	Coverage    string  `json:"coverage"`
}

// LeaderLease ensures only one qoe-ingest replica evaluates ClickHouse shadow
// health and emits GSLB decisions per tick across a multi-replica deployment.
type LeaderLease interface {
	Acquire(ctx context.Context, owner string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, owner string) error
}

var releaseLeaderLeaseScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0
`)

// RedisLeaderLease implements single-leader election via Redis SET NX PX.
type RedisLeaderLease struct {
	client *redis.Client
	key    string
}

// NewRedisLeaderLease constructs a RedisLeaderLease.
func NewRedisLeaderLease(client *redis.Client, key string) *RedisLeaderLease {
	k := strings.TrimSpace(key)
	if k == "" {
		k = defaultShadowLeaseKey
	}
	return &RedisLeaderLease{client: client, key: k}
}

// Acquire tries to claim or renew the lease for owner.
func (l *RedisLeaderLease) Acquire(ctx context.Context, owner string, ttl time.Duration) (bool, error) {
	if l == nil || l.client == nil {
		return false, errors.New("qoe: redis lease client not configured")
	}
	ok, err := l.client.SetNX(ctx, l.key, owner, ttl).Result()
	if err != nil {
		return false, err
	}
	if ok {
		return true, nil
	}
	cur, err := l.client.Get(ctx, l.key).Result()
	if err != nil {
		return false, nil
	}
	if cur == owner {
		_ = l.client.PExpire(ctx, l.key, ttl).Err()
		return true, nil
	}
	return false, nil
}

// Release releases the lease only if still owned by owner.
func (l *RedisLeaderLease) Release(ctx context.Context, owner string) error {
	if l == nil || l.client == nil {
		return nil
	}
	return releaseLeaderLeaseScript.Run(ctx, l.client, []string{l.key}, owner).Err()
}

var _ transport.Server = (*ClickHouseShadowEvaluator)(nil)

// ClickHouseShadowEvaluator queries ClickHouse v_qoe_shadow_3m behind a single
// leader lease. In shadow mode (default) it only records observations; when
// AutoDegradeEnabled is toggled on it drives gslb-cdn.UpdateCdnHealth (DT-015).
type ClickHouseShadowEvaluator struct {
	clickHouseURL string
	user          string
	password      string
	client        *http.Client
	lease         LeaderLease
	ownerID       string
	updater       biz.GslbHealthUpdater
	interval      time.Duration
	leaseTTL      time.Duration
	stallLimit    float64
	errorLimit    float64
	autoDegrade   atomic.Bool
	logger        *slog.Logger

	mu           sync.Mutex
	lastSnapshot []ShadowHealthRow
	cancel       context.CancelFunc
	done         chan struct{}
	started      bool
}

// NewClickHouseShadowEvaluator builds a shadow evaluator against ClickHouse HTTP.
func NewClickHouseShadowEvaluator(
	clickHouseURL string,
	lease LeaderLease,
	updater biz.GslbHealthUpdater,
) *ClickHouseShadowEvaluator {
	base := strings.TrimRight(strings.TrimSpace(clickHouseURL), "/")
	if base != "" && !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "qoe-ingest"
	}
	eval := &ClickHouseShadowEvaluator{
		clickHouseURL: base,
		user:          strings.TrimSpace(os.Getenv("CLICKHOUSE_USER")),
		password:      strings.TrimSpace(os.Getenv("CLICKHOUSE_PASSWORD")),
		client:        &http.Client{Timeout: 10 * time.Second},
		lease:         lease,
		ownerID:       fmt.Sprintf("%s-%d", host, time.Now().UnixNano()),
		updater:       updater,
		interval:      defaultShadowEvalInterval,
		leaseTTL:      defaultShadowLeaseTTL,
		stallLimit:    biz.DefaultStallRateThreshold,
		errorLimit:    biz.DefaultErrorRateThreshold,
		logger:        slog.Default(),
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("QOE_AUTO_DEGRADE_ENABLED")), "true") ||
		strings.TrimSpace(os.Getenv("QOE_AUTO_DEGRADE_ENABLED")) == "1" {
		eval.autoDegrade.Store(true)
	}
	return eval
}

// SetAutoDegradeEnabled toggles active GSLB callback emission (canary rollout switch).
func (e *ClickHouseShadowEvaluator) SetAutoDegradeEnabled(enabled bool) {
	if e != nil {
		e.autoDegrade.Store(enabled)
	}
}

// WithOwnerID overrides the lease owner identifier (useful in multi-replica tests).
func (e *ClickHouseShadowEvaluator) WithOwnerID(id string) *ClickHouseShadowEvaluator {
	if e != nil && strings.TrimSpace(id) != "" {
		e.ownerID = strings.TrimSpace(id)
	}
	return e
}

// WithHTTPClient overrides the HTTP client used to query ClickHouse.
func (e *ClickHouseShadowEvaluator) WithHTTPClient(c *http.Client) *ClickHouseShadowEvaluator {
	if e != nil && c != nil {
		e.client = c
	}
	return e
}

// LastSnapshot returns a copy of the most recently observed ClickHouse shadow rows.
func (e *ClickHouseShadowEvaluator) LastSnapshot() []ShadowHealthRow {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]ShadowHealthRow, len(e.lastSnapshot))
	copy(out, e.lastSnapshot)
	return out
}

// EvaluateOnce claims the leader lease (if configured), queries v_qoe_shadow_3m,
// stores the shadow snapshot, and optionally emits GSLB UpdateCdnHealth calls.
func (e *ClickHouseShadowEvaluator) EvaluateOnce(ctx context.Context) (observed int, forwarded int, err error) {
	if e == nil || e.clickHouseURL == "" {
		return 0, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if e.lease != nil {
		ok, err := e.lease.Acquire(ctx, e.ownerID, e.leaseTTL)
		if err != nil {
			return 0, 0, fmt.Errorf("qoe shadow: acquire leader lease: %w", err)
		}
		if !ok {
			return 0, 0, nil
		}
	}

	rows, err := e.queryShadowView(ctx)
	if err != nil {
		return 0, 0, err
	}
	e.mu.Lock()
	e.lastSnapshot = append([]ShadowHealthRow(nil), rows...)
	e.mu.Unlock()

	autoEnabled := e.autoDegrade.Load()
	for _, row := range rows {
		if strings.ToLower(strings.TrimSpace(row.Coverage)) != "observe" {
			continue
		}
		provider := strings.TrimSpace(row.CdnProvider)
		region := strings.TrimSpace(row.Region)
		if provider == "" || region == "" || region == "*" {
			continue
		}
		observed++
		degraded := row.StallRatio > e.stallLimit || row.ErrorRatio > e.errorLimit
		if !autoEnabled || e.updater == nil {
			continue
		}
		if err := e.updater.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
			Provider:  provider,
			Region:    region,
			StallRate: row.StallRatio,
			ErrorRate: row.ErrorRatio,
			Degraded:  degraded,
		}); err != nil {
			e.logger.Warn("qoe shadow: forward GSLB health failed",
				"provider", provider, "region", region, "error", err)
			continue
		}
		forwarded++
	}
	return observed, forwarded, nil
}

func (e *ClickHouseShadowEvaluator) queryShadowView(ctx context.Context) ([]ShadowHealthRow, error) {
	endpoint := e.clickHouseURL + "/?query=" + url.QueryEscape(shadowViewQuery)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("qoe shadow: build clickhouse query: %w", err)
	}
	if e.user != "" {
		req.SetBasicAuth(e.user, e.password)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("qoe shadow: query clickhouse: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("qoe shadow: read clickhouse response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("qoe shadow: clickhouse status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	rows := make([]ShadowHealthRow, 0)
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var row ShadowHealthRow
		if err := json.Unmarshal(line, &row); err != nil {
			continue
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Start runs the periodic ClickHouse shadow evaluation loop.
func (e *ClickHouseShadowEvaluator) Start(ctx context.Context) error {
	if e == nil || e.clickHouseURL == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	e.cancel = cancel
	e.done = done
	e.started = true
	e.mu.Unlock()

	go func() {
		defer close(done)
		interval := e.interval
		if interval <= 0 {
			interval = defaultShadowEvalInterval
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				_, _, _ = e.EvaluateOnce(runCtx)
			}
		}
	}()

	select {
	case <-runCtx.Done():
		return nil
	case <-done:
		return nil
	}
}

// Stop halts the evaluator loop and releases the leader lease.
func (e *ClickHouseShadowEvaluator) Stop(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	cancel := e.cancel
	done := e.done
	e.started = false
	e.cancel = nil
	e.done = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if e.lease != nil {
		_ = e.lease.Release(context.Background(), e.ownerID)
	}
	if done == nil {
		return nil
	}
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
