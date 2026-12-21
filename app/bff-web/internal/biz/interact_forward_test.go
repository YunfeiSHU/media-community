package biz_test

import (
	"context"
	"errors"
	"testing"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
)

type forwardInteractClient struct {
	interactv1.InteractServiceClient
	err            error
	sendLikeReq    *interactv1.SendLikeRequest
	walletReq      *interactv1.GetWalletBalanceRequest
	rechargeReq    *interactv1.RechargeWalletRequest
	contribReq     *interactv1.GetRoomContributionsRequest
	deadlineSeen   bool
	deadlineBudget time.Duration
}

func (c *forwardInteractClient) recordDeadline(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		c.deadlineSeen = true
		c.deadlineBudget = time.Until(deadline)
	}
}

func (c *forwardInteractClient) SendLike(ctx context.Context, req *interactv1.SendLikeRequest, _ ...grpc.CallOption) (*interactv1.SendLikeResponse, error) {
	c.recordDeadline(ctx)
	c.sendLikeReq = req
	if c.err != nil {
		return nil, c.err
	}
	return &interactv1.SendLikeResponse{AggregatedWindowCount: int64(req.GetCount()) + 4}, nil
}

func (c *forwardInteractClient) GetWalletBalance(ctx context.Context, req *interactv1.GetWalletBalanceRequest, _ ...grpc.CallOption) (*interactv1.GetWalletBalanceResponse, error) {
	c.recordDeadline(ctx)
	c.walletReq = req
	if c.err != nil {
		return nil, c.err
	}
	return &interactv1.GetWalletBalanceResponse{BalanceCents: 12345}, nil
}

func (c *forwardInteractClient) RechargeWallet(ctx context.Context, req *interactv1.RechargeWalletRequest, _ ...grpc.CallOption) (*interactv1.RechargeWalletResponse, error) {
	c.recordDeadline(ctx)
	c.rechargeReq = req
	if c.err != nil {
		return nil, c.err
	}
	return &interactv1.RechargeWalletResponse{BalanceCents: req.GetAmountCents() + 100, Deduplicated: true}, nil
}

func (c *forwardInteractClient) GetRoomContributions(ctx context.Context, req *interactv1.GetRoomContributionsRequest, _ ...grpc.CallOption) (*interactv1.GetRoomContributionsResponse, error) {
	c.recordDeadline(ctx)
	c.contribReq = req
	if c.err != nil {
		return nil, c.err
	}
	return &interactv1.GetRoomContributionsResponse{
		Entries: []*interactv1.RoomContribution{
			{UserUid: "u-top", TotalCents: 500},
			{UserUid: "u-second", TotalCents: 200},
		},
	}, nil
}

func TestBffUsecase_InteractForwarding(t *testing.T) {
	interact := &forwardInteractClient{}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Interact: interact})
	ctx := middleware.WithGuestID(context.Background(), "guest_peer2")

	likeResp, err := uc.SendLike(ctx, &bffwebv1.SendLikeRequest{RoomId: "room_1", Count: 3})
	if err != nil {
		t.Fatalf("SendLike failed: %v", err)
	}
	if likeResp.GetAggregatedWindowCount() != 7 {
		t.Fatalf("aggregated count = %d, want 7", likeResp.GetAggregatedWindowCount())
	}
	if interact.sendLikeReq.GetRoomId() != "room_1" || interact.sendLikeReq.GetUserUid() != "guest_peer2" || interact.sendLikeReq.GetCount() != 3 {
		t.Fatalf("unexpected SendLike request: %+v", interact.sendLikeReq)
	}

	walletResp, err := uc.GetWalletBalance(ctx, &bffwebv1.GetWalletBalanceRequest{})
	if err != nil {
		t.Fatalf("GetWalletBalance failed: %v", err)
	}
	if walletResp.GetBalanceCents() != 12345 || interact.walletReq.GetUserUid() != "guest_peer2" {
		t.Fatalf("unexpected wallet forwarding: resp=%+v req=%+v", walletResp, interact.walletReq)
	}

	rechargeResp, err := uc.RechargeWallet(ctx, &bffwebv1.RechargeWalletRequest{
		AmountCents:    10000,
		IdempotencyKey: "recharge-1",
	})
	if err != nil {
		t.Fatalf("RechargeWallet failed: %v", err)
	}
	if rechargeResp.GetBalanceCents() != 10100 || !rechargeResp.GetDeduplicated() {
		t.Fatalf("unexpected recharge response: %+v", rechargeResp)
	}
	if interact.rechargeReq.GetUserUid() != "guest_peer2" ||
		interact.rechargeReq.GetAmountCents() != 10000 ||
		interact.rechargeReq.GetIdempotencyKey() != "recharge-1" {
		t.Fatalf("unexpected recharge request: %+v", interact.rechargeReq)
	}

	contribResp, err := uc.GetRoomContributions(ctx, &bffwebv1.GetRoomContributionsRequest{
		RoomId: "room_1",
		Limit:  5,
	})
	if err != nil {
		t.Fatalf("GetRoomContributions failed: %v", err)
	}
	if interact.contribReq.GetRoomId() != "room_1" || interact.contribReq.GetLimit() != 5 {
		t.Fatalf("unexpected contributions request: %+v", interact.contribReq)
	}
	if len(contribResp.GetEntries()) != 2 || contribResp.GetEntries()[0].GetUserUid() != "u-top" ||
		contribResp.GetEntries()[1].GetTotalCents() != 200 {
		t.Fatalf("unexpected contributions response: %+v", contribResp.GetEntries())
	}
	assertAggDeadline(t, "InteractForwarding", interact.deadlineSeen, interact.deadlineBudget)

	authCtx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "auth-user"})
	if _, err := uc.GetWalletBalance(authCtx, &bffwebv1.GetWalletBalanceRequest{}); err != nil {
		t.Fatalf("authenticated GetWalletBalance failed: %v", err)
	}
	if interact.walletReq.GetUserUid() != "auth-user" {
		t.Fatalf("authenticated wallet uid = %q, want auth-user", interact.walletReq.GetUserUid())
	}
}

