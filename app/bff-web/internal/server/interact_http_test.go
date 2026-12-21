package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/app/bff-web/internal/server"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

type routeMockInteract struct {
	interactv1.InteractServiceClient
	likeReq     *interactv1.SendLikeRequest
	walletReq   *interactv1.GetWalletBalanceRequest
	rechargeReq *interactv1.RechargeWalletRequest
	contribReq  *interactv1.GetRoomContributionsRequest
}

func (m *routeMockInteract) SendLike(_ context.Context, req *interactv1.SendLikeRequest, _ ...grpc.CallOption) (*interactv1.SendLikeResponse, error) {
	m.likeReq = req
	return &interactv1.SendLikeResponse{AggregatedWindowCount: 9}, nil
}

func (m *routeMockInteract) GetWalletBalance(_ context.Context, req *interactv1.GetWalletBalanceRequest, _ ...grpc.CallOption) (*interactv1.GetWalletBalanceResponse, error) {
	m.walletReq = req
	return &interactv1.GetWalletBalanceResponse{BalanceCents: 8800}, nil
}

func (m *routeMockInteract) RechargeWallet(_ context.Context, req *interactv1.RechargeWalletRequest, _ ...grpc.CallOption) (*interactv1.RechargeWalletResponse, error) {
	m.rechargeReq = req
	return &interactv1.RechargeWalletResponse{BalanceCents: 18800, Deduplicated: false}, nil
}

func (m *routeMockInteract) GetRoomContributions(_ context.Context, req *interactv1.GetRoomContributionsRequest, _ ...grpc.CallOption) (*interactv1.GetRoomContributionsResponse, error) {
	m.contribReq = req
	return &interactv1.GetRoomContributionsResponse{
		Entries: []*interactv1.RoomContribution{{UserUid: "u1", TotalCents: 100}},
	}, nil
}

func TestBffHTTPServer_InteractRoutes(t *testing.T) {
	const secret = "http-interact-test-secret"
	interact := &routeMockInteract{}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Interact: interact})
	srv := server.NewHTTPServer(":0", secret, true, service.NewBffService(uc))
	ts := httptest.NewServer(http.HandlerFunc(srv.ServeHTTP))
	defer ts.Close()

	do := func(t *testing.T, method, path, body string) (int, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, reader)
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("X-LinkMic-Guest-ID", "guest_peer2")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		payload, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body failed: %v", err)
		}
		return resp.StatusCode, payload
	}

	status, payload := do(t, http.MethodPost, "/api/v1/interact/rooms/room_1/likes", `{"count":3}`)
	if status != http.StatusOK {
		t.Fatalf("POST likes status = %d body=%s", status, payload)
	}
	var likeResp bffwebv1.SendLikeResponse
	if err := protojson.Unmarshal(payload, &likeResp); err != nil {
		t.Fatalf("decode like response: %v body=%s", err, payload)
	}
	if interact.likeReq.GetRoomId() != "room_1" || interact.likeReq.GetUserUid() != "guest_peer2" || interact.likeReq.GetCount() != 3 {
		t.Fatalf("unexpected like request: %+v", interact.likeReq)
	}
	if likeResp.GetAggregatedWindowCount() != 9 {
		t.Fatalf("like response = %+v", &likeResp)
	}

	status, payload = do(t, http.MethodGet, "/api/v1/interact/wallet", "")
	if status != http.StatusOK {
		t.Fatalf("GET wallet status = %d body=%s", status, payload)
	}
	var walletResp bffwebv1.GetWalletBalanceResponse
	if err := protojson.Unmarshal(payload, &walletResp); err != nil {
		t.Fatalf("decode wallet response: %v body=%s", err, payload)
	}
	if interact.walletReq.GetUserUid() != "guest_peer2" || walletResp.GetBalanceCents() != 8800 {
		t.Fatalf("unexpected wallet req=%+v resp=%+v", interact.walletReq, &walletResp)
	}

	status, payload = do(t, http.MethodPost, "/api/v1/interact/wallet/recharge", `{"amountCents":10000,"idempotencyKey":"rk-1"}`)
	if status != http.StatusOK {
		t.Fatalf("POST recharge status = %d body=%s", status, payload)
	}
	var rechargeResp bffwebv1.RechargeWalletResponse
	if err := protojson.Unmarshal(payload, &rechargeResp); err != nil {
		t.Fatalf("decode recharge response: %v body=%s", err, payload)
	}
	if interact.rechargeReq.GetUserUid() != "guest_peer2" ||
		interact.rechargeReq.GetAmountCents() != 10000 ||
		interact.rechargeReq.GetIdempotencyKey() != "rk-1" ||
		rechargeResp.GetBalanceCents() != 18800 {
		t.Fatalf("unexpected recharge req=%+v resp=%+v", interact.rechargeReq, &rechargeResp)
	}

	status, payload = do(t, http.MethodGet, "/api/v1/interact/rooms/room_1/contributions?limit=5", "")
	if status != http.StatusOK {
		t.Fatalf("GET contributions status = %d body=%s", status, payload)
	}
	var contribResp bffwebv1.GetRoomContributionsResponse
	if err := protojson.Unmarshal(payload, &contribResp); err != nil {
		t.Fatalf("decode contributions response: %v body=%s", err, payload)
	}
	if interact.contribReq.GetRoomId() != "room_1" || interact.contribReq.GetLimit() != 5 ||
		len(contribResp.GetEntries()) != 1 || contribResp.GetEntries()[0].GetUserUid() != "u1" {
		t.Fatalf("unexpected contributions req=%+v resp=%+v", interact.contribReq, &contribResp)
	}
}
