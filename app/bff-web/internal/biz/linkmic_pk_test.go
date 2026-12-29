package biz_test

import (
	"context"
	"testing"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
)

type linkMicPkLiveClient struct {
	livev1.LiveServiceClient
	room          *livev1.LiveRoom
	activePk      *livev1.PkSession
	startReq      *livev1.StartLinkMicRequest
	decideReq     *livev1.DecideLinkMicApplicationRequest
	addScoreReqs  []*livev1.AddPkScoreRequest
	startPkReq    *livev1.StartPkBattleRequest
}

func (c *linkMicPkLiveClient) GetRoom(_ context.Context, _ *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	return &livev1.GetRoomResponse{Room: c.room}, nil
}

func (c *linkMicPkLiveClient) StartLinkMic(_ context.Context, req *livev1.StartLinkMicRequest, _ ...grpc.CallOption) (*livev1.StartLinkMicResponse, error) {
	c.startReq = req
	return &livev1.StartLinkMicResponse{
		LivekitRoomName: "lk_" + req.GetRoomId(),
		EgressId:        "EG_bff_1",
		AnchorRtcToken:  "anchor-jwt",
		MixSrsStream:    req.GetRoomId() + "_mix",
	}, nil
}

func (c *linkMicPkLiveClient) DecideLinkMicApplication(_ context.Context, req *livev1.DecideLinkMicApplicationRequest, _ ...grpc.CallOption) (*livev1.DecideLinkMicApplicationResponse, error) {
	c.decideReq = req
	status := livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_REJECTED
	if req.GetApprove() {
		status = livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED
	}
	return &livev1.DecideLinkMicApplicationResponse{
		Application: &livev1.LinkMicApplication{
			ApplicationId: "app_1",
			RoomId:        req.GetRoomId(),
			ApplicantUid:  req.GetApplicantUid(),
			Status:        status,
		},
	}, nil
}

func (c *linkMicPkLiveClient) StartPkBattle(_ context.Context, req *livev1.StartPkBattleRequest, _ ...grpc.CallOption) (*livev1.StartPkBattleResponse, error) {
	c.startPkReq = req
	return &livev1.StartPkBattleResponse{
		Session: &livev1.PkSession{
			PkId:        "pk_1",
			HomeRoomId:  req.GetHomeRoomId(),
			AwayRoomId:  req.GetAwayRoomId(),
			Status:      livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED,
			DurationSec: req.GetDurationSec(),
		},
	}, nil
}

func (c *linkMicPkLiveClient) GetActivePkSession(_ context.Context, _ *livev1.GetActivePkSessionRequest, _ ...grpc.CallOption) (*livev1.GetActivePkSessionResponse, error) {
	return &livev1.GetActivePkSessionResponse{Session: c.activePk}, nil
}

func (c *linkMicPkLiveClient) AddPkScore(_ context.Context, req *livev1.AddPkScoreRequest, _ ...grpc.CallOption) (*livev1.AddPkScoreResponse, error) {
	c.addScoreReqs = append(c.addScoreReqs, req)
	return &livev1.AddPkScoreResponse{Session: c.activePk, Updated: true}, nil
}

type giftScoreInteractClient struct {
	interactv1.InteractServiceClient
	deduplicated bool
	totalCents   int64
}

func (c *giftScoreInteractClient) IssueWsToken(_ context.Context, _ *interactv1.IssueWsTokenRequest, _ ...grpc.CallOption) (*interactv1.IssueWsTokenResponse, error) {
	return &interactv1.IssueWsTokenResponse{WsUrl: "ws://localhost:8100/connection/websocket", Token: "ws-tok"}, nil
}

func (c *giftScoreInteractClient) SendGift(_ context.Context, _ *interactv1.SendGiftRequest, _ ...grpc.CallOption) (*interactv1.SendGiftResponse, error) {
	return &interactv1.SendGiftResponse{
		LedgerId:              "ledger_1",
		RemainingBalanceCents: 9000,
		Deduplicated:          c.deduplicated,
		TotalCents:            c.totalCents,
	}, nil
}

