package server_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/media-project/media-project/app/qoe-ingest/internal/data"
	"github.com/media-project/media-project/app/qoe-ingest/internal/server"
	"github.com/media-project/media-project/app/qoe-ingest/internal/service"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

type fakeGslbService struct {
	gslbv1.UnimplementedGslbServiceServer
	mu      sync.Mutex
	updates []*gslbv1.UpdateCdnHealthRequest
}

func (s *fakeGslbService) UpdateCdnHealth(
	_ context.Context,
	req *gslbv1.UpdateCdnHealthRequest,
) (*gslbv1.UpdateCdnHealthResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, &gslbv1.UpdateCdnHealthRequest{
		Provider:  req.GetProvider(),
		Region:    req.GetRegion(),
		StallRate: req.GetStallRate(),
		ErrorRate: req.GetErrorRate(),
		Degraded:  req.GetDegraded(),
	})
	return &gslbv1.UpdateCdnHealthResponse{Accepted: true}, nil
}

func (s *fakeGslbService) Updates() []*gslbv1.UpdateCdnHealthRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*gslbv1.UpdateCdnHealthRequest(nil), s.updates...)
}

func startFakeGslb(t *testing.T) (*fakeGslbService, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake gslb failed: %v", err)
	}
	fake := &fakeGslbService{}
	gsrv := grpc.NewServer()
	gslbv1.RegisterGslbServiceServer(gsrv, fake)
	go func() {
		_ = gsrv.Serve(lis)
	}()
	t.Cleanup(func() {
		gsrv.Stop()
		_ = lis.Close()
	})
	return fake, lis.Addr().String()
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestServers(t *testing.T, updater biz.GslbHealthUpdater, clock *testClock) (*server.Servers, *data.MemoryKafkaBatchProducer, *biz.QoeHealthEvaluator) {
	t.Helper()
	producer := data.NewMemoryKafkaBatchProducer()
	evaluator := biz.NewQoeHealthEvaluator(updater).WithClock(clock.Now)
	uc := biz.NewQoeUsecase(producer, evaluator).WithClock(clock.Now)
	svc := service.NewQoeService(uc)
	srvs := server.NewServers(server.ServerConfig{GRPCAddr: ":0", HTTPAddr: ":0"}, svc)
	return srvs, producer, evaluator
}

func postQoeJSON(t *testing.T, srvs *server.Servers, payload []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/qoe/v1/report", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(rec, req)
	return rec
}

func TestQoeServers_DualProtocolAndHTTPReportRoute(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1_700_000_000_000)}
	updater := data.NewGslbHealthUpdater()
	srvs, producer, _ := newTestServers(t, updater, clock)
	if srvs.GRPC == nil || srvs.HTTP == nil {
		t.Fatalf("expected both gRPC and HTTP servers")
	}
	if _, ok := srvs.GRPC.GetServiceInfo()["qoe.v1.QoeService"]; !ok {
		t.Fatalf("qoe.v1.QoeService not registered on gRPC server")
	}

	payload := `{"events":[
		{"resource_id":"vid-1","cdn_provider":"aliyun","region":"cn-east","ttff_ms":-50,"stall_count":-2,"stall_duration_ms":-100,"error_code":-1},
		{"resource_id":"","cdn_provider":"aliyun"},
		{"resource_id":"vid-2","cdn_provider":"tencent","region":"cn-east","ttff_ms":1200,"timestamp_ms":1699999999000}
	]}`
	rec := postQoeJSON(t, srvs, []byte(payload))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", rec.Code, rec.Body.String())
	}
	var parsed qoev1.ReportQoeBatchResponse
	if err := protojson.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal response failed: %v body=%s", err, rec.Body.String())
	}
	if parsed.GetAccepted() != 2 {
		t.Fatalf("accepted = %d, want 2", parsed.GetAccepted())
	}
	if producer.Count() != 2 {
		t.Fatalf("kafka events = %d, want 2", producer.Count())
	}
	events := producer.Events()
	first := events[0]
	if first.GetResourceId() != "vid-1" || first.GetCdnProvider() != "aliyun" {
		t.Fatalf("unexpected cleaned event: %+v", first)
	}
	if first.GetTtffMs() != 0 || first.GetStallCount() != 0 || first.GetStallDurationMs() != 0 || first.GetErrorCode() != 0 {
		t.Fatalf("negative fields were not clamped: %+v", first)
	}
	if first.GetTimestampMs() != clock.Now().UnixMilli() {
		t.Fatalf("missing timestamp = %d, want %d", first.GetTimestampMs(), clock.Now().UnixMilli())
	}
	if events[1].GetTimestampMs() != 1699999999000 {
		t.Fatalf("valid timestamp altered: %d", events[1].GetTimestampMs())
	}
}

