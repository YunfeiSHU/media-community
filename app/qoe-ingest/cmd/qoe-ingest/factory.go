package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/media-project/media-project/app/qoe-ingest/internal/data"
	"github.com/media-project/media-project/app/qoe-ingest/internal/server"
	"github.com/media-project/media-project/app/qoe-ingest/internal/service"
	"github.com/redis/go-redis/v9"
)

type qoeRuntime struct {
	Servers         *server.Servers
	Consumer        *data.ClickHouseQoeConsumer
	ShadowEvaluator *data.ClickHouseShadowEvaluator
	producer        *data.RealKafkaBatchProducer
	rdb             *redis.Client
}

// Close releases the real Kafka producer and Redis client owned by this runtime.
func (r *qoeRuntime) Close() {
	if r == nil {
		return
	}
	if r.producer != nil {
		_ = r.producer.Close()
	}
	if r.rdb != nil {
		_ = r.rdb.Close()
	}
}

// initQoeRuntime switches to real Kafka/ClickHouse/Redis middleware when configured,
// otherwise preserving the original in-memory wire assembly.
func initQoeRuntime(cfg server.ServerConfig) (*qoeRuntime, error) {
	brokers := data.ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS"))
	clickHouseURL := strings.TrimSpace(os.Getenv("CLICKHOUSE_HTTP_URL"))
	if len(brokers) == 0 && (clickHouseURL != "" || strings.EqualFold(os.Getenv("APP_ENV"), "production") || strings.EqualFold(os.Getenv("APP_ENV"), "prod")) {
		return nil, fmt.Errorf("qoe: KAFKA_BROKERS required for production or ClickHouse")
	}
	rt := &qoeRuntime{}
	var producer biz.KafkaBatchProducer
	var reader service.QualityReader
	if len(brokers) > 0 {
		rt.producer = data.NewRealKafkaBatchProducerWithBrokers(brokers)
		producer = rt.producer
	} else {
		memory := data.NewMemoryKafkaBatchProducer()
		producer = memory
		reader = memory
	}
	// Live intake is observation-only. Explicit loopback tests inject an updater separately.
	if len(brokers) > 0 && clickHouseURL != "" {
		consumer, err := data.NewClickHouseQoeConsumerFromEnv()
		if err != nil {
			rt.Close()
			return nil, err
		}
		rt.Consumer = consumer
		reader = consumer

		var lease data.LeaderLease
		if redisAddr := strings.TrimSpace(os.Getenv("REDIS_ADDR")); redisAddr != "" {
			var opts *redis.Options
			if strings.Contains(redisAddr, "://") {
				opts, err = redis.ParseURL(redisAddr)
			} else {
				opts = &redis.Options{Addr: redisAddr}
			}
			if err != nil {
				rt.Close()
				return nil, fmt.Errorf("qoe: parse REDIS_ADDR: %w", err)
			}
			rt.rdb = redis.NewClient(opts)
			lease = data.NewRedisLeaderLease(rt.rdb, "")
		}
		rt.ShadowEvaluator = data.NewClickHouseShadowEvaluator(clickHouseURL, lease, data.NewGslbHealthUpdater())
	}
	svc := service.NewQoeService(biz.NewQoeUsecase(producer, nil)).WithQualityReader(reader)
	rt.Servers = server.NewServers(cfg, svc)
	return rt, nil
}
