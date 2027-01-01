package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/bff-web"
	"github.com/media-project/media-project/app/gslb-cdn"
	"github.com/media-project/media-project/app/interact"
	"github.com/media-project/media-project/app/live-ctrl"
	"github.com/media-project/media-project/app/qoe-ingest"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/middleware"
	"github.com/media-project/media-project/pkg/moderation"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type chaosStack struct {
	gslb     *gslbcdn.LoopbackServer
	qoe      *qoeingest.LoopbackServer
	live     *livectrl.LoopbackServer
	interact *interact.LoopbackServer
	bff      *bffweb.LoopbackServer
}

func startChaosStack(tb testing.TB, interactAddrOverride string) *chaosStack {
	tb.Helper()

	gslbSrv, err := gslbcdn.StartLoopback(config.NewHotConfigStore())
	if err != nil {
		tb.Fatalf("start gslb-cdn loopback: %v", err)
	}
	tb.Cleanup(gslbSrv.Stop)

	qoeSrv, err := qoeingest.StartLoopback(gslbSrv.GRPCAddr)
	if err != nil {
		tb.Fatalf("start qoe-ingest loopback: %v", err)
	}
	tb.Cleanup(qoeSrv.Stop)

	liveSrv, err := livectrl.StartLoopback()
	if err != nil {
		tb.Fatalf("start live-ctrl loopback: %v", err)
	}
	tb.Cleanup(liveSrv.Stop)

	var interactSrv *interact.LoopbackServer
	interactAddr := interactAddrOverride
	if interactAddr == "" {
		interactSrv, err = interact.StartLoopback()
		if err != nil {
			tb.Fatalf("start interact loopback: %v", err)
		}
		tb.Cleanup(interactSrv.Stop)
		interactAddr = interactSrv.GRPCAddr
	}

	bffSrv, err := bffweb.StartLoopback(bffweb.DownstreamEndpoints{
		LiveAddr:     liveSrv.GRPCAddr,
		GslbAddr:     gslbSrv.GRPCAddr,
		InteractAddr: interactAddr,
	})
	if err != nil {
		tb.Fatalf("start bff-web loopback: %v", err)
	}
	tb.Cleanup(bffSrv.Stop)

	return &chaosStack{
		gslb:     gslbSrv,
		qoe:      qoeSrv,
		live:     liveSrv,
		interact: interactSrv,
		bff:      bffSrv,
	}
}

func newGRPCConn(tb testing.TB, addr string) *grpc.ClientConn {
	tb.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		tb.Fatalf("dial loopback gRPC %s: %v", addr, err)
	}
	tb.Cleanup(func() { _ = conn.Close() })
	return conn
}

func newLoopbackHTTPClient(tb testing.TB) *http.Client {
	tb.Helper()
	transport := &http.Transport{
		MaxIdleConns:        4096,
		MaxIdleConnsPerHost: 4096,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
	}
	tb.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Transport: transport,
		Timeout:   15 * time.Second,
	}
}

func signViewerToken(tb testing.TB, userID string) string {
	tb.Helper()
	token, err := middleware.SignJWT(middleware.UserClaims{
		UserID:  userID,
		Role:    "viewer",
		ExpUnix: time.Now().Add(time.Hour).Unix(),
	}, bffweb.LoopbackJWTSecret)
	if err != nil {
		tb.Fatalf("sign JWT for %s: %v", userID, err)
	}
	return token
}

func postProtoJSON(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	token string,
	req proto.Message,
	resp proto.Message,
) error {
	body, err := protojson.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return err
	}
	defer func() { _ = httpResp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if httpResp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s status=%d body=%s", endpoint, httpResp.StatusCode, string(respBody))
	}
	if resp == nil {
		return nil
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(respBody, resp); err != nil {
		return fmt.Errorf("unmarshal response: %w (body=%s)", err, string(respBody))
	}
	return nil
}

func enterLiveRoom(
	ctx context.Context,
	client *http.Client,
	baseURL, token, roomID, region, isp string,
) (*bffwebv1.EnterLiveRoomResponse, error) {
	query := url.Values{}
	query.Set("region", region)
	query.Set("isp", isp)
	endpoint := fmt.Sprintf("%s/api/v1/live/rooms/%s/enter?%s", baseURL, url.PathEscape(roomID), query.Encode())
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = httpResp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if httpResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s status=%d body=%s", endpoint, httpResp.StatusCode, string(body))
	}
	var resp bffwebv1.EnterLiveRoomResponse
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal enter room: %w", err)
	}
	return &resp, nil
}

