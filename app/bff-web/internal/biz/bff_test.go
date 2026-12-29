package biz_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	drmv1 "github.com/media-project/media-project/api/drm/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
)

type stubLiveClient struct {
	livev1.LiveServiceClient
	room *livev1.LiveRoom
}

func (s *stubLiveClient) GetRoom(_ context.Context, _ *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	return &livev1.GetRoomResponse{Room: s.room}, nil
}

type stubGslbClient struct {
	gslbv1.GslbServiceClient
	mu    sync.Mutex
	err   error
	calls int
}

func (s *stubGslbClient) DispatchStream(_ context.Context, req *gslbv1.DispatchStreamRequest, _ ...grpc.CallOption) (*gslbv1.DispatchStreamResponse, error) {
	s.mu.Lock()
	s.calls++
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	codec := commonv1.VideoCodec_VIDEO_CODEC_H264
	if req.GetHevcSupported() {
		codec = commonv1.VideoCodec_VIDEO_CODEC_H265
	}
	return &gslbv1.DispatchStreamResponse{
		Lines: []*gslbv1.SignedStreamLine{
			{Provider: "aliyun-cdn", Priority: 1, Url: "https://cdn1.example.com" + req.GetObjectPath(), Codec: codec},
			{Provider: "tencent-cdn", Priority: 2, Url: "https://cdn2.example.com" + req.GetObjectPath(), Codec: codec},
		},
	}, nil
}

type stubInteractClient struct {
	interactv1.InteractServiceClient
	err error
}

func (s *stubInteractClient) IssueWsToken(_ context.Context, _ *interactv1.IssueWsTokenRequest, _ ...grpc.CallOption) (*interactv1.IssueWsTokenResponse, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &interactv1.IssueWsTokenResponse{
		WsUrl: "ws://localhost:8100/connection/websocket",
		Token: "ws-jwt-123",
	}, nil
}

type stubVodClient struct {
	vodv1.VodServiceClient
	video                *vodv1.VideoAsset
	recordHistoryResp    *vodv1.RecordWatchHistoryResponse
	listHistoryResp      *vodv1.ListWatchHistoryResponse
	deleteHistoryResp    *vodv1.DeleteWatchHistoryItemResponse
	clearHistoryResp     *vodv1.ClearWatchHistoryResponse
	lastRecordHistoryReq *vodv1.RecordWatchHistoryRequest
	lastListHistoryReq   *vodv1.ListWatchHistoryRequest
	lastDeleteHistoryReq *vodv1.DeleteWatchHistoryItemRequest
	lastClearHistoryReq  *vodv1.ClearWatchHistoryRequest
	historyErr           error
	historyDeadlineSeen  bool
	historyCalls         int
}

func (s *stubVodClient) GetVideo(_ context.Context, _ *vodv1.GetVideoRequest, _ ...grpc.CallOption) (*vodv1.GetVideoResponse, error) {
	return &vodv1.GetVideoResponse{Video: s.video}, nil
}

func (s *stubVodClient) RecordWatchHistory(ctx context.Context, req *vodv1.RecordWatchHistoryRequest, _ ...grpc.CallOption) (*vodv1.RecordWatchHistoryResponse, error) {
	s.historyCalls++
	if _, ok := ctx.Deadline(); ok {
		s.historyDeadlineSeen = true
	}
	s.lastRecordHistoryReq = req
	if s.historyErr != nil {
		return nil, s.historyErr
	}
	if s.recordHistoryResp != nil {
		return s.recordHistoryResp, nil
	}
	return &vodv1.RecordWatchHistoryResponse{Item: &vodv1.WatchHistoryItem{
		UserUid: req.GetUserUid(),
		VideoId: req.GetVideoId(),
	}}, nil
}

func (s *stubVodClient) ListWatchHistory(ctx context.Context, req *vodv1.ListWatchHistoryRequest, _ ...grpc.CallOption) (*vodv1.ListWatchHistoryResponse, error) {
	s.historyCalls++
	if _, ok := ctx.Deadline(); ok {
		s.historyDeadlineSeen = true
	}
	s.lastListHistoryReq = req
	if s.historyErr != nil {
		return nil, s.historyErr
	}
	if s.listHistoryResp != nil {
		return s.listHistoryResp, nil
	}
	return &vodv1.ListWatchHistoryResponse{Items: []*vodv1.WatchHistoryItem{}, Page: &commonv1.PageResponse{Page: 1, PageSize: 20}}, nil
}

