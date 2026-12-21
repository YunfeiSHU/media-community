package biz_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
)

type bugfixLiveClient struct {
	livev1.LiveServiceClient
	room           *livev1.LiveRoom
	getRoomResp    *livev1.GetRoomResponse
	deadlineSeen   bool
	deadlineLeft   time.Duration
	leaveResp      *livev1.LeaveLinkMicResponse
	leaveErr       error
	leaveReq       *livev1.LeaveLinkMicRequest
	leaveDeadline  bool
	leaveDeadlineL time.Duration
}

func (c *bugfixLiveClient) recordDeadline(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		c.deadlineSeen = true
		c.deadlineLeft = time.Until(deadline)
	}
}

func (c *bugfixLiveClient) GetRoom(ctx context.Context, _ *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	c.recordDeadline(ctx)
	if c.getRoomResp != nil {
		return c.getRoomResp, nil
	}
	return &livev1.GetRoomResponse{Room: c.room}, nil
}

func (c *bugfixLiveClient) CreateRoom(ctx context.Context, req *livev1.CreateRoomRequest, _ ...grpc.CallOption) (*livev1.CreateRoomResponse, error) {
	c.recordDeadline(ctx)
	return &livev1.CreateRoomResponse{
		Room:    &livev1.LiveRoom{RoomId: "room_created", AnchorUid: req.GetAnchorUid(), Title: req.GetTitle()},
		PushUrl: "rtmp://localhost:1935/live/room_created?key=sk_created",
	}, nil
}

func (c *bugfixLiveClient) JoinLinkMic(ctx context.Context, _ *livev1.JoinLinkMicRequest, _ ...grpc.CallOption) (*livev1.JoinLinkMicResponse, error) {
	c.recordDeadline(ctx)
	return &livev1.JoinLinkMicResponse{LivekitRoomName: "lk_room_1", RtcToken: "rtc-token"}, nil
}

func (c *bugfixLiveClient) LeaveLinkMic(ctx context.Context, req *livev1.LeaveLinkMicRequest, _ ...grpc.CallOption) (*livev1.LeaveLinkMicResponse, error) {
	if deadline, ok := ctx.Deadline(); ok {
		c.leaveDeadline = true
		c.leaveDeadlineL = time.Until(deadline)
	}
	c.leaveReq = req
	if c.leaveErr != nil {
		return nil, c.leaveErr
	}
	if c.leaveResp != nil {
		return c.leaveResp, nil
	}
	return &livev1.LeaveLinkMicResponse{
		Status:        livev1.RoomStatus_ROOM_STATUS_LIVE,
		ActiveMicUids: []string{},
	}, nil
}

func (c *bugfixLiveClient) EnsureLiveABR(_ context.Context, _ *livev1.EnsureLiveABRRequest, _ ...grpc.CallOption) (*livev1.EnsureLiveABRResponse, error) {
	return &livev1.EnsureLiveABRResponse{
		Mode:         "off",
		SrsApp:       "live",
		MasterStream: "room_secure",
	}, nil
}

type bugfixVodClient struct {
	vodv1.VodServiceClient
	video        *vodv1.VideoAsset
	deadlineSeen bool
	deadlineLeft time.Duration
}

func (c *bugfixVodClient) recordDeadline(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		c.deadlineSeen = true
		c.deadlineLeft = time.Until(deadline)
	}
}

func (c *bugfixVodClient) GetVideo(ctx context.Context, _ *vodv1.GetVideoRequest, _ ...grpc.CallOption) (*vodv1.GetVideoResponse, error) {
	c.recordDeadline(ctx)
	return &vodv1.GetVideoResponse{Video: c.video}, nil
}

func (c *bugfixVodClient) ListVideos(ctx context.Context, _ *vodv1.ListVideosRequest, _ ...grpc.CallOption) (*vodv1.ListVideosResponse, error) {
	c.recordDeadline(ctx)
	return &vodv1.ListVideosResponse{
		Videos: []*vodv1.VideoAsset{c.video},
		Page:   &commonv1.PageResponse{Page: 1, PageSize: 20},
	}, nil
}