func enterLiveRoomGRPC(
	ctx context.Context,
	client bffwebv1.BffWebServiceClient,
	token, roomID, region, isp string,
) (*bffwebv1.EnterLiveRoomResponse, error) {
	if token != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	}
	return client.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{
		RoomId: roomID,
		Region: region,
		Isp:    isp,
	})
}

func sendGiftGRPC(
	ctx context.Context,
	client bffwebv1.BffWebServiceClient,
	token, roomID, receiverUID, giftID, idempotencyKey string,
	quantity int32,
	unitPriceCents int64,
) (*bffwebv1.SendGiftResponse, error) {
	if token != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	}
	return client.SendGift(ctx, &bffwebv1.SendGiftRequest{
		RoomId:         roomID,
		ReceiverUid:    receiverUID,
		GiftId:         giftID,
		Quantity:       quantity,
		UnitPriceCents: unitPriceCents, //nolint:staticcheck // verify backward compatibility with legacy clients
		IdempotencyKey: idempotencyKey,
	})
}

func createLiveRoom(tb testing.TB, liveAddr string) string {
	tb.Helper()
	conn := newGRPCConn(tb, liveAddr)
	client := livev1.NewLiveServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-chaos",
		Title:       "chaos e2e room",
		MaxMicSlots: 8,
	})
	if err != nil {
		tb.Fatalf("create live room via loopback gRPC: %v", err)
	}
	if resp.GetRoom().GetRoomId() == "" {
		tb.Fatalf("create live room returned empty room_id")
	}
	return resp.GetRoom().GetRoomId()
}