func (s *stubVodClient) DeleteWatchHistoryItem(ctx context.Context, req *vodv1.DeleteWatchHistoryItemRequest, _ ...grpc.CallOption) (*vodv1.DeleteWatchHistoryItemResponse, error) {
	s.historyCalls++
	if _, ok := ctx.Deadline(); ok {
		s.historyDeadlineSeen = true
	}
	s.lastDeleteHistoryReq = req
	if s.historyErr != nil {
		return nil, s.historyErr
	}
	if s.deleteHistoryResp != nil {
		return s.deleteHistoryResp, nil
	}
	return &vodv1.DeleteWatchHistoryItemResponse{Deleted: true}, nil
}

func (s *stubVodClient) ClearWatchHistory(ctx context.Context, req *vodv1.ClearWatchHistoryRequest, _ ...grpc.CallOption) (*vodv1.ClearWatchHistoryResponse, error) {
	s.historyCalls++
	if _, ok := ctx.Deadline(); ok {
		s.historyDeadlineSeen = true
	}
	s.lastClearHistoryReq = req
	if s.historyErr != nil {
		return nil, s.historyErr
	}
	if s.clearHistoryResp != nil {
		return s.clearHistoryResp, nil
	}
	return &vodv1.ClearWatchHistoryResponse{DeletedCount: 1}, nil
}

type stubDrmClient struct {
	drmv1.DrmServiceClient
	calls int
}

func (s *stubDrmClient) IssuePlayToken(_ context.Context, _ *drmv1.IssuePlayTokenRequest, _ ...grpc.CallOption) (*drmv1.IssuePlayTokenResponse, error) {
	s.calls++
	return &drmv1.IssuePlayTokenResponse{PlayToken: "drm-pt-1", ExpiresAtUnix: 9999999999}, nil
}

func TestBffUsecase_EnterLiveRoomDegradesGracefully(t *testing.T) {
	uc := biz.NewBffUsecase(biz.DownstreamClients{
		Live: &stubLiveClient{
			room: &livev1.LiveRoom{
				RoomId:    "room_1",
				SrsApp:    "live",
				SrsStream: "room_1",
				Status:    livev1.RoomStatus_ROOM_STATUS_LIVE,
			},
		},
		Gslb:     &stubGslbClient{},
		Interact: &stubInteractClient{err: errors.New("centrifugo unavailable")},
	})

	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-88"})
	resp, err := uc.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{
		RoomId:        "room_1",
		HevcSupported: true,
	})
	if err != nil {
		t.Fatalf("EnterLiveRoom should degrade instead of failing: %v", err)
	}
	if len(resp.GetFlvLines()) != 2 || len(resp.GetHlsLines()) != 2 {
		t.Fatalf("expected 2 CDN lines each, got flv=%d hls=%d", len(resp.GetFlvLines()), len(resp.GetHlsLines()))
	}
	if !slices.Contains(resp.GetDegradedModules(), "interact") {
		t.Fatalf("expected interact in degraded_modules, got %v", resp.GetDegradedModules())
	}
	if resp.GetAbrMasterHlsUrl() != "/api/v1/live/rooms/room_1/master.m3u8" {
		t.Fatalf("unexpected abr_master_hls_url: %q", resp.GetAbrMasterHlsUrl())
	}
	if slices.Contains(resp.GetDegradedModules(), "live-abr") {
		t.Fatalf("read-only EnterLiveRoom must not degrade live-abr, got %v", resp.GetDegradedModules())
	}
	if resp.GetAbrMode() != "pull_on_demand" {
		t.Fatalf("unexpected abr_mode: %q", resp.GetAbrMode())
	}
	if len(resp.GetAbrProfiles()) != 4 || resp.GetAbrProfiles()[0].GetQuality() != "origin" {
		t.Fatalf("expected full read-only fallback ladder, got %+v", resp.GetAbrProfiles())
	}
}