type bugfixInteractClient struct {
	interactv1.InteractServiceClient
}

func (c *bugfixInteractClient) IssueWsToken(_ context.Context, _ *interactv1.IssueWsTokenRequest, _ ...grpc.CallOption) (*interactv1.IssueWsTokenResponse, error) {
	return &interactv1.IssueWsTokenResponse{
		WsUrl: "ws://localhost:8100/connection/websocket",
		Token: "ws-token",
	}, nil
}

func TestBffUsecase_EnterLiveRoom_StreamKeyRedaction(t *testing.T) {
	room := &livev1.LiveRoom{
		RoomId:    "room_secure",
		AnchorUid: "anchor-1",
		Title:     "secure room",
		StreamKey: "sk_top_secret",
		Status:    livev1.RoomStatus_ROOM_STATUS_IDLE,
		SrsApp:    "live",
		SrsStream: "room_secure",
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{
		Live: &bugfixLiveClient{room: room},
	})

	viewerCtx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "viewer-1"})
	resp, err := uc.EnterLiveRoom(viewerCtx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
	if err != nil {
		t.Fatalf("viewer EnterLiveRoom failed: %v", err)
	}
	if resp.GetRoom().GetStreamKey() != "" {
		t.Fatalf("viewer must not receive anchor stream_key, got %q", resp.GetRoom().GetStreamKey())
	}
	if room.GetStreamKey() != "sk_top_secret" {
		t.Fatalf("redaction must clone room, original stream_key mutated to %q", room.GetStreamKey())
	}
	for _, module := range []string{"gslb-flv", "gslb-hls", "interact"} {
		if !containsString(resp.GetDegradedModules(), module) {
			t.Fatalf("nil client degradation missing %q: %v", module, resp.GetDegradedModules())
		}
	}
	if len(resp.GetFlvLines()) == 0 || len(resp.GetHlsLines()) == 0 {
		t.Fatalf("expected fallback CDN lines, got flv=%d hls=%d", len(resp.GetFlvLines()), len(resp.GetHlsLines()))
	}

	guestCtx := context.Background()
	guestResp, err := uc.EnterLiveRoom(guestCtx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
	if err != nil {
		t.Fatalf("guest EnterLiveRoom failed: %v", err)
	}
	if guestResp.GetRoom().GetStreamKey() != "" {
		t.Fatalf("anonymous guest must not receive stream_key, got %q", guestResp.GetRoom().GetStreamKey())
	}

	anchorCtx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "anchor-1"})
	anchorResp, err := uc.EnterLiveRoom(anchorCtx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
	if err != nil {
		t.Fatalf("anchor EnterLiveRoom failed: %v", err)
	}
	if anchorResp.GetRoom().GetStreamKey() != "sk_top_secret" {
		t.Fatalf("anchor must keep stream_key, got %q", anchorResp.GetRoom().GetStreamKey())
	}

	// Nil room response must be normalized to RoomNotFound.
	nilRoomUC := biz.NewBffUsecase(biz.DownstreamClients{
		Live: &bugfixLiveClient{getRoomResp: &livev1.GetRoomResponse{}},
	})
	if _, err := nilRoomUC.EnterLiveRoom(viewerCtx, &bffwebv1.EnterLiveRoomRequest{RoomId: "room_missing"}); !commonv1.IsErrorReasonRoomNotFound(err) {
		t.Fatalf("nil room error = %v, want RoomNotFound", err)
	}
}