func percentileDuration(sorted []time.Duration, percentile float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(percentile*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestChaos_QoeTriggersGslbFailoverEndToEnd(t *testing.T) {
	stack := startChaosStack(t, "")
	roomID := createLiveRoom(t, stack.live.GRPCAddr)
	client := newLoopbackHTTPClient(t)
	baseURL := "http://" + stack.bff.HTTPAddr
	ctx := context.Background()
	token := signViewerToken(t, "viewer-chaos")

	before, err := enterLiveRoom(ctx, client, baseURL, token, roomID, "cn-east", "telecom")
	if err != nil {
		t.Fatalf("initial EnterLiveRoom failed: %v", err)
	}
	if len(before.GetFlvLines()) < 2 || len(before.GetHlsLines()) < 2 {
		t.Fatalf("expected multi-CDN lines before failover, got flv=%d hls=%d",
			len(before.GetFlvLines()), len(before.GetHlsLines()))
	}
	faultyProvider := before.GetFlvLines()[0].GetProvider()
	backupProvider := before.GetFlvLines()[1].GetProvider()
	if faultyProvider == "" || backupProvider == "" || faultyProvider == backupProvider {
		t.Fatalf("unexpected initial CDN lines: primary=%q backup=%q", faultyProvider, backupProvider)
	}
	t.Logf("initial primary CDN=%s backup CDN=%s", faultyProvider, backupProvider)

	// Window 1: report 20 QoE samples with 10% stall rate via qoe-ingest HTTP.
	// GSLB hysteresis (M=3) must NOT prematurely remove faultyProvider on a single spike.
	endpoint := fmt.Sprintf("http://%s/qoe/v1/report", stack.qoe.HTTPAddr)
	nowMs := time.Now().UnixMilli()
	qoeReq := &qoev1.ReportQoeBatchRequest{}
	for i := 0; i < 20; i++ {
		event := &qoev1.QoeEvent{
			SessionId:   fmt.Sprintf("sess-%d", i),
			ResourceId:  roomID,
			CdnProvider: faultyProvider,
			Region:      "cn-east",
			Isp:         "telecom",
			TimestampMs: nowMs,
		}
		if i < 2 {
			event.StallCount = 1
			event.StallDurationMs = 800
		}
		qoeReq.Events = append(qoeReq.Events, event)
	}
	var qoeResp qoev1.ReportQoeBatchResponse
	if err := postProtoJSON(ctx, client, endpoint, "", qoeReq, &qoeResp); err != nil {
		t.Fatalf("report QoE batch failed: %v", err)
	}
	if qoeResp.GetAccepted() != 20 {
		t.Fatalf("QoE accepted = %d, want 20", qoeResp.GetAccepted())
	}
	mid, err := enterLiveRoom(ctx, client, baseURL, token, roomID, "cn-east", "telecom")
	if err != nil {
		t.Fatalf("EnterLiveRoom after 1st QoE batch failed: %v", err)
	}
	if mid.GetFlvLines()[0].GetProvider() != faultyProvider {
		t.Fatalf("expected hysteresis to keep %q active after only 1 window, got %q", faultyProvider, mid.GetFlvLines()[0].GetProvider())
	}

	// Windows 2 & 3: consecutive abnormal evaluations trigger M=3 GSLB failover.
	gslbConn := newGRPCConn(t, stack.gslb.GRPCAddr)
	gslbClient := gslbv1.NewGslbServiceClient(gslbConn)
	for round := 2; round <= 3; round++ {
		if _, err := gslbClient.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
			Provider:  faultyProvider,
			Region:    "cn-east",
			StallRate: 0.10,
			Degraded:  true,
		}); err != nil {
			t.Fatalf("UpdateCdnHealth window %d failed: %v", round, err)
		}
	}

	after, err := enterLiveRoom(ctx, client, baseURL, token, roomID, "cn-east", "telecom")
	if err != nil {
		t.Fatalf("EnterLiveRoom after QoE failover failed: %v", err)
	}
	if len(after.GetFlvLines()) == 0 || len(after.GetHlsLines()) == 0 {
		t.Fatalf("expected healthy CDN lines after failover, got flv=%d hls=%d",
			len(after.GetFlvLines()), len(after.GetHlsLines()))
	}
	for _, line := range append(append([]*gslbv1.SignedStreamLine{}, after.GetFlvLines()...), after.GetHlsLines()...) {
		if line.GetProvider() == faultyProvider {
			t.Fatalf("degraded CDN %q must be removed immediately, got lines=%v", faultyProvider, after.GetFlvLines())
		}
	}
	if got := after.GetFlvLines()[0].GetProvider(); got != backupProvider {
		t.Fatalf("primary CDN after failover = %q, want healthy backup %q", got, backupProvider)
	}
	if got := after.GetHlsLines()[0].GetProvider(); got != backupProvider {
		t.Fatalf("HLS primary CDN after failover = %q, want healthy backup %q", got, backupProvider)
	}
	t.Logf("failover complete: primary CDN switched %s -> %s", faultyProvider, backupProvider)
}

type timeoutInteractService struct {
	interactv1.UnimplementedInteractServiceServer
}

func (timeoutInteractService) IssueWsToken(
	context.Context,
	*interactv1.IssueWsTokenRequest,
) (*interactv1.IssueWsTokenResponse, error) {
	return nil, status.Error(codes.DeadlineExceeded, "simulated interact downstream timeout")
}

func startTimeoutInteractServer(tb testing.TB) string {
	tb.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen fake interact: %v", err)
	}
	srv := grpc.NewServer()
	interactv1.RegisterInteractServiceServer(srv, timeoutInteractService{})
	go func() {
		_ = srv.Serve(lis)
	}()
	tb.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	return lis.Addr().String()
}

