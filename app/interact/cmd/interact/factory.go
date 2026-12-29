package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/app/interact/internal/data"
	"github.com/media-project/media-project/app/interact/internal/server"
	"github.com/media-project/media-project/app/interact/internal/service"
	"github.com/media-project/media-project/pkg/config"
	"github.com/redis/go-redis/v9"
)

type interactRuntime struct {
	Servers     *server.Servers
	Consumer    *data.GiftLedgerConsumer
	OutboxRelay *biz.GiftOutboxRelay

	pool     *pgxpool.Pool
	rdb      *redis.Client
	producer *data.RealKafkaProducer
	closeFns []func()
}

// Close releases runtime resources owned by this factory assembly.
func (r *interactRuntime) Close() {
	if r == nil {
		return
	}
	for i := len(r.closeFns) - 1; i >= 0; i-- {
		r.closeFns[i]()
	}
}

// initInteractRuntime switches to Redis/Kafka/PostgreSQL middleware when the
// corresponding environment variables are configured, otherwise preserving
// the original in-memory wire assembly.
func initInteractRuntime(cfg server.ServerConfig) (*interactRuntime, error) {
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	redisAddr := strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	brokers := data.ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS"))
	if dsn == "" && redisAddr == "" && len(brokers) == 0 {
		srvs, err := initInteractServers(cfg)
		if err != nil {
			return nil, err
		}
		return &interactRuntime{Servers: srvs}, nil
	}

	rt := &interactRuntime{}
	fail := func(err error) (*interactRuntime, error) {
		rt.Close()
		return nil, err
	}

	initCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var pool *pgxpool.Pool
	if dsn != "" {
		var err error
		pool, err = pgxpool.New(initCtx, dsn)
		if err != nil {
			return fail(fmt.Errorf("interact: create postgres pool: %w", err))
		}
		rt.pool = pool
		rt.closeFns = append(rt.closeFns, pool.Close)
		if err := pool.Ping(initCtx); err != nil {
			return fail(fmt.Errorf("interact: ping postgres: %w", err))
		}
	}

	var rdb *redis.Client
	if redisAddr != "" {
		var opts *redis.Options
		var err error
		if strings.Contains(redisAddr, "://") {
			opts, err = redis.ParseURL(redisAddr)
		} else {
			opts = &redis.Options{Addr: redisAddr}
		}
		if err != nil {
			return fail(fmt.Errorf("interact: parse REDIS_ADDR: %w", err))
		}
		rdb = redis.NewClient(opts)
		rt.rdb = rdb
		rt.closeFns = append(rt.closeFns, func() { _ = rdb.Close() })
		if err := rdb.Ping(initCtx).Err(); err != nil {
			return fail(fmt.Errorf("interact: ping redis: %w", err))
		}
	}

	var (
		wallet      biz.WalletEngine
		outboxStore biz.GiftOutboxStore
	)
	switch {
	case rdb != nil:
		redisWallet := data.NewRedisWalletEngineWithClient(
			rdb, pool, data.ParseSeedBalances(os.Getenv("INTERACT_SEED_BALANCES")),
		)
		if err := redisWallet.Initialize(initCtx); err != nil {
			return fail(err)
		}
		wallet = redisWallet
		outboxStore = data.NewRedisGiftOutboxStore(rdb, "")
	case pool != nil:
		pgWallet := data.NewPostgresWalletEngineWithSeeds(
			pool, data.ParseSeedBalances(os.Getenv("INTERACT_SEED_BALANCES")),
		)
		if err := pgWallet.Initialize(initCtx); err != nil {
			return fail(err)
		}
		wallet = pgWallet
	default:
		memWallet := data.NewMemoryWalletEngine()
		wallet = memWallet
		outboxStore = memWallet
	}

	var producer biz.KafkaProducer
	if len(brokers) > 0 {
		rt.producer = data.NewRealKafkaProducerWithBrokers(brokers)
		producer = rt.producer
		rt.closeFns = append(rt.closeFns, func() { _ = rt.producer.Close() })
	} else {
		producer = data.NewMemoryKafkaProducer()
	}

	publisher := data.NewCentrifugoPublisher()
	aggregator := biz.NewLikeAggregator(publisher)
	if rdb != nil {
		aggregator = aggregator.WithDistributedStore(data.NewRedisLikeWindowStore(rdb, ""))
	}
	hotConfig := config.NewHotConfigStore()
	uc, err := biz.NewInteractUsecase(
		wallet,
		producer,
		publisher,
		aggregator,
		hotConfig,
		data.NewInteractConfig(),
	)
	if err != nil {
		return fail(err)
	}
	var contributions biz.ContributionStore
	if pool != nil {
		contributions = data.NewPostgresContributionStore(pool)
		uc = uc.
			WithModerationEventSink(data.NewPostgresModerationEventSink(pool)).
			WithContributionStore(contributions)
	}
	if outboxStore != nil {
		uc = uc.WithOutboxStore(outboxStore)
		rt.OutboxRelay = biz.NewGiftOutboxRelay(outboxStore, producer, publisher, contributions)
	}
	svc := service.NewInteractService(uc)
	rt.Servers = server.NewServers(cfg, svc, aggregator)
	if pool != nil && len(brokers) > 0 {
		rt.Consumer = data.NewGiftLedgerConsumerFromEnv(pool)
	}
	return rt, nil
}