func TestBffUsecase_GetVodPlaybackAndHEVCGray(t *testing.T) {
	gslb := &stubGslbClient{}
	drm := &stubDrmClient{}
	uc := biz.NewBffUsecase(biz.DownstreamClients{
		Vod: &stubVodClient{
			video: &vodv1.VideoAsset{
				VideoId:          "vid_1",
				Status:           vodv1.VideoStatus_VIDEO_STATUS_READY,
				DashManifestPath: "vod/vid_1/manifest.mpd",
				HlsManifestPath:  "vod/vid_1/master.m3u8",
				DrmEnabled:       true,
			},
		},
		Gslb: gslb,
		Drm:  drm,
	})

	uc.SetHEVCGrayRate(0)
	resp, err := uc.GetVodPlayback(context.Background(), &bffwebv1.GetVodPlaybackRequest{
		VideoId:       "vid_1",
		HevcSupported: true,
	})
	if err != nil {
		t.Fatalf("GetVodPlayback failed: %v", err)
	}
	if resp.GetHevcEnabled() {
		t.Fatalf("expected hevc_enabled=false when gray rate is 0")
	}
	if resp.GetDrm() == nil || resp.GetDrm().GetPlayToken() != "drm-pt-1" {
		t.Fatalf("expected DRM play token, got %+v", resp.GetDrm())
	}
	if gslb.calls == 0 || drm.calls != 1 {
		t.Fatalf("expected READY playback to dispatch GSLB and issue DRM token, gslb=%d drm=%d", gslb.calls, drm.calls)
	}
}

func TestBffUsecase_GetVodPlaybackRejectsNonReadyStatuses(t *testing.T) {
	for _, status := range []vodv1.VideoStatus{
		vodv1.VideoStatus_VIDEO_STATUS_BLOCKED,
		vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
		vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		vodv1.VideoStatus_VIDEO_STATUS_AUDITING,
		vodv1.VideoStatus_VIDEO_STATUS_FAILED,
		vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED,
	} {
		t.Run(status.String(), func(t *testing.T) {
			gslb := &stubGslbClient{}
			drm := &stubDrmClient{}
			uc := biz.NewBffUsecase(biz.DownstreamClients{
				Vod: &stubVodClient{
					video: &vodv1.VideoAsset{
						VideoId:          "vid_not_ready",
						Status:           status,
						DashManifestPath: "vod/vid_not_ready/manifest.mpd",
						HlsManifestPath:  "vod/vid_not_ready/master.m3u8",
						DrmEnabled:       true,
					},
				},
				Gslb: gslb,
				Drm:  drm,
			})

			resp, err := uc.GetVodPlayback(context.Background(), &bffwebv1.GetVodPlaybackRequest{
				VideoId: "vid_not_ready",
			})
			if err == nil || resp != nil {
				t.Fatalf("expected non-READY playback rejection, got resp=%+v err=%v", resp, err)
			}
			if !commonv1.IsErrorReasonVideoNotFound(err) {
				t.Fatalf("expected VideoNotFound error, got %v", err)
			}
			if gslb.calls != 0 || drm.calls != 0 {
				t.Fatalf("non-READY playback must not call GSLB/DRM, gslb=%d drm=%d", gslb.calls, drm.calls)
			}
		})
	}
}

type multiGuestLiveClient struct {
	livev1.LiveServiceClient
	mu       sync.Mutex
	rooms    map[string][]string
	joinReqs []*livev1.JoinLinkMicRequest
	leaveReq []*livev1.LeaveLinkMicRequest
}

func newMultiGuestLiveClient() *multiGuestLiveClient {
	return &multiGuestLiveClient{rooms: make(map[string][]string)}
}

func (c *multiGuestLiveClient) JoinLinkMic(_ context.Context, req *livev1.JoinLinkMicRequest, _ ...grpc.CallOption) (*livev1.JoinLinkMicResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.joinReqs = append(c.joinReqs, req)
	uid := req.GetUserUid()
	roomID := req.GetRoomId()
	active := c.rooms[roomID]
	if !slices.Contains(active, uid) {
		active = append(active, uid)
		c.rooms[roomID] = active
	}
	return &livev1.JoinLinkMicResponse{
		LivekitRoomName: "lk_" + roomID,
		RtcToken:        "rtc_" + uid,
	}, nil
}

