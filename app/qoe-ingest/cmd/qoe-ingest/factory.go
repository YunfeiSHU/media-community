package main

import (
	"os"
	"strings"

	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/media-project/media-project/app/qoe-ingest/internal/data"
	"github.com/media-project/media-project/app/qoe-ingest/internal/server"
	"github.com/media-project/media-project/app/qoe-ingest/internal/service"
)

type qoeRuntime struct {
	Servers  *server.Servers
	Consumer *data.ClickHouseQoeConsumer
	producer *data.RealKafkaBatchProducer
}

// Close releases the real Kafka producer owned by this runtime.
func (r *qoeRuntime) Close() {
	if r == nil {
		return
	}
	if r.producer != nil {
		_ = r.producer.Close()
	}
}

// initQoeRuntime switches to real Kafka/ClickHouse middleware when configured,
// otherwise preserving the original in-memory wire assembly.
func initQoeRuntime(cfg server.ServerConfig) (*qoeRuntime, error) {
	brokers := data.ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS"))
	clickHouseURL := strings.TrimSpace(os.Getenv("CLICKHOUSE_HTTP_URL"))
	if len(brokers) == 0 && clickHouseURL == "" {
		srvs, err := initQoeServers(cfg)
		if err != nil {
			return nil, err
		}
		return &qoeRuntime{Servers: srvs}, nil
	}

	rt := &qoeRuntime{}
	var producer biz.KafkaBatchProducer
	if len(brokers) > 0 {
		rt.producer = data.NewRealKafkaBatchProducerWithBrokers(brokers)
		producer = rt.producer
	} else {
		producer = data.NewMemoryKafkaBatchProducer()
	}
	updater := data.NewGslbHealthUpdater()
	evaluator := biz.NewQoeHealthEvaluator(updater)
	uc := biz.NewQoeUsecase(producer, evaluator)
	svc := service.NewQoeService(uc)
	rt.Servers = server.NewServers(cfg, svc)

	if len(brokers) > 0 && clickHouseURL != "" {
		consumer, err := data.NewClickHouseQoeConsumerFromEnv()
		if err != nil {
			rt.Close()
			return nil, err
		}
		rt.Consumer = consumer
	}
	return rt, nil
}