func TestChaos_DownstreamOutageDegradesWithinSLA(t *testing.T) {
	interactAddr := startTimeoutInteractServer(t)
	stack := startChaosStack(t, interactAddr)
	roomID := createLiveRoom(t, stack.live.GRPCAddr)
	bffConn := newGRPCConn(t, stack.bff.GRPCAddr)
	client := bffwebv1.NewBffWebServiceClient(bffConn)
	token := signViewerToken(t, "viewer-outage")

	// Warm up downstream gRPC connections before measuring burst latency.
	if _, err := enterLiveRoomGRPC(context.Background(), client, token, roomID, "cn-east", "telecom"); err != nil {
		t.Fatalf("warm-up EnterLiveRoom failed: %v", err)
	}

	const totalRequests = 200
	type callResult struct {
		resp *bffwebv1.EnterLiveRoomResponse
		err  error
		dur  time.Duration
	}
	results := make([]callResult, totalRequests)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < totalRequests; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			begin := time.Now()
			resp, err := enterLiveRoomGRPC(context.Background(), client, token, roomID, "cn-east", "telecom")
			results[idx] = callResult{resp: resp, err: err, dur: time.Since(begin)}
		}(i)
	}
	close(start)
	wg.Wait()

	durations := make([]time.Duration, 0, totalRequests)
	degradedSuccess := 0
	for i, result := range results {
		if result.err != nil {
			t.Fatalf("request %d failed instead of degrading: %v", i, result.err)
		}
		resp := result.resp
		if resp == nil {
			t.Fatalf("request %d returned nil response", i)
		}
		if resp.GetRoom().GetRoomId() != roomID {
			t.Fatalf("request %d room_id = %q, want %q", i, resp.GetRoom().GetRoomId(), roomID)
		}
		if !containsString(resp.GetDegradedModules(), "interact") {
			t.Fatalf("request %d missing interact degradation marker: %v", i, resp.GetDegradedModules())
		}
		if resp.GetWs() != nil {
			t.Fatalf("request %d unexpectedly returned WS token during interact outage", i)
		}
		if len(resp.GetFlvLines()) == 0 || len(resp.GetHlsLines()) == 0 {
			t.Fatalf("request %d missing healthy CDN lines", i)
		}
		degradedSuccess++
		durations = append(durations, result.dur)
	}
	if degradedSuccess != totalRequests {
		t.Fatalf("degraded success = %d, want %d", degradedSuccess, totalRequests)
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p50 := percentileDuration(durations, 0.50)
	p99 := percentileDuration(durations, 0.99)
	maxLatency := durations[len(durations)-1]
	t.Logf("interact outage: %d/%d degraded success, P50=%s P99=%s max=%s",
		degradedSuccess, totalRequests, p50, p99, maxLatency)
	if p99 >= 200*time.Millisecond {
		t.Fatalf("P99 latency = %s, want < 200ms", p99)
	}
}