func (c *multiGuestLiveClient) LeaveLinkMic(_ context.Context, req *livev1.LeaveLinkMicRequest, _ ...grpc.CallOption) (*livev1.LeaveLinkMicResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leaveReq = append(c.leaveReq, req)
	roomID := req.GetRoomId()
	target := req.GetTargetUid()
	if target == "" {
		target = req.GetOperatorUid()
	}
	active := slices.DeleteFunc(c.rooms[roomID], func(uid string) bool {
		return uid == target
	})
	c.rooms[roomID] = active
	status := livev1.RoomStatus_ROOM_STATUS_LIVE
	if len(active) > 0 {
		status = livev1.RoomStatus_ROOM_STATUS_LINK_MIC
	}
	return &livev1.LeaveLinkMicResponse{
		Status:        status,
		ActiveMicUids: append([]string(nil), active...),
	}, nil
}

func (c *multiGuestLiveClient) activeUIDs(roomID string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.rooms[roomID]...)
}

func (c *multiGuestLiveClient) joinUIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	uids := make([]string, 0, len(c.joinReqs))
	for _, req := range c.joinReqs {
		uids = append(uids, req.GetUserUid())
	}
	return uids
}

func TestBffUsecase_CallerIdentityGuestBoundary(t *testing.T) {
	t.Run("valid guest header identity is forwarded and unauthenticated", func(t *testing.T) {
		live := newMultiGuestLiveClient()
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		ctx := middleware.WithGuestID(context.Background(), "guest_peer1")
		resp, err := uc.JoinLinkMic(ctx, &bffwebv1.JoinLinkMicRequest{RoomId: "room_guest_boundary"})
		if err != nil {
			t.Fatalf("JoinLinkMic failed: %v", err)
		}
		if resp.GetRtcToken() != "rtc_guest_peer1" {
			t.Fatalf("unexpected guest token: %q", resp.GetRtcToken())
		}
		if got := live.joinUIDs(); !slices.Equal(got, []string{"guest_peer1"}) {
			t.Fatalf("forwarded join uids = %v, want [guest_peer1]", got)
		}

		// A guest whose UID happens to equal the anchor_uid is still anonymous
		// and must never receive the stream key.
		room := &livev1.LiveRoom{
			RoomId:    "room_guest_anchor",
			AnchorUid: "guest_peer1",
			Title:     "guest anchor boundary",
			StreamKey: "sk_guest_boundary",
			Status:    livev1.RoomStatus_ROOM_STATUS_IDLE,
			SrsApp:    "live",
			SrsStream: "room_guest_anchor",
		}
		enterUC := biz.NewBffUsecase(biz.DownstreamClients{Live: &bugfixLiveClient{room: room}})
		enterResp, err := enterUC.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
		if err != nil {
			t.Fatalf("EnterLiveRoom failed: %v", err)
		}
		if enterResp.GetRoom().GetStreamKey() != "" {
			t.Fatalf("guest identity must be unauthenticated and redacted, got stream_key %q", enterResp.GetRoom().GetStreamKey())
		}
	})

	t.Run("invalid forged guest id falls back to legacy guest", func(t *testing.T) {
		live := newMultiGuestLiveClient()
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		ctx := middleware.WithGuestID(context.Background(), "anchor_1")
		if _, err := uc.JoinLinkMic(ctx, &bffwebv1.JoinLinkMicRequest{RoomId: "room_forged"}); err != nil {
			t.Fatalf("JoinLinkMic failed: %v", err)
		}
		if got := live.joinUIDs(); !slices.Equal(got, []string{"guest"}) {
			t.Fatalf("forged guest id must fall back to guest, got %v", got)
		}
	})

	t.Run("verified JWT claims take precedence over guest header context", func(t *testing.T) {
		live := newMultiGuestLiveClient()
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		ctx := middleware.WithGuestID(
			middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "user-77", IsVIP: true}),
			"guest_peer9",
		)
		resp, err := uc.JoinLinkMic(ctx, &bffwebv1.JoinLinkMicRequest{RoomId: "room_jwt_priority"})
		if err != nil {
			t.Fatalf("JoinLinkMic failed: %v", err)
		}
		if resp.GetRtcToken() != "rtc_user-77" {
			t.Fatalf("JWT identity must win, token = %q", resp.GetRtcToken())
		}
		if got := live.joinUIDs(); !slices.Equal(got, []string{"user-77"}) {
			t.Fatalf("forwarded join uids = %v, want [user-77]", got)
		}
	})

	t.Run("two guest_* identities occupy and release mic slots independently", func(t *testing.T) {
		live := newMultiGuestLiveClient()
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		const roomID = "room_two_guests"
		ctxA := middleware.WithGuestID(context.Background(), "guest_peerA")
		ctxB := middleware.WithGuestID(context.Background(), "guest_peerB")

		var wg sync.WaitGroup
		joinErrs := make([]error, 2)
		tokens := make([]string, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			resp, err := uc.JoinLinkMic(ctxA, &bffwebv1.JoinLinkMicRequest{RoomId: roomID})
			joinErrs[0] = err
			if resp != nil {
				tokens[0] = resp.GetRtcToken()
			}
		}()
		go func() {
			defer wg.Done()
			resp, err := uc.JoinLinkMic(ctxB, &bffwebv1.JoinLinkMicRequest{RoomId: roomID})
			joinErrs[1] = err
			if resp != nil {
				tokens[1] = resp.GetRtcToken()
			}
		}()
		wg.Wait()
		for index, err := range joinErrs {
			if err != nil {
				t.Fatalf("concurrent JoinLinkMic[%d] failed: %v", index, err)
			}
		}
		if slices.Contains(tokens, "") || tokens[0] == tokens[1] {
			t.Fatalf("expected distinct tokens per guest, got %v", tokens)
		}
		if active := live.activeUIDs(roomID); !slices.Contains(active, "guest_peerA") || !slices.Contains(active, "guest_peerB") || len(active) != 2 {
			t.Fatalf("expected both guest slots active, got %v", active)
		}

		leaveA, err := uc.LeaveLinkMic(ctxA, roomID, "", false)
		if err != nil {
			t.Fatalf("LeaveLinkMic guest_peerA failed: %v", err)
		}
		if slices.Contains(leaveA.GetActiveMicUids(), "guest_peerA") || !slices.Contains(leaveA.GetActiveMicUids(), "guest_peerB") {
			t.Fatalf("guest_peerA leave must only release its own slot, got %v", leaveA.GetActiveMicUids())
		}
		leaveB, err := uc.LeaveLinkMic(ctxB, roomID, "", false)
		if err != nil {
			t.Fatalf("LeaveLinkMic guest_peerB failed: %v", err)
		}
		if len(leaveB.GetActiveMicUids()) != 0 {
			t.Fatalf("guest_peerB leave must release last slot, got %v", leaveB.GetActiveMicUids())
		}

		live.mu.Lock()
		leaveReqs := append([]*livev1.LeaveLinkMicRequest(nil), live.leaveReq...)
		live.mu.Unlock()
		if len(leaveReqs) != 2 ||
			leaveReqs[0].GetOperatorUid() != "guest_peerA" || leaveReqs[0].GetTargetUid() != "guest_peerA" ||
			leaveReqs[1].GetOperatorUid() != "guest_peerB" || leaveReqs[1].GetTargetUid() != "guest_peerB" {
			t.Fatalf("unexpected leave requests: %+v", leaveReqs)
		}
	})
}

func TestStudioOwnerAndUnknownProbe(t *testing.T) {
	room := &livev1.LiveRoom{RoomId: "r", AnchorUid: "owner", StreamKey: "secret", ActiveMicUids: []string{"owner", "guest"}}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: &stubLiveClient{room: room}})
	for _, uid := range []string{"", "other", "owner"} {
		ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: uid})
		v, err := uc.Studio(ctx, "r", false)
		if uid != "owner" {
			if err == nil {
				t.Fatal("viewer read studio")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out := v.(map[string]any)
		if out["media"] != "unknown" || len(out["activeMicUids"].([]string)) != 1 || out["streamKey"] != nil {
			t.Fatal(out)
		}
	}
}