func TestBffUsecase_EnterLiveRoom_AnonymousGuestAnchorRedacted(t *testing.T) {
	room := &livev1.LiveRoom{
		RoomId:    "room_guest_anchor",
		AnchorUid: "guest",
		Title:     "anonymous room",
		StreamKey: "sk_guest_secret",
		Status:    livev1.RoomStatus_ROOM_STATUS_IDLE,
		SrsApp:    "live",
		SrsStream: "room_guest_anchor",
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{
		Live: &bugfixLiveClient{room: room},
	})

	// Unauthenticated viewer must not inherit the implicit "guest" identity to
	// match the anonymous anchor and receive the stream key.
	viewerResp, err := uc.EnterLiveRoom(context.Background(), &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
	if err != nil {
		t.Fatalf("anonymous viewer EnterLiveRoom failed: %v", err)
	}
	if viewerResp.GetRoom().GetStreamKey() != "" {
		t.Fatalf("unauthenticated viewer must get empty stream_key, got %q", viewerResp.GetRoom().GetStreamKey())
	}
	if room.GetStreamKey() != "sk_guest_secret" {
		t.Fatalf("redaction must clone room, original stream_key mutated to %q", room.GetStreamKey())
	}

	// The authenticated anchor whose UID is "guest" still receives the key.
	anchorCtx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "guest"})
	anchorResp, err := uc.EnterLiveRoom(anchorCtx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
	if err != nil {
		t.Fatalf("authenticated anchor EnterLiveRoom failed: %v", err)
	}
	if anchorResp.GetRoom().GetStreamKey() != "sk_guest_secret" {
		t.Fatalf("authenticated anchor must keep stream_key, got %q", anchorResp.GetRoom().GetStreamKey())
	}
}

type emptyLinesGslbClient struct {
	gslbv1.GslbServiceClient
}

func (c *emptyLinesGslbClient) DispatchStream(_ context.Context, _ *gslbv1.DispatchStreamRequest, _ ...grpc.CallOption) (*gslbv1.DispatchStreamResponse, error) {
	return &gslbv1.DispatchStreamResponse{}, nil
}

func TestBffUsecase_EnterLiveRoom_GSLBEmptyOrNilDegrades(t *testing.T) {
	room := &livev1.LiveRoom{
		RoomId: "room_gslb", AnchorUid: "anchor-1", Title: "gslb room",
		Status: livev1.RoomStatus_ROOM_STATUS_IDLE, SrsApp: "live", SrsStream: "room_gslb",
	}
	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "viewer-gslb"})

	t.Run("empty lines degrade to origin fallback", func(t *testing.T) {
		uc := biz.NewBffUsecase(biz.DownstreamClients{
			Live:     &bugfixLiveClient{room: room},
			Gslb:     &emptyLinesGslbClient{},
			Interact: &bugfixInteractClient{},
		})
		resp, err := uc.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
		if err != nil {
			t.Fatalf("EnterLiveRoom failed: %v", err)
		}
		if len(resp.GetFlvLines()) != 1 || resp.GetFlvLines()[0].GetProvider() != "local-srs" {
			t.Fatalf("expected fallback FLV line, got %+v", resp.GetFlvLines())
		}
		if len(resp.GetHlsLines()) != 1 || resp.GetHlsLines()[0].GetProvider() != "local-srs" {
			t.Fatalf("expected fallback HLS line, got %+v", resp.GetHlsLines())
		}
		for _, module := range []string{"gslb-flv", "gslb-hls"} {
			if !containsString(resp.GetDegradedModules(), module) {
				t.Fatalf("missing degraded module %q: %v", module, resp.GetDegradedModules())
			}
		}
		if containsString(resp.GetDegradedModules(), "interact") {
			t.Fatalf("healthy interact must not be degraded: %v", resp.GetDegradedModules())
		}
	})

	t.Run("nil gslb and nil interact degrade with markers", func(t *testing.T) {
		uc := biz.NewBffUsecase(biz.DownstreamClients{
			Live: &bugfixLiveClient{room: room},
		})
		resp, err := uc.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()})
		if err != nil {
			t.Fatalf("EnterLiveRoom failed: %v", err)
		}
		if len(resp.GetFlvLines()) == 0 || len(resp.GetHlsLines()) == 0 {
			t.Fatalf("nil GSLB must return fallback lines")
		}
		for _, module := range []string{"gslb-flv", "gslb-hls", "interact"} {
			if !containsString(resp.GetDegradedModules(), module) {
				t.Fatalf("missing degraded module %q: %v", module, resp.GetDegradedModules())
			}
		}
		if resp.GetWs() != nil {
			t.Fatalf("nil interact must not return a WS token")
		}
	})
}

