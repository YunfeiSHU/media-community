// Package interact exports the integration-test loopback assembly for interact.
package interact

import (
	"context"
	"net"
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	kratosgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/app/interact/internal/data"
	"github.com/media-project/media-project/app/interact/internal/service"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/media/centrifugo"
	"github.com/media-project/media-project/pkg/middleware"
)

const (
	loopbackWSURL       = "ws://127.0.0.1:8100/connection/websocket"
	loopbackTokenSecret = "integration-test-interact-ws-secret"
)

// GiftLedgerRecord is an exported view of one recorded billing ledger event.
type GiftLedgerRecord struct {
	LedgerID       string
	IdempotencyKey string
	RoomID         string
	SenderUID      string
	ReceiverUID    string
	GiftID         string
	Quantity       int32
	UnitPriceCents int64
	TotalCents     int64
}

// LoopbackServer is a running interact gRPC server bound to 127.0.0.1:0 with
// in-memory wallet, Kafka and Centrifugo publisher dependencies.
type LoopbackServer struct {
	GRPCAddr string

	wallet *data.MemoryWalletEngine
	kafka  *data.MemoryKafkaProducer
	pub    *centrifugo.MemoryPublisher
	agg    *biz.LikeAggregator
	server *kratosgrpc.Server
	lis    net.Listener
	cancel context.CancelFunc
}

// StartLoopback assembles interact and starts a loopback gRPC server.
func StartLoopback() (*LoopbackServer, error) {
	pub := centrifugo.NewMemoryPublisher()
	wallet := data.NewMemoryWalletEngine()
	kafka := data.NewMemoryKafkaProducer()
	agg := biz.NewLikeAggregator(pub)
	uc, err := biz.NewInteractUsecase(
		wallet,
		kafka,
		pub,
		agg,
		config.NewHotConfigStore(),
		biz.InteractConfig{
			WSURL:       loopbackWSURL,
			TokenSecret: loopbackTokenSecret,
			TokenTTL:    time.Hour,
		},
	)
	if err != nil {
		return nil, err
	}
	svc := service.NewInteractService(uc)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := kratosgrpc.NewServer(
		kratosgrpc.Address("127.0.0.1:0"),
		kratosgrpc.Listener(lis),
		kratosgrpc.Timeout(1500*time.Millisecond),
		kratosgrpc.Middleware(
			recovery.Recovery(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	interactv1.RegisterInteractServiceServer(srv, svc)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_ = srv.Start(ctx)
	}()
	return &LoopbackServer{
		GRPCAddr: lis.Addr().String(),
		wallet:   wallet,
		kafka:    kafka,
		pub:      pub,
		agg:      agg,
		server:   srv,
		lis:      lis,
		cancel:   cancel,
	}, nil
}

// SetWalletBalance seeds a sender wallet balance in cents.
func (s *LoopbackServer) SetWalletBalance(uid string, cents int64) {
	s.wallet.SetBalance(uid, cents)
}

// WalletBalance returns the current wallet balance in cents.
func (s *LoopbackServer) WalletBalance(uid string) int64 {
	return s.wallet.Balance(uid)
}

// LedgerEvents returns a snapshot of the Kafka billing ledger events.
func (s *LoopbackServer) LedgerEvents() []GiftLedgerRecord {
	events := s.kafka.Events()
	out := make([]GiftLedgerRecord, 0, len(events))
	for _, ev := range events {
		out = append(out, GiftLedgerRecord{
			LedgerID:       ev.LedgerID,
			IdempotencyKey: ev.IdempotencyKey,
			RoomID:         ev.RoomID,
			SenderUID:      ev.SenderUID,
			ReceiverUID:    ev.ReceiverUID,
			GiftID:         ev.GiftID,
			Quantity:       ev.Quantity,
			UnitPriceCents: ev.UnitPriceCents,
			TotalCents:     ev.TotalCents,
		})
	}
	return out
}

// LedgerCount returns the number of recorded Kafka billing ledger events.
func (s *LoopbackServer) LedgerCount() int {
	return s.kafka.Count()
}

// LedgerTotalCents returns the sum of all recorded ledger event amounts.
func (s *LoopbackServer) LedgerTotalCents() int64 {
	var total int64
	for _, ev := range s.kafka.Events() {
		total += ev.TotalCents
	}
	return total
}

// PublishedGiftCount returns the number of gift broadcasts for roomID.
func (s *LoopbackServer) PublishedGiftCount(roomID string) int {
	return len(s.pub.MessagesByChannel(centrifugo.GiftChannel(roomID)))
}

// Stop gracefully shuts down the loopback server and stops the aggregator.
func (s *LoopbackServer) Stop() {
	if s == nil {
		return
	}
	s.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.agg.Stop(ctx)
	_ = s.server.Stop(ctx)
	_ = s.lis.Close()
}