func TestBffUsecase_InteractForwardingErrorsAndNilGuards(t *testing.T) {
	downstreamErr := errors.New("interact unavailable")
	uc := biz.NewBffUsecase(biz.DownstreamClients{Interact: &forwardInteractClient{err: downstreamErr}})
	ctx := context.Background()
	calls := []struct {
		name string
		call func() error
	}{
		{
			name: "SendLike",
			call: func() error {
				_, err := uc.SendLike(ctx, &bffwebv1.SendLikeRequest{RoomId: "room_1", Count: 1})
				return err
			},
		},
		{
			name: "GetWalletBalance",
			call: func() error {
				_, err := uc.GetWalletBalance(ctx, &bffwebv1.GetWalletBalanceRequest{})
				return err
			},
		},
		{
			name: "RechargeWallet",
			call: func() error {
				_, err := uc.RechargeWallet(ctx, &bffwebv1.RechargeWalletRequest{AmountCents: 100, IdempotencyKey: "k"})
				return err
			},
		},
		{
			name: "GetRoomContributions",
			call: func() error {
				_, err := uc.GetRoomContributions(ctx, &bffwebv1.GetRoomContributionsRequest{RoomId: "room_1"})
				return err
			},
		},
	}
	for _, check := range calls {
		t.Run(check.name+" downstream error", func(t *testing.T) {
			if err := check.call(); err == nil || !errors.Is(err, downstreamErr) {
				t.Fatalf("expected downstream error, got %v", err)
			}
		})
	}

	nilUC := biz.NewBffUsecase(biz.DownstreamClients{})
	nilChecks := []struct {
		name string
		call func() error
	}{
		{
			name: "SendLike",
			call: func() error {
				_, err := nilUC.SendLike(ctx, &bffwebv1.SendLikeRequest{})
				return err
			},
		},
		{
			name: "GetWalletBalance",
			call: func() error {
				_, err := nilUC.GetWalletBalance(ctx, &bffwebv1.GetWalletBalanceRequest{})
				return err
			},
		},
		{
			name: "RechargeWallet",
			call: func() error {
				_, err := nilUC.RechargeWallet(ctx, &bffwebv1.RechargeWalletRequest{})
				return err
			},
		},
		{
			name: "GetRoomContributions",
			call: func() error {
				_, err := nilUC.GetRoomContributions(ctx, &bffwebv1.GetRoomContributionsRequest{})
				return err
			},
		},
	}
	for _, check := range nilChecks {
		t.Run(check.name+" nil client", func(t *testing.T) {
			if err := check.call(); !commonv1.IsErrorReasonUnspecified(err) {
				t.Fatalf("expected Unspecified nil-client error, got %v", err)
			}
		})
	}
}