func TestBffUsecase_GetVodPlayback_GSLBEmptyOrNilDegrades(t *testing.T) {
	video := &vodv1.VideoAsset{
		VideoId:          "vid_gslb",
		Status:           vodv1.VideoStatus_VIDEO_STATUS_READY,
		DashManifestPath: "vod/vid_gslb/manifest.mpd",
		HlsManifestPath:  "vod/vid_gslb/master.m3u8",
	}
	req := &bffwebv1.GetVodPlaybackRequest{VideoId: video.GetVideoId()}

	t.Run("empty lines degrade", func(t *testing.T) {
		uc := biz.NewBffUsecase(biz.DownstreamClients{
			Vod:  &bugfixVodClient{video: video},
			Gslb: &emptyLinesGslbClient{},
		})
		resp, err := uc.GetVodPlayback(context.Background(), req)
		if err != nil {
			t.Fatalf("GetVodPlayback failed: %v", err)
		}
		if len(resp.GetDashLines()) != 1 || resp.GetDashLines()[0].GetProvider() != "local-origin" {
			t.Fatalf("expected fallback DASH line, got %+v", resp.GetDashLines())
		}
		if len(resp.GetHlsLines()) != 1 || resp.GetHlsLines()[0].GetProvider() != "local-origin" {
			t.Fatalf("expected fallback HLS line, got %+v", resp.GetHlsLines())
		}
		for _, module := range []string{"gslb-dash", "gslb-hls"} {
			if !containsString(resp.GetDegradedModules(), module) {
				t.Fatalf("missing degraded module %q: %v", module, resp.GetDegradedModules())
			}
		}
	})

	t.Run("gslb error degrades", func(t *testing.T) {
		uc := biz.NewBffUsecase(biz.DownstreamClients{
			Vod:  &bugfixVodClient{video: video},
			Gslb: &stubGslbClient{err: errors.New("gslb down")},
		})
		resp, err := uc.GetVodPlayback(context.Background(), req)
		if err != nil {
			t.Fatalf("GetVodPlayback failed: %v", err)
		}
		if len(resp.GetDashLines()) != 1 || len(resp.GetHlsLines()) != 1 {
			t.Fatalf("expected fallback lines, got dash=%d hls=%d", len(resp.GetDashLines()), len(resp.GetHlsLines()))
		}
		for _, module := range []string{"gslb-dash", "gslb-hls"} {
			if !containsString(resp.GetDegradedModules(), module) {
				t.Fatalf("missing degraded module %q: %v", module, resp.GetDegradedModules())
			}
		}
	})

	t.Run("nil gslb degrades", func(t *testing.T) {
		uc := biz.NewBffUsecase(biz.DownstreamClients{
			Vod: &bugfixVodClient{video: video},
		})
		resp, err := uc.GetVodPlayback(context.Background(), req)
		if err != nil {
			t.Fatalf("GetVodPlayback failed: %v", err)
		}
		if len(resp.GetDashLines()) == 0 || len(resp.GetHlsLines()) == 0 {
			t.Fatalf("nil GSLB must return fallback lines")
		}
		for _, module := range []string{"gslb-dash", "gslb-hls"} {
			if !containsString(resp.GetDegradedModules(), module) {
				t.Fatalf("missing degraded module %q: %v", module, resp.GetDegradedModules())
			}
		}
	})

	t.Run("nil drm degrades when drm enabled", func(t *testing.T) {
		drmVideo := &vodv1.VideoAsset{
			VideoId:          "vid_drm_nil",
			Status:           vodv1.VideoStatus_VIDEO_STATUS_READY,
			DashManifestPath: "vod/vid_drm_nil/manifest.mpd",
			HlsManifestPath:  "vod/vid_drm_nil/master.m3u8",
			DrmEnabled:       true,
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{
			Vod: &bugfixVodClient{video: drmVideo},
		})
		resp, err := uc.GetVodPlayback(context.Background(), &bffwebv1.GetVodPlaybackRequest{VideoId: drmVideo.GetVideoId()})
		if err != nil {
			t.Fatalf("GetVodPlayback failed: %v", err)
		}
		if !containsString(resp.GetDegradedModules(), "drm-license") {
			t.Fatalf("nil DRM client must mark drm-license degraded, got %v", resp.GetDegradedModules())
		}
	})
}

