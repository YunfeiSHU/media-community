package data

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

// QoeKafkaBatch is one recorded batch published to a Kafka topic.
type QoeKafkaBatch struct {
	Topic  string
	Events []*qoev1.QoeEvent
}

// MemoryKafkaBatchProducer is a concurrency-safe in-memory KafkaBatchProducer
// used for local development and tests. Production implementations publish to
// the "qoe.player.metrics" topic asynchronously; this service never touches
// PostgreSQL.
type MemoryKafkaBatchProducer struct {
	mu      sync.RWMutex
	batches []QoeKafkaBatch
}

var _ biz.KafkaBatchProducer = (*MemoryKafkaBatchProducer)(nil)

// NewMemoryKafkaBatchProducer constructs an empty MemoryKafkaBatchProducer.
func NewMemoryKafkaBatchProducer() *MemoryKafkaBatchProducer {
	return &MemoryKafkaBatchProducer{}
}

// ProduceQoeBatch records a sanitized batch, preserving topic and order.
func (p *MemoryKafkaBatchProducer) ProduceQoeBatch(ctx context.Context, topic string, events []*qoev1.QoeEvent) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if strings.TrimSpace(topic) == "" {
		return fmt.Errorf("qoe: kafka topic is required")
	}
	batch := QoeKafkaBatch{
		Topic:  topic,
		Events: make([]*qoev1.QoeEvent, 0, len(events)),
	}
	for _, event := range events {
		if event == nil {
			continue
		}
		batch.Events = append(batch.Events, cloneQoeEvent(event))
	}
	p.mu.Lock()
	p.batches = append(p.batches, batch)
	if len(p.batches) > 4096 {
		p.batches[0] = QoeKafkaBatch{}
		p.batches = p.batches[1:]
	}
	p.mu.Unlock()
	return nil
}

// Batches returns a defensive copy of all recorded batches.
func (p *MemoryKafkaBatchProducer) Batches() []QoeKafkaBatch {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]QoeKafkaBatch, 0, len(p.batches))
	for _, batch := range p.batches {
		events := make([]*qoev1.QoeEvent, 0, len(batch.Events))
		for _, event := range batch.Events {
			events = append(events, cloneQoeEvent(event))
		}
		out = append(out, QoeKafkaBatch{Topic: batch.Topic, Events: events})
	}
	return out
}

// Events returns a flattened snapshot of recorded events in publish order.
func (p *MemoryKafkaBatchProducer) Events() []*qoev1.QoeEvent {
	batches := p.Batches()
	total := 0
	for _, batch := range batches {
		total += len(batch.Events)
	}
	out := make([]*qoev1.QoeEvent, 0, total)
	for _, batch := range batches {
		out = append(out, batch.Events...)
	}
	return out
}

// Count returns the total number of recorded events across all batches.
func (p *MemoryKafkaBatchProducer) Count() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	total := 0
	for _, batch := range p.batches {
		total += len(batch.Events)
	}
	return total
}

func cloneQoeEvent(event *qoev1.QoeEvent) *qoev1.QoeEvent {
	if event == nil {
		return nil
	}
	if cloned, ok := proto.Clone(event).(*qoev1.QoeEvent); ok {
		return cloned
	}
	return nil
}

// GslbHealthUpdater invokes gslb-cdn.UpdateCdnHealth. When GSLB_GRPC_ADDR is
// configured it calls the gslb-cdn gRPC service; otherwise (local dev/tests)
// it only records the health updates in memory.
type GslbHealthUpdater struct {
	mu       sync.Mutex
	addr     string
	client   gslbv1.GslbServiceClient
	conn     *grpc.ClientConn
	requests []*gslbv1.UpdateCdnHealthRequest
}

var _ biz.GslbHealthUpdater = (*GslbHealthUpdater)(nil)

// NewGslbHealthUpdater constructs a GslbHealthUpdater configured from
// GSLB_GRPC_ADDR.
func NewGslbHealthUpdater() *GslbHealthUpdater {
	return &GslbHealthUpdater{
		addr: strings.TrimSpace(os.Getenv("GSLB_GRPC_ADDR")),
	}
}

// WithAddr overrides the gslb-cdn gRPC address (empty records locally only).
func (u *GslbHealthUpdater) WithAddr(addr string) *GslbHealthUpdater {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.addr = strings.TrimSpace(addr)
	return u
}

// UpdateCdnHealth records the callback and forwards it to gslb-cdn when a
// gRPC address is configured.
func (u *GslbHealthUpdater) UpdateCdnHealth(ctx context.Context, req *gslbv1.UpdateCdnHealthRequest) error {
	if req == nil {
		return fmt.Errorf("qoe: health update request is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cloned, ok := proto.Clone(req).(*gslbv1.UpdateCdnHealthRequest)
	if !ok {
		cloned = &gslbv1.UpdateCdnHealthRequest{Provider: req.GetProvider(), Region: req.GetRegion()}
	}
	u.mu.Lock()
	u.requests = append(u.requests, cloned)
	u.mu.Unlock()

	client, err := u.gslbClient()
	if err != nil {
		return err
	}
	if client == nil {
		return nil
	}
	callCtx := ctx
	if token := strings.TrimSpace(os.Getenv("GSLB_INTERNAL_AUTH_TOKEN")); token != "" {
		callCtx = metadata.AppendToOutgoingContext(callCtx,
			"x-internal-token", token,
			"x-caller-role", "qoe-ingest",
		)
	}
	resp, err := client.UpdateCdnHealth(callCtx, req)
	if err != nil {
		return fmt.Errorf("qoe: gslb update cdn health: %w", err)
	}
	if resp != nil && !resp.GetAccepted() {
		return fmt.Errorf("qoe: gslb rejected health update for %s/%s", req.GetProvider(), req.GetRegion())
	}
	return nil
}

// Requests returns a defensive snapshot of recorded health callbacks.
func (u *GslbHealthUpdater) Requests() []*gslbv1.UpdateCdnHealthRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]*gslbv1.UpdateCdnHealthRequest, 0, len(u.requests))
	for _, req := range u.requests {
		if cloned, ok := proto.Clone(req).(*gslbv1.UpdateCdnHealthRequest); ok {
			out = append(out, cloned)
		}
	}
	return out
}

func (u *GslbHealthUpdater) gslbClient() (gslbv1.GslbServiceClient, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.client != nil {
		return u.client, nil
	}
	if u.addr == "" {
		return nil, nil
	}
	conn, err := grpc.NewClient(u.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("qoe: dial gslb-cdn %s: %w", u.addr, err)
	}
	u.conn = conn
	u.client = gslbv1.NewGslbServiceClient(conn)
	return u.client, nil
}