func TestChaos_HighConcurrencyGift2000Requests(t *testing.T) {
	stack := startChaosStack(t, "")
	if stack.interact == nil {
		t.Fatalf("expected real interact loopback server")
	}
	const (
		totalRequests  = 2000
		uniqueKeys     = 1000
		initialBalance = int64(100000)
		giftPrice      = int64(100)
		senderUID      = "sender-gift-chaos"
		roomID         = "room-gift-chaos"
		receiverUID    = "anchor-gift-chaos"
		giftID         = "heart"
	)
	stack.interact.SetWalletBalance(senderUID, initialBalance)

	bffConn := newGRPCConn(t, stack.bff.GRPCAddr)
	client := bffwebv1.NewBffWebServiceClient(bffConn)
	token := signViewerToken(t, senderUID)

	type callResult struct {
		resp *bffwebv1.SendGiftResponse
		err  error
	}
	results := make([]callResult, totalRequests)
	start := make(chan struct{})
	var wg sync.WaitGroup
	startTime := time.Now()
	for i := 0; i < totalRequests; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			key := fmt.Sprintf("gift-chaos-%d", idx%uniqueKeys)
			resp, err := sendGiftGRPC(
				context.Background(),
				client,
				token,
				roomID,
				receiverUID,
				giftID,
				key,
				1,
				giftPrice,
			)
			results[idx] = callResult{resp: resp, err: err}
		}(i)
	}
	close(start)
	wg.Wait()
	elapsed := time.Since(startTime)

	successCount := make([]int, uniqueKeys)
	duplicateCount := make([]int, uniqueKeys)
	successLedger := make([]string, uniqueKeys)
	duplicateLedger := make([]string, uniqueKeys)
	totalSuccesses := 0
	totalDuplicates := 0
	for i, result := range results {
		if result.err != nil {
			t.Fatalf("request %d failed: %v", i, result.err)
		}
		resp := result.resp
		if resp == nil || resp.GetLedgerId() == "" {
			t.Fatalf("request %d returned empty ledger id: %+v", i, resp)
		}
		keyIndex := i % uniqueKeys
		if resp.GetDeduplicated() {
			duplicateCount[keyIndex]++
			duplicateLedger[keyIndex] = resp.GetLedgerId()
			totalDuplicates++
		} else {
			successCount[keyIndex]++
			successLedger[keyIndex] = resp.GetLedgerId()
			totalSuccesses++
		}
	}
	if totalSuccesses != uniqueKeys || totalDuplicates != uniqueKeys {
		t.Fatalf("successes=%d duplicates=%d, want %d/%d", totalSuccesses, totalDuplicates, uniqueKeys, uniqueKeys)
	}
	for keyIndex := 0; keyIndex < uniqueKeys; keyIndex++ {
		if successCount[keyIndex] != 1 || duplicateCount[keyIndex] != 1 {
			t.Fatalf("idempotency key %d counts success=%d duplicate=%d, want 1/1",
				keyIndex, successCount[keyIndex], duplicateCount[keyIndex])
		}
		if successLedger[keyIndex] != duplicateLedger[keyIndex] {
			t.Fatalf("idempotency key %d ledger mismatch success=%q duplicate=%q",
				keyIndex, successLedger[keyIndex], duplicateLedger[keyIndex])
		}
	}

	finalBalance := stack.interact.WalletBalance(senderUID)
	if finalBalance != initialBalance-uniqueKeys*giftPrice {
		t.Fatalf("final balance = %d, want %d", finalBalance, initialBalance-uniqueKeys*giftPrice)
	}
	if finalBalance != 0 {
		t.Fatalf("expected exact balance conservation to 0 cents, got %d", finalBalance)
	}

	events := stack.interact.LedgerEvents()
	if stack.interact.LedgerCount() != uniqueKeys || len(events) != uniqueKeys {
		t.Fatalf("kafka ledger events = %d/%d, want %d", stack.interact.LedgerCount(), len(events), uniqueKeys)
	}
	if got := stack.interact.LedgerTotalCents(); got != initialBalance {
		t.Fatalf("kafka ledger total = %d, want %d", got, initialBalance)
	}
	seenLedgerIDs := make(map[string]struct{}, uniqueKeys)
	seenIdemKeys := make(map[string]struct{}, uniqueKeys)
	var eventTotal int64
	for _, event := range events {
		if event.TotalCents != giftPrice || event.Quantity != 1 || event.UnitPriceCents != giftPrice {
			t.Fatalf("unexpected ledger event amount: %+v", event)
		}
		if event.SenderUID != senderUID || event.ReceiverUID != receiverUID ||
			event.RoomID != roomID || event.GiftID != giftID {
			t.Fatalf("unexpected ledger event routing: %+v", event)
		}
		if _, dup := seenLedgerIDs[event.LedgerID]; dup {
			t.Fatalf("duplicate ledger id %q in kafka events", event.LedgerID)
		}
		seenLedgerIDs[event.LedgerID] = struct{}{}
		if _, dup := seenIdemKeys[event.IdempotencyKey]; dup {
			t.Fatalf("duplicate idempotency key %q in kafka events", event.IdempotencyKey)
		}
		seenIdemKeys[event.IdempotencyKey] = struct{}{}
		eventTotal += event.TotalCents
	}
	if eventTotal != initialBalance {
		t.Fatalf("sum of kafka ledger events = %d, want %d", eventTotal, initialBalance)
	}
	if got := stack.interact.PublishedGiftCount(roomID); got != uniqueKeys {
		t.Fatalf("gift broadcasts = %d, want %d", got, uniqueKeys)
	}
	t.Logf("gift chaos: %d requests (success=%d replay=%d) in %s, balance=%d, kafkaLedger=%d total=%d",
		totalRequests, totalSuccesses, totalDuplicates, elapsed, finalBalance, len(events), eventTotal)
}

func BenchmarkEnterLiveRoom(b *testing.B) {
	stack := startChaosStack(b, "")
	roomID := createLiveRoom(b, stack.live.GRPCAddr)
	conn := newGRPCConn(b, stack.bff.GRPCAddr)
	client := bffwebv1.NewBffWebServiceClient(conn)
	token := signViewerToken(b, "bench-viewer")

	if _, err := enterLiveRoomGRPC(context.Background(), client, token, roomID, "cn-east", "telecom"); err != nil {
		b.Fatalf("warm-up EnterLiveRoom failed: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			resp, err := enterLiveRoomGRPC(context.Background(), client, token, roomID, "cn-east", "telecom")
			if err != nil {
				b.Errorf("EnterLiveRoom failed: %v", err)
				return
			}
			if len(resp.GetFlvLines()) == 0 || len(resp.GetHlsLines()) == 0 {
				b.Errorf("EnterLiveRoom returned empty CDN lines")
				return
			}
		}
	})
}