func TestBffUsecase_NilClientGuards(t *testing.T) {
	uc := biz.NewBffUsecase(biz.DownstreamClients{})
	ctx := context.Background()
	checks := []struct {
		name string
		call func() error
	}{
		{
			name: "ListVodVideos",
			call: func() error {
				_, err := uc.ListVodVideos(ctx, &bffwebv1.ListVodVideosRequest{})
				return err
			},
		},
		{
			name: "GetVodPlayback",
			call: func() error {
				_, err := uc.GetVodPlayback(ctx, &bffwebv1.GetVodPlaybackRequest{VideoId: "vid_1"})
				return err
			},
		},
		{
			name: "CreateLiveRoom",
			call: func() error {
				_, err := uc.CreateLiveRoom(ctx, &bffwebv1.CreateLiveRoomRequest{Title: "title"})
				return err
			},
		},
		{
			name: "EnterLiveRoom",
			call: func() error {
				_, err := uc.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{RoomId: "room_1"})
				return err
			},
		},
		{
			name: "JoinLinkMic",
			call: func() error {
				_, err := uc.JoinLinkMic(ctx, &bffwebv1.JoinLinkMicRequest{RoomId: "room_1"})
				return err
			},
		},
		{
			name: "LeaveLinkMic",
			call: func() error {
				_, err := uc.LeaveLinkMic(ctx, "room_1", "", false)
				return err
			},
		},
		{
			name: "SendDanmaku",
			call: func() error {
				_, err := uc.SendDanmaku(ctx, &bffwebv1.SendDanmakuRequest{RoomId: "room_1", Content: "hi"})
				return err
			},
		},
		{
			name: "SendGift",
			call: func() error {
				_, err := uc.SendGift(ctx, &bffwebv1.SendGiftRequest{RoomId: "room_1", GiftId: "gift_1"})
				return err
			},
		},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			err := check.call()
			if err == nil {
				t.Fatalf("%s with nil downstream must return error", check.name)
			}
			if !commonv1.IsErrorReasonUnspecified(err) {
				t.Fatalf("%s nil-client error = %v, want Unspecified", check.name, err)
			}
		})
	}
}

type deadlineInteractClient struct {
	interactv1.InteractServiceClient
	deadlineSeen bool
	deadlineLeft time.Duration
}

func (c *deadlineInteractClient) recordDeadline(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		c.deadlineSeen = true
		c.deadlineLeft = time.Until(deadline)
	}
}

func (c *deadlineInteractClient) IssueWsToken(ctx context.Context, _ *interactv1.IssueWsTokenRequest, _ ...grpc.CallOption) (*interactv1.IssueWsTokenResponse, error) {
	c.recordDeadline(ctx)
	return &interactv1.IssueWsTokenResponse{Token: "ws-token"}, nil
}

func (c *deadlineInteractClient) SendDanmaku(ctx context.Context, _ *interactv1.SendDanmakuRequest, _ ...grpc.CallOption) (*interactv1.SendDanmakuResponse, error) {
	c.recordDeadline(ctx)
	return &interactv1.SendDanmakuResponse{Accepted: true, MessageId: "m-1"}, nil
}

func (c *deadlineInteractClient) SendGift(ctx context.Context, _ *interactv1.SendGiftRequest, _ ...grpc.CallOption) (*interactv1.SendGiftResponse, error) {
	c.recordDeadline(ctx)
	return &interactv1.SendGiftResponse{LedgerId: "ledger-1"}, nil
}

