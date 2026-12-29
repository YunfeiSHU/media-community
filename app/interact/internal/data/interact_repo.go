package data

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

// DeductGiftLuaScript is the canonical Redis Lua contract for atomic gift
// wallet deduction and idempotency deduplication (REQ-2.3 section 2.2).
//
// KEYS[1] = wallet:<uid>
// KEYS[2] = gift_idem:<idempotency_key>
// ARGV[1] = total_cents
// ARGV[2] = ledger_id
// ARGV[3] = ttl_sec
//
// Returns:
//
//	{0, balance, existing_ledger_id} when the idempotency key already exists
//	{-1, balance, ""}                when balance < total_cents
//	{1, new_balance, ledger_id}      after DECRBY + SETEX succeed
const DeductGiftLuaScript = `
local wallet_key = KEYS[1]
local idem_key = KEYS[2]
local total_cents = tonumber(ARGV[1])
local ledger_id = ARGV[2]
local ttl_sec = tonumber(ARGV[3])

if redis.call('EXISTS', idem_key) == 1 then
  local existing_ledger_id = redis.call('GET', idem_key)
  local balance = tonumber(redis.call('GET', wallet_key) or '0')
  return {0, balance, existing_ledger_id}
end

local balance = tonumber(redis.call('GET', wallet_key) or '0')
if balance < total_cents then
  return {-1, balance, ''}
end

local new_balance = redis.call('DECRBY', wallet_key, total_cents)
redis.call('SETEX', idem_key, ttl_sec, ledger_id)
return {1, new_balance, ledger_id}
`

// RechargeWalletLuaScript atomically credits a wallet with idempotency dedup.
//
// KEYS[1] = wallet:<uid>
// KEYS[2] = recharge_idem:<idempotency_key>
// ARGV[1] = amount_cents
// ARGV[2] = ttl_sec
//
// Returns {balance, 1} on duplicate and {new_balance, 0} on success.
const RechargeWalletLuaScript = `
local wallet_key = KEYS[1]
local idem_key = KEYS[2]
local amount_cents = tonumber(ARGV[1])
local ttl_sec = tonumber(ARGV[2])

if redis.call('EXISTS', idem_key) == 1 then
  local balance = tonumber(redis.call('GET', wallet_key) or '0')
  return {balance, 1}
end

local balance = tonumber(redis.call('GET', wallet_key) or '0')
local new_balance = balance + amount_cents
redis.call('SET', wallet_key, tostring(new_balance))
redis.call('SETEX', idem_key, ttl_sec, '1')
return {new_balance, 0}
`

const (
	// WalletKeyPrefix is the Redis key prefix for a user's wallet balance.
	WalletKeyPrefix = "wallet:"
	// GiftIdemKeyPrefix is the Redis key prefix for gift idempotency records.
	GiftIdemKeyPrefix = "gift_idem:"
	// RechargeIdemKeyPrefix is the Redis key prefix for recharge idempotency records.
	RechargeIdemKeyPrefix = "recharge_idem:"
	// GiftOutboxStreamKey is the Redis Stream key for atomic gift outbox entries.
	GiftOutboxStreamKey = "interact:gift:outbox"
	// GiftLedgerTopic is the Kafka topic for async billing ledger persistence.
	GiftLedgerTopic = "interact.gift.ledger"
	// DefaultIdempotencyTTL is the default idempotency record lifetime.
	DefaultIdempotencyTTL = 24 * time.Hour
)

// DeductGiftOutboxLuaScript atomically executes idempotency check, balance
// check, wallet DECRBY, idempotency SETEX and Redis Stream XADD outbox enqueue
// in a single atomic Lua transaction (DT-013).
//
// KEYS[1] = wallet:<uid>
// KEYS[2] = gift_idem:<idempotency_key>
// KEYS[3] = interact:gift:outbox
// ARGV[1] = total_cents
// ARGV[2] = ledger_id
// ARGV[3] = ttl_sec
// ARGV[4] = event_json
// ARGV[5] = broadcast_json
//
// Returns:
//
//	{0, balance, existing_ledger_id, ""}  on duplicate idempotency key
//	{-1, balance, "", ""}                 on insufficient balance
//	{1, new_balance, ledger_id, entry_id} on atomic deduct + outbox enqueue
const DeductGiftOutboxLuaScript = `
local wallet_key = KEYS[1]
local idem_key = KEYS[2]
local outbox_key = KEYS[3]
local total_cents = tonumber(ARGV[1])
local ledger_id = ARGV[2]
local ttl_sec = tonumber(ARGV[3])
local event_json = ARGV[4]
local broadcast_json = ARGV[5]

if redis.call('EXISTS', idem_key) == 1 then
  local existing_ledger_id = redis.call('GET', idem_key)
  local balance = tonumber(redis.call('GET', wallet_key) or '0')
  return {0, balance, existing_ledger_id, ''}
end

local balance = tonumber(redis.call('GET', wallet_key) or '0')
if balance < total_cents then
  return {-1, balance, '', ''}
end

local new_balance = redis.call('DECRBY', wallet_key, total_cents)
redis.call('SETEX', idem_key, ttl_sec, ledger_id)
local stream_id = redis.call('XADD', outbox_key, '*', 'ledger_id', ledger_id, 'event', event_json, 'broadcast', broadcast_json)
return {1, new_balance, ledger_id, stream_id}
`

