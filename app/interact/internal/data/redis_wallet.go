package data

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/redis/go-redis/v9"
)

// RedisWalletEngine implements biz.WalletEngine using the canonical
// DeductGiftLuaScript for atomic, idempotent wallet deduction in Redis.
type RedisWalletEngine struct {
	client *redis.Client
	pool   *pgxpool.Pool
	ttl    time.Duration

	seedBalances map[string]int64
	mu           sync.Mutex
	seeded       map[string]bool
	initErr      error

	ownsClient bool
	ownsPool   bool
}

var _ biz.WalletEngine = (*RedisWalletEngine)(nil)

// ParseSeedBalances parses INTERACT_SEED_BALANCES like "guest:52000,anchor:1000".
func ParseSeedBalances(raw string) map[string]int64 {
	result := make(map[string]int64)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return result
	}
	for _, pair := range strings.Split(raw, ",") {
		kv := strings.SplitN(strings.TrimSpace(pair), ":", 2)
		if len(kv) != 2 {
			continue
		}
		uid := strings.TrimSpace(kv[0])
		cents, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
		if uid != "" && err == nil && cents >= 0 {
			result[uid] = cents
		}
	}
	return result
}

// NewRedisWalletEngine constructs an engine from REDIS_ADDR,
// INTERACT_SEED_BALANCES and optional DATABASE_URL.
func NewRedisWalletEngine() *RedisWalletEngine {
	e := &RedisWalletEngine{
		ttl:          DefaultIdempotencyTTL,
		seedBalances: ParseSeedBalances(os.Getenv("INTERACT_SEED_BALANCES")),
		seeded:       make(map[string]bool),
	}
	addr := strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	if addr == "" {
		e.initErr = errors.New("interact: REDIS_ADDR is not configured")
		return e
	}
	opts, err := parseInteractRedisOptions(addr)
	if err != nil {
		e.initErr = fmt.Errorf("interact: parse REDIS_ADDR: %w", err)
		return e
	}
	e.client = redis.NewClient(opts)
	e.ownsClient = true
	if dsn := strings.TrimSpace(os.Getenv("DATABASE_URL")); dsn != "" {
		pool, err := pgxpool.New(context.Background(), dsn)
		if err != nil {
			e.initErr = fmt.Errorf("interact: create postgres pool: %w", err)
			return e
		}
		e.pool = pool
		e.ownsPool = true
	}
	return e
}

// NewRedisWalletEngineWithClient constructs an engine with explicit dependencies.
func NewRedisWalletEngineWithClient(client *redis.Client, pool *pgxpool.Pool, seeds map[string]int64) *RedisWalletEngine {
	if seeds == nil {
		seeds = make(map[string]int64)
	}
	return &RedisWalletEngine{
		client:       client,
		pool:         pool,
		ttl:          DefaultIdempotencyTTL,
		seedBalances: seeds,
		seeded:       make(map[string]bool),
	}
}

func parseInteractRedisOptions(raw string) (*redis.Options, error) {
	if strings.Contains(raw, "://") {
		return redis.ParseURL(raw)
	}
	return &redis.Options{Addr: raw}, nil
}