func TestQoeServers_HealthDegradeAndRecoverClosedLoop(t *testing.T) {
	fakeGslb, addr := startFakeGslb(t)
	clock := &testClock{now: time.UnixMilli(1_700_000_000_000)}
	updater := data.NewGslbHealthUpdater().WithAddr(addr)
	srvs, producer, evaluator := newTestServers(t, updater, clock)

	buildEvents := func(count int, provider, region string, stalled bool) []byte {
		t.Helper()
		req := &qoev1.ReportQoeBatchRequest{}
		for i := 0; i < count; i++ {
			event := &qoev1.QoeEvent{
				SessionId:   fmt.Sprintf("sess-%d", i),
				ResourceId:  "vid-closed-loop",
				CdnProvider: provider,
				Region:      region,
				TimestampMs: clock.Now().UnixMilli(),
			}
			if stalled {
				event.StallCount = 1
				event.StallDurationMs = 800
			}
			req.Events = append(req.Events, event)
		}
		raw, err := protojson.Marshal(req)
		if err != nil {
			t.Fatalf("marshal request failed: %v", err)
		}
		return raw
	}

	// 20 samples, 2 stalled => stall_rate 10% > 5% => immediate degraded=true.
	rec := postQoeJSON(t, srvs, buildEvents(20, "aliyun", "cn-east", true))
	if rec.Code != http.StatusOK {
		t.Fatalf("degrade report status = %d body=%s", rec.Code, rec.Body.String())
	}
	updates := fakeGslb.Updates()
	if len(updates) != 1 {
		t.Fatalf("gslb updates after degrade = %d, want 1", len(updates))
	}
	degrade := updates[0]
	if !degrade.GetDegraded() || degrade.GetProvider() != "aliyun" || degrade.GetRegion() != "cn-east" {
		t.Fatalf("unexpected degrade callback: %+v", degrade)
	}
	if degrade.GetStallRate() <= 0.05 {
		t.Fatalf("stall_rate = %v, want > 0.05", degrade.GetStallRate())
	}
	if !evaluator.IsDegraded("aliyun", "cn-east") {
		t.Fatalf("evaluator should be degraded after breach")
	}

	// Advance beyond the 3-minute window and report healthy samples => recover.
	clock.Advance(3*time.Minute + time.Second)
	rec = postQoeJSON(t, srvs, buildEvents(20, "aliyun", "cn-east", false))
	if rec.Code != http.StatusOK {
		t.Fatalf("recover report status = %d body=%s", rec.Code, rec.Body.String())
	}
	updates = fakeGslb.Updates()
	if len(updates) != 2 {
		t.Fatalf("gslb updates after recovery = %d, want 2", len(updates))
	}
	recover := updates[1]
	if recover.GetDegraded() || recover.GetProvider() != "aliyun" || recover.GetRegion() != "cn-east" {
		t.Fatalf("unexpected recovery callback: %+v", recover)
	}
	if recover.GetStallRate() != 0 || recover.GetErrorRate() != 0 {
		t.Fatalf("recovery rates = stall %v error %v, want 0/0", recover.GetStallRate(), recover.GetErrorRate())
	}
	if evaluator.IsDegraded("aliyun", "cn-east") {
		t.Fatalf("evaluator should recover after healthy window")
	}
	if producer.Count() != 40 {
		t.Fatalf("kafka events = %d, want 40", producer.Count())
	}
}

func TestQoeServers_HealthAndLivenessProbes(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1_700_000_000_000)}
	srvs, _, _ := newTestServers(t, data.NewGslbHealthUpdater(), clock)
	for _, path := range []string{"/healthz", "/livez"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srvs.HTTP.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "ok" {
			t.Fatalf("GET %s = %d %q, want 200 ok", path, rec.Code, rec.Body.String())
		}
	}
}