func assertAggDeadline(t *testing.T, name string, seen bool, left time.Duration) {
	t.Helper()
	if !seen {
		t.Fatalf("%s downstream call missing timeout context", name)
	}
	if left <= 0 || left > 1500*time.Millisecond {
		t.Fatalf("%s downstream timeout remaining=%s, want (0, 1.5s]", name, left)
	}
}

func TestBffUsecase_DownstreamDeadlinesWithinAggTimeout(t *testing.T) {
	room := &livev1.LiveRoom{
		RoomId: "room_deadline", AnchorUid: "anchor-1", Title: "deadline",
		Status: livev1.RoomStatus_ROOM_STATUS_IDLE, SrsApp: "live", SrsStream: "room_deadline",
	}
	video := &vodv1.VideoAsset{
		VideoId: "vid_deadline", Status: vodv1.VideoStatus_VIDEO_STATUS_READY,
		DashManifestPath: "vod/vid_deadline/manifest.mpd", HlsManifestPath: "vod/vid_deadline/master.m3u8",
	}
	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "viewer-deadline"})

	t.Run("ListVodVideos", func(t *testing.T) {
		vod := &bugfixVodClient{video: video}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vod})
		if _, err := uc.ListVodVideos(ctx, &bffwebv1.ListVodVideosRequest{}); err != nil {
			t.Fatalf("ListVodVideos failed: %v", err)
		}
		assertAggDeadline(t, "ListVodVideos", vod.deadlineSeen, vod.deadlineLeft)
	})
	t.Run("GetVodPlayback", func(t *testing.T) {
		vod := &bugfixVodClient{video: video}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vod})
		if _, err := uc.GetVodPlayback(ctx, &bffwebv1.GetVodPlaybackRequest{VideoId: video.GetVideoId()}); err != nil {
			t.Fatalf("GetVodPlayback failed: %v", err)
		}
		assertAggDeadline(t, "GetVodPlayback", vod.deadlineSeen, vod.deadlineLeft)
	})
	t.Run("CreateLiveRoom", func(t *testing.T) {
		live := &bugfixLiveClient{room: room}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		if _, err := uc.CreateLiveRoom(ctx, &bffwebv1.CreateLiveRoomRequest{Title: "live"}); err != nil {
			t.Fatalf("CreateLiveRoom failed: %v", err)
		}
		assertAggDeadline(t, "CreateLiveRoom", live.deadlineSeen, live.deadlineLeft)
	})
	t.Run("EnterLiveRoom", func(t *testing.T) {
		live := &bugfixLiveClient{room: room}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		if _, err := uc.EnterLiveRoom(ctx, &bffwebv1.EnterLiveRoomRequest{RoomId: room.GetRoomId()}); err != nil {
			t.Fatalf("EnterLiveRoom failed: %v", err)
		}
		assertAggDeadline(t, "EnterLiveRoom", live.deadlineSeen, live.deadlineLeft)
	})
	t.Run("JoinLinkMic", func(t *testing.T) {
		live := &bugfixLiveClient{room: room}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		if _, err := uc.JoinLinkMic(ctx, &bffwebv1.JoinLinkMicRequest{RoomId: room.GetRoomId()}); err != nil {
			t.Fatalf("JoinLinkMic failed: %v", err)
		}
		assertAggDeadline(t, "JoinLinkMic", live.deadlineSeen, live.deadlineLeft)
	})
	t.Run("LeaveLinkMic", func(t *testing.T) {
		live := &bugfixLiveClient{room: room}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		if _, err := uc.LeaveLinkMic(ctx, room.GetRoomId(), "", false); err != nil {
			t.Fatalf("LeaveLinkMic failed: %v", err)
		}
		assertAggDeadline(t, "LeaveLinkMic", live.leaveDeadline, live.leaveDeadlineL)
	})
	t.Run("SendDanmaku", func(t *testing.T) {
		interact := &deadlineInteractClient{}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Interact: interact})
		if _, err := uc.SendDanmaku(ctx, &bffwebv1.SendDanmakuRequest{RoomId: "room_1", Content: "hi"}); err != nil {
			t.Fatalf("SendDanmaku failed: %v", err)
		}
		assertAggDeadline(t, "SendDanmaku", interact.deadlineSeen, interact.deadlineLeft)
	})
	t.Run("SendGift", func(t *testing.T) {
		interact := &deadlineInteractClient{}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Interact: interact})
		if _, err := uc.SendGift(ctx, &bffwebv1.SendGiftRequest{RoomId: "room_1", GiftId: "gift_1"}); err != nil {
			t.Fatalf("SendGift failed: %v", err)
		}
		assertAggDeadline(t, "SendGift", interact.deadlineSeen, interact.deadlineLeft)
	})
}