func BenchmarkSendGift(b *testing.B) {
	stack := startChaosStack(b, "")
	if stack.interact == nil {
		b.Fatalf("expected real interact loopback server")
	}
	const (
		senderUID  = "bench-sender"
		receiverID = "bench-anchor"
		roomID     = "bench-gift-room"
		giftID     = "heart"
	)
	stack.interact.SetWalletBalance(senderUID, int64(1<<60))
	conn := newGRPCConn(b, stack.bff.GRPCAddr)
	client := bffwebv1.NewBffWebServiceClient(conn)
	token := signViewerToken(b, senderUID)

	var seq atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			key := "bench-gift-" + strconv.FormatInt(seq.Add(1), 10)
			resp, err := sendGiftGRPC(
				context.Background(),
				client,
				token,
				roomID,
				receiverID,
				giftID,
				key,
				1,
				100,
			)
			if err != nil {
				b.Errorf("SendGift failed: %v", err)
				return
			}
			if resp.GetLedgerId() == "" || resp.GetDeduplicated() {
				b.Errorf("unexpected SendGift response: %+v", resp)
				return
			}
		}
	})
}

func BenchmarkTrieModeration(b *testing.B) {
	words := make([]string, 0, 240)
	for i := 0; i < 220; i++ {
		words = append(words, fmt.Sprintf("badword%d", i))
	}
	words = append(words,
		"色情", "暴力", "涉黄", "血腥", "政治敏感", "诈骗", "赌博", "违禁品",
		"adult", "violence", "gambling", "fraud", "weapon", "explicit",
		"threat", "harassment", "spam", "phishing", "illegal", "counterfeit",
	)
	filter := moderation.NewTrieFilter(words)
	if filter.WordCount() < len(words) {
		b.Fatalf("trie word count = %d, want at least %d", filter.WordCount(), len(words))
	}

	texts := make([]string, 0, 64)
	for i := 0; i < 32; i++ {
		texts = append(texts, fmt.Sprintf("welcome to live room %d enjoy the show", i))
	}
	for i := 0; i < 16; i++ {
		texts = append(texts, fmt.Sprintf("hello everyone check badword%d now", i*7%220))
	}
	for i := 0; i < 8; i++ {
		texts = append(texts, fmt.Sprintf("这是第%d条弹幕，恭喜主播", i))
	}
	for i := 0; i < 8; i++ {
		texts = append(texts, fmt.Sprintf("推广 badword%d 和 色情 内容", i*11%220))
	}

	var seq atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			text := texts[int(seq.Add(1))%len(texts)]
			result := filter.Check(text)
			if result.Hit != result.Matched {
				b.Errorf("inconsistent moderation result: %+v", result)
				return
			}
		}
	})
}

func BenchmarkGslbDispatch(b *testing.B) {
	gslbSrv, err := gslbcdn.StartLoopback(config.NewHotConfigStore())
	if err != nil {
		b.Fatalf("start gslb-cdn loopback: %v", err)
	}
	b.Cleanup(gslbSrv.Stop)
	conn := newGRPCConn(b, gslbSrv.GRPCAddr)
	client := gslbv1.NewGslbServiceClient(conn)
	req := &gslbv1.DispatchStreamRequest{
		ResourceId: "bench-room",
		ObjectPath: "/live/bench.flv",
		Kind:       gslbv1.StreamKind_STREAM_KIND_LIVE_FLV,
		Region:     "cn-east",
		Isp:        "telecom",
		UserUid:    "bench-user",
	}
	if _, err := client.DispatchStream(context.Background(), req); err != nil {
		b.Fatalf("warm-up DispatchStream failed: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			resp, err := client.DispatchStream(context.Background(), req)
			if err != nil {
				b.Errorf("DispatchStream failed: %v", err)
				return
			}
			if len(resp.GetLines()) == 0 {
				b.Errorf("DispatchStream returned no lines")
				return
			}
		}
	})
}