// Initialize seeds configured wallet balances using SETNX in Redis and
// idempotent UPSERT into PostgreSQL billing.wallets.
func (e *RedisWalletEngine) Initialize(ctx context.Context) error {
	if e == nil {
		return errors.New("interact: redis wallet engine is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if e.initErr != nil {
		return e.initErr
	}
	if e.client == nil {
		return errors.New("interact: REDIS_ADDR is not configured")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.seeded == nil {
		e.seeded = make(map[string]bool)
	}
	for uid, cents := range e.seedBalances {
		if e.seeded[uid] {
			continue
		}
		if _, err := e.client.SetNX(ctx, WalletKeyPrefix+uid, strconv.FormatInt(cents, 10), 0).Result(); err != nil {
			return fmt.Errorf("interact: seed redis wallet %s: %w", uid, err)
		}
		if e.pool != nil {
			if _, err := e.pool.Exec(ctx, `
				INSERT INTO billing.wallets (user_uid, balance_cents)
				VALUES ($1, $2)
				ON CONFLICT (user_uid) DO NOTHING`, uid, cents); err != nil {
				return fmt.Errorf("interact: seed postgres wallet %s: %w", uid, err)
			}
		}
		e.seeded[uid] = true
	}
	return nil
}

// DeductGift executes DeductGiftLuaScript atomically in Redis.
func (e *RedisWalletEngine) DeductGift(ctx context.Context, senderUID, idempotencyKey string, totalCents int64, ledgerID string) (biz.DeductResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return biz.DeductResult{}, err
		}
	} else {
		ctx = context.Background()
	}
	if senderUID == "" || idempotencyKey == "" || ledgerID == "" {
		return biz.DeductResult{}, fmt.Errorf("interact: sender uid, idempotency key and ledger id are required")
	}
	if totalCents <= 0 {
		return biz.DeductResult{}, fmt.Errorf("interact: total cents must be positive")
	}
	if e == nil {
		return biz.DeductResult{}, errors.New("interact: redis wallet engine is nil")
	}
	if e.initErr != nil {
		return biz.DeductResult{}, e.initErr
	}
	if e.client == nil {
		return biz.DeductResult{}, errors.New("interact: REDIS_ADDR is not configured")
	}
	if err := e.Initialize(ctx); err != nil {
		return biz.DeductResult{}, err
	}
	ttl := e.ttl
	if ttl <= 0 {
		ttl = DefaultIdempotencyTTL
	}
	raw, err := e.client.Eval(ctx, DeductGiftLuaScript,
		[]string{WalletKeyPrefix + senderUID, GiftIdemKeyPrefix + idempotencyKey},
		totalCents, ledgerID, int(ttl.Seconds()),
	).Result()
	if err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: redis dedut gift: %w", err)
	}
	return ParseDeductLuaResult(raw)
}

// Balance reads the current Redis wallet balance for uid.
func (e *RedisWalletEngine) Balance(ctx context.Context, uid string) (int64, error) {
	if e == nil || e.client == nil {
		return 0, errors.New("interact: REDIS_ADDR is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	val, err := e.client.Get(ctx, WalletKeyPrefix+uid).Result()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(val, 10, 64)
}

// ParseDeductLuaResult normalizes the Redis Lua array reply into DeductResult.
func ParseDeductLuaResult(raw any) (biz.DeductResult, error) {
	values, ok := raw.([]any)
	if !ok || len(values) < 3 {
		return biz.DeductResult{}, fmt.Errorf("interact: unexpected lua result %T %v", raw, raw)
	}
	status, err := luaInt64(values[0])
	if err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: parse lua status: %w", err)
	}
	balance, err := luaInt64(values[1])
	if err != nil {
		return biz.DeductResult{}, fmt.Errorf("interact: parse lua balance: %w", err)
	}
	ledgerID := ""
	if values[2] != nil {
		switch v := values[2].(type) {
		case string:
			ledgerID = v
		case []byte:
			ledgerID = string(v)
		default:
			ledgerID = fmt.Sprint(v)
		}
	}
	return biz.DeductResult{
		Status:       biz.DeductStatus(status),
		BalanceCents: balance,
		LedgerID:     ledgerID,
	}, nil
}

func luaInt64(v any) (int64, error) {
	switch n := v.(type) {
	case int64:
		return n, nil
	case int:
		return int64(n), nil
	case string:
		return strconv.ParseInt(n, 10, 64)
	case []byte:
		return strconv.ParseInt(string(n), 10, 64)
	default:
		return 0, fmt.Errorf("unexpected value %T", v)
	}
}

// Close releases Redis and PostgreSQL resources owned by this engine.
func (e *RedisWalletEngine) Close() {
	if e == nil {
		return
	}
	if e.ownsClient && e.client != nil {
		_ = e.client.Close()
	}
	if e.ownsPool && e.pool != nil {
		e.pool.Close()
	}
}