type idemRecord struct {
	ledgerID  string
	expiresAt time.Time
}

// MemoryWalletEngine is a concurrency-safe in-memory WalletEngine that enforces
// exactly the same atomic deduction + idempotency semantics as
// DeductGiftLuaScript for local development and race tests.
type MemoryWalletEngine struct {
	// IdempotencyTTL controls how long a deduplication record remains valid.
	// Non-positive values fall back to DefaultIdempotencyTTL.
	IdempotencyTTL time.Duration

	mu        sync.Mutex
	balances  map[string]int64
	idem      map[string]idemRecord
	recharge  map[string]idemRecord
	outboxSeq int64
	outbox    []biz.GiftOutboxEntry
	nowFn     func() time.Time
}

var (
	_ biz.WalletEngine       = (*MemoryWalletEngine)(nil)
	_ biz.OutboxWalletEngine = (*MemoryWalletEngine)(nil)
	_ biz.GiftOutboxStore    = (*MemoryWalletEngine)(nil)
)

// NewMemoryWalletEngine constructs a MemoryWalletEngine seeded from INTERACT_SEED_BALANCES if provided.
func NewMemoryWalletEngine() *MemoryWalletEngine {
	e := &MemoryWalletEngine{
		IdempotencyTTL: DefaultIdempotencyTTL,
		balances:       make(map[string]int64),
		idem:           make(map[string]idemRecord),
		recharge:       make(map[string]idemRecord),
		nowFn:          time.Now,
	}
	if raw := strings.TrimSpace(os.Getenv("INTERACT_SEED_BALANCES")); raw != "" {
		for _, pair := range strings.Split(raw, ",") {
			kv := strings.SplitN(strings.TrimSpace(pair), ":", 2)
			if len(kv) != 2 {
				continue
			}
			uid := strings.TrimSpace(kv[0])
			cents, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
			if uid != "" && err == nil && cents >= 0 {
				e.balances[uid] = cents
			}
		}
	}
	return e
}

// NewMemoryWalletEngineWithBalances constructs a MemoryWalletEngine seeded with
// initial balances in cents.
func NewMemoryWalletEngineWithBalances(initialBalances map[string]int64) *MemoryWalletEngine {
	e := NewMemoryWalletEngine()
	for uid, cents := range initialBalances {
		e.balances[uid] = cents
	}
	return e
}

// SetBalance sets a user's wallet balance in cents.
func (e *MemoryWalletEngine) SetBalance(uid string, cents int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.balances == nil {
		e.balances = make(map[string]int64)
	}
	e.balances[uid] = cents
}

// Balance returns a user's current wallet balance in cents.
func (e *MemoryWalletEngine) Balance(uid string) int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.balances[uid]
}

// GetBalance returns a user's current wallet balance in cents.
func (e *MemoryWalletEngine) GetBalance(ctx context.Context, uid string) (int64, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return 0, fmt.Errorf("interact: user uid is required")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.balances[uid], nil
}

// Recharge credits a user's wallet idempotently and returns the new balance
// together with whether the idempotency key was deduplicated.
func (e *MemoryWalletEngine) Recharge(ctx context.Context, uid string, amountCents int64, idempotencyKey string) (int64, bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}
	}
	uid = strings.TrimSpace(uid)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if uid == "" || idempotencyKey == "" {
		return 0, false, fmt.Errorf("interact: user uid and idempotency key are required")
	}
	if amountCents < biz.MinWalletAmountCents || amountCents > biz.MaxWalletAmountCents {
		return 0, false, fmt.Errorf("interact: recharge amount out of range [%d,%d]", biz.MinWalletAmountCents, biz.MaxWalletAmountCents)
	}
	nowFn := e.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.balances == nil {
		e.balances = make(map[string]int64)
	}
	if e.recharge == nil {
		e.recharge = make(map[string]idemRecord)
	}
	if record, ok := e.recharge[idempotencyKey]; ok {
		if record.expiresAt.IsZero() || now.Before(record.expiresAt) {
			return e.balances[uid], true, nil
		}
		delete(e.recharge, idempotencyKey)
	}
	e.balances[uid] += amountCents
	ttl := e.IdempotencyTTL
	if ttl <= 0 {
		ttl = DefaultIdempotencyTTL
	}
	e.recharge[idempotencyKey] = idemRecord{expiresAt: now.Add(ttl)}
	return e.balances[uid], false, nil
}