func TestBffUsecase_LeaveLinkMic_SelfAndAnchorControls(t *testing.T) {
	t.Run("self leave defaults target to operator", func(t *testing.T) {
		live := &bugfixLiveClient{leaveResp: &livev1.LeaveLinkMicResponse{
			Status:        livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
			ActiveMicUids: []string{"guest-2"},
		}}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "guest-self"})
		resp, err := uc.LeaveLinkMic(ctx, " room_link ", "   ", false)
		if err != nil {
			t.Fatalf("LeaveLinkMic self failed: %v", err)
		}
		if resp.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
			len(resp.GetActiveMicUids()) != 1 || resp.GetActiveMicUids()[0] != "guest-2" {
			t.Fatalf("unexpected response: %+v", resp)
		}
		if live.leaveReq == nil ||
			live.leaveReq.GetRoomId() != "room_link" ||
			live.leaveReq.GetOperatorUid() != "guest-self" ||
			live.leaveReq.GetTargetUid() != "guest-self" ||
			live.leaveReq.GetMuteOnly() {
			t.Fatalf("unexpected self-leave request: %+v", live.leaveReq)
		}
	})

	t.Run("anchor kick and mute preserve target", func(t *testing.T) {
		cases := []struct {
			name     string
			target   string
			muteOnly bool
		}{
			{name: "kick", target: "guest-9", muteOnly: false},
			{name: "mute", target: " guest-7 ", muteOnly: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				live := &bugfixLiveClient{leaveResp: &livev1.LeaveLinkMicResponse{
					Status:        livev1.RoomStatus_ROOM_STATUS_LIVE,
					ActiveMicUids: []string{"guest-1"},
				}}
				uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
				ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "anchor-1"})
				resp, err := uc.LeaveLinkMic(ctx, "room_link", tc.target, tc.muteOnly)
				if err != nil {
					t.Fatalf("LeaveLinkMic %s failed: %v", tc.name, err)
				}
				if resp.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
					t.Fatalf("unexpected response status: %v", resp.GetStatus())
				}
				wantTarget := tc.target
				if tc.name == "mute" {
					wantTarget = "guest-7"
				}
				if live.leaveReq == nil ||
					live.leaveReq.GetRoomId() != "room_link" ||
					live.leaveReq.GetOperatorUid() != "anchor-1" ||
					live.leaveReq.GetTargetUid() != wantTarget ||
					live.leaveReq.GetMuteOnly() != tc.muteOnly {
					t.Fatalf("unexpected %s request: %+v", tc.name, live.leaveReq)
				}
			})
		}
	})

	t.Run("validation and downstream errors", func(t *testing.T) {
		live := &bugfixLiveClient{leaveErr: errors.New("live unavailable")}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "anchor-1"})
		if _, err := uc.LeaveLinkMic(ctx, "  ", "", false); !commonv1.IsErrorReasonInvalidArgument(err) {
			t.Fatalf("blank room_id error = %v, want InvalidArgument", err)
		}
		if _, err := uc.LeaveLinkMic(ctx, "room_link", "", false); err == nil || !strings.Contains(err.Error(), "live unavailable") {
			t.Fatalf("downstream error = %v, want live unavailable", err)
		}
	})
}