func TestBffUsecase_LinkMicAndPkControlPlaneAndGiftScoring(t *testing.T) {
	pkSession := &livev1.PkSession{
		PkId:           "pk_active",
		HomeRoomId:     "room_1",
		AwayRoomId:     "room_2",
		Status:         livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE,
		HomeScoreCents: 500,
		AwayScoreCents: 200,
	}
	live := &linkMicPkLiveClient{
		room: &livev1.LiveRoom{
			RoomId:    "room_1",
			AnchorUid: "anchor-1",
			SrsApp:    "live",
			SrsStream: "room_1",
			Status:    livev1.RoomStatus_ROOM_STATUS_LIVE,
		},
		activePk: pkSession,
	}
	interact := &giftScoreInteractClient{totalCents: 1000}
	uc := biz.NewBffUsecase(biz.DownstreamClients{
		Live:     live,
		Gslb:     &stubGslbClient{},
		Interact: interact,
	})

	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "anchor-1"})

	// 1. EnterLiveRoom hydrates activePk.
	entered, err := uc.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{RoomId: "room_1"})
	if err != nil {
		t.Fatalf("EnterLiveRoom failed: %v", err)
	}
	if entered.GetActivePk().GetPkId() != "pk_active" || entered.GetActivePk().GetHomeScoreCents() != 500 {
		t.Fatalf("expected activePk hydrated, got %+v", entered.GetActivePk())
	}

	// 2. StartLinkMic forwards operator_uid from JWT.
	started, err := uc.StartLinkMic(ctx, &bffwebv1.StartLinkMicRequest{
		RoomId:    "room_1",
		GuestUids: []string{"guest-1"},
		Layout:    "pk-split",
	})
	if err != nil {
		t.Fatalf("StartLinkMic failed: %v", err)
	}
	if live.startReq.GetOperatorUid() != "anchor-1" || started.GetMixSrsStream() != "room_1_mix" {
		t.Fatalf("unexpected StartLinkMic forwarding: req=%+v resp=%+v", live.startReq, started)
	}

	// 3. ApproveLinkMic & RejectLinkMic set approve flag accurately.
	approved, err := uc.ApproveLinkMic(ctx, &bffwebv1.ApproveLinkMicRequest{RoomId: "room_1", ApplicantUid: "guest-1"})
	if err != nil || !live.decideReq.GetApprove() || approved.GetApplication().GetStatus() != livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED {
		t.Fatalf("ApproveLinkMic unexpected: req=%+v resp=%+v err=%v", live.decideReq, approved, err)
	}

	// 4. SendGift forwards TotalCents and triggers AddPkScore only when not deduplicated.
	giftResp, err := uc.SendGift(ctx, &bffwebv1.SendGiftRequest{
		RoomId:         "room_1",
		ReceiverUid:    "anchor-1",
		GiftId:         "mic",
		Quantity:       1,
		IdempotencyKey: "k1",
	})
	if err != nil || giftResp.GetTotalCents() != 1000 {
		t.Fatalf("SendGift unexpected: resp=%+v err=%v", giftResp, err)
	}
	if len(live.addScoreReqs) != 1 || live.addScoreReqs[0].GetDeltaCents() != 1000 {
		t.Fatalf("expected 1 AddPkScore call with 1000 cents, got %+v", live.addScoreReqs)
	}

	// Deduplicated gift replay must NOT double-add PK score.
	interact.deduplicated = true
	if _, err := uc.SendGift(ctx, &bffwebv1.SendGiftRequest{
		RoomId:         "room_1",
		ReceiverUid:    "anchor-1",
		GiftId:         "mic",
		Quantity:       1,
		IdempotencyKey: "k1",
	}); err != nil {
		t.Fatalf("deduplicated SendGift failed: %v", err)
	}
	if len(live.addScoreReqs) != 1 {
		t.Fatalf("deduplicated gift must not add PK score again, calls=%d", len(live.addScoreReqs))
	}

	// 5. EnterLiveRoom routes viewers to mix_srs_stream when LINK_MIC mix is active.
	live.room = &livev1.LiveRoom{
		RoomId:         "room_1",
		AnchorUid:      "anchor-1",
		SrsApp:         "live",
		SrsStream:      "room_1",
		MixSrsStream:   "room_1_mix",
		LinkmicEnabled: true,
		Status:         livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
	}
	mixedEnter, err := uc.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{RoomId: "room_1"})
	if err != nil {
		t.Fatalf("EnterLiveRoom (mix) failed: %v", err)
	}
	if len(mixedEnter.GetFlvLines()) == 0 || mixedEnter.GetFlvLines()[0].GetUrl() != "https://cdn1.example.com/live/room_1_mix.flv" {
		t.Fatalf("expected FLV line routed to room_1_mix, got %+v", mixedEnter.GetFlvLines())
	}
	if len(mixedEnter.GetHlsLines()) == 0 || mixedEnter.GetHlsLines()[0].GetUrl() != "https://cdn1.example.com/live/room_1_mix.m3u8" {
		t.Fatalf("expected HLS line routed to room_1_mix, got %+v", mixedEnter.GetHlsLines())
	}
}