// DeductGift atomically checks idempotency, verifies sufficient balance, then
// deducts totalCents and records the idempotency key with ledgerID.
func (e *MemoryWalletEngine) DeductGift(ctx context.Context, senderUID, idempotencyKey string, totalCents int64, ledgerID string) (biz.DeductResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return biz.DeductResult{}, err
		}
	}
	if senderUID == "" || idempotencyKey == "" || ledgerID == "" {
		return biz.DeductResult{}, fmt.Errorf("interact: sender uid, idempotency key and ledger id are required")
	}
	if totalCents <= 0 {
		return biz.DeductResult{}, fmt.Errorf("interact: total cents must be positive")
	}
	if totalCents > biz.MaxWalletAmountCents {
		return biz.DeductResult{}, fmt.Errorf("interact: total cents exceeds maximum %d", biz.MaxWalletAmountCents)
	}

	nowFn := e.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.balances == nil {
		e.balances = make(map[string]int64)
	}
	if e.idem == nil {
		e.idem = make(map[string]idemRecord)
	}

	if record, ok := e.idem[idempotencyKey]; ok {
		if record.expiresAt.IsZero() || now.Before(record.expiresAt) {
			return biz.DeductResult{
				Status:       biz.DeductStatusDuplicate,
				BalanceCents: e.balances[senderUID],
				LedgerID:     record.ledgerID,
			}, nil
		}
		delete(e.idem, idempotencyKey)
	}

	balance := e.balances[senderUID]
	if balance < totalCents {
		return biz.DeductResult{
			Status:       biz.DeductStatusInsufficient,
			BalanceCents: balance,
			LedgerID:     "",
		}, nil
	}

	newBalance := balance - totalCents
	e.balances[senderUID] = newBalance
	ttl := e.IdempotencyTTL
	if ttl <= 0 {
		ttl = DefaultIdempotencyTTL
	}
	e.idem[idempotencyKey] = idemRecord{
		ledgerID:  ledgerID,
		expiresAt: now.Add(ttl),
	}
	return biz.DeductResult{
		Status:       biz.DeductStatusSuccess,
		BalanceCents: newBalance,
		LedgerID:     ledgerID,
	}, nil
}

// SetClock overrides the clock used for idempotency TTL expiry (for tests).
func (e *MemoryWalletEngine) SetClock(nowFn func() time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if nowFn != nil {
		e.nowFn = nowFn
	}
}

// DeductGiftWithOutbox atomically deducts balance, writes the idempotency key
// and appends an outbox entry under a single mutex acquisition.
func (e *MemoryWalletEngine) DeductGiftWithOutbox(ctx context.Context, event biz.GiftLedgerEvent, broadcastPayload string) (biz.DeductResult, string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return biz.DeductResult{}, "", err
		}
	}
	if event.SenderUID == "" || event.IdempotencyKey == "" || event.LedgerID == "" {
		return biz.DeductResult{}, "", fmt.Errorf("interact: sender uid, idempotency key and ledger id are required")
	}
	if event.TotalCents <= 0 || event.TotalCents > biz.MaxWalletAmountCents {
		return biz.DeductResult{}, "", fmt.Errorf("interact: total cents out of range")
	}
	nowFn := e.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.balances == nil {
		e.balances = make(map[string]int64)
	}
	if e.idem == nil {
		e.idem = make(map[string]idemRecord)
	}
	if record, ok := e.idem[event.IdempotencyKey]; ok {
		if record.expiresAt.IsZero() || now.Before(record.expiresAt) {
			return biz.DeductResult{
				Status:       biz.DeductStatusDuplicate,
				BalanceCents: e.balances[event.SenderUID],
				LedgerID:     record.ledgerID,
			}, "", nil
		}
		delete(e.idem, event.IdempotencyKey)
	}

	balance := e.balances[event.SenderUID]
	if balance < event.TotalCents {
		return biz.DeductResult{
			Status:       biz.DeductStatusInsufficient,
			BalanceCents: balance,
		}, "", nil
	}

	newBalance := balance - event.TotalCents
	e.balances[event.SenderUID] = newBalance
	ttl := e.IdempotencyTTL
	if ttl <= 0 {
		ttl = DefaultIdempotencyTTL
	}
	e.idem[event.IdempotencyKey] = idemRecord{
		ledgerID:  event.LedgerID,
		expiresAt: now.Add(ttl),
	}
	e.outboxSeq++
	entryID := fmt.Sprintf("mem-outbox-%d", e.outboxSeq)
	e.outbox = append(e.outbox, biz.GiftOutboxEntry{
		ID:               entryID,
		Event:            event,
		BroadcastPayload: broadcastPayload,
		CreatedAt:        now,
	})
	return biz.DeductResult{
		Status:       biz.DeductStatusSuccess,
		BalanceCents: newBalance,
		LedgerID:     event.LedgerID,
	}, entryID, nil
}

// ClaimPending returns up to limit unacknowledged outbox entries in FIFO order.
func (e *MemoryWalletEngine) ClaimPending(ctx context.Context, limit int) ([]biz.GiftOutboxEntry, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.outbox) == 0 {
		return nil, nil
	}
	n := len(e.outbox)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]biz.GiftOutboxEntry, n)
	copy(out, e.outbox[:n])
	return out, nil
}

// Ack removes an acknowledged outbox entry by ID.
func (e *MemoryWalletEngine) Ack(ctx context.Context, entryID string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, item := range e.outbox {
		if item.ID == entryID {
			e.outbox = append(e.outbox[:i], e.outbox[i+1:]...)
			return nil
		}
	}
	return nil
}

// PendingCount returns the number of unacknowledged outbox entries.
func (e *MemoryWalletEngine) PendingCount(ctx context.Context) (int, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.outbox), nil
}

// MemoryKafkaProducer is an in-memory KafkaProducer that records emitted gift
// ledger events for tests. Production implementations should publish to
// GiftLedgerTopic with idempotent producer settings and acks=all.
type MemoryKafkaProducer struct {
	mu     sync.RWMutex
	events []biz.GiftLedgerEvent
}

var _ biz.KafkaProducer = (*MemoryKafkaProducer)(nil)

// NewMemoryKafkaProducer constructs an empty MemoryKafkaProducer.
func NewMemoryKafkaProducer() *MemoryKafkaProducer {
	return &MemoryKafkaProducer{}
}

// ProduceGiftLedger records a gift ledger event.
func (p *MemoryKafkaProducer) ProduceGiftLedger(ctx context.Context, event biz.GiftLedgerEvent) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.events = append(p.events, event)
	p.mu.Unlock()
	return nil
}

// Events returns a snapshot of recorded ledger events in produce order.
func (p *MemoryKafkaProducer) Events() []biz.GiftLedgerEvent {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]biz.GiftLedgerEvent(nil), p.events...)
}

// Count returns the number of recorded ledger events.
func (p *MemoryKafkaProducer) Count() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.events)
}

// NewInteractConfig loads interact runtime configuration from environment
// variables with local-development defaults. Secrets are never logged.
func NewInteractConfig() biz.InteractConfig {
	wsURL := os.Getenv("INTERACT_WS_URL")
	if wsURL == "" {
		wsURL = os.Getenv("CENTRIFUGO_WS_URL")
	}
	if wsURL == "" {
		wsURL = "ws://localhost:8000/connection/websocket"
	}
	secret := os.Getenv("CENTRIFUGO_TOKEN_HMAC_SECRET")
	if secret == "" {
		secret = os.Getenv("INTERACT_WS_TOKEN_SECRET")
	}
	if secret == "" {
		// Local development fallback matching local-infra/configs/centrifugo.json.
		secret = "local_dev_jwt_secret_change_in_prod"
	}
	ttl := time.Hour
	if raw := os.Getenv("INTERACT_WS_TOKEN_TTL"); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			ttl = parsed
		}
	}
	return biz.InteractConfig{
		WSURL:       wsURL,
		TokenSecret: secret,
		TokenTTL:    ttl,
	}
}

// NewCentrifugoPublisher builds the internal broadcast publisher. Local/dev and
// integration tests use the Centrifugo HTTP API; production must point at the
// Centrifugo gRPC API endpoint (grpc_api_port 10000) configured with
// grpc_api_key instead, keeping the grpc_api_key in injected secrets only.
func NewCentrifugoPublisher() *centrifugo.HTTPAPIPublisher {
	baseURL := os.Getenv("CENTRIFUGO_API_URL")
	if baseURL == "" {
		baseURL = "http://localhost:8000"
	}
	apiKey := os.Getenv("CENTRIFUGO_API_KEY")
	if apiKey == "" {
		apiKey = "local_dev_http_api_key"
	}
	return centrifugo.NewHTTPAPIPublisher(baseURL, apiKey)
}
