package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/app/bff-web/internal/server"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/media/srs"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

type mockLive struct {
	livev1.LiveServiceClient
}

func (m *mockLive) GetRoom(_ context.Context, req *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	return &livev1.GetRoomResponse{
		Room: &livev1.LiveRoom{
			RoomId:    req.GetRoomId(),
			Title:     "HTTP Integration Room",
			SrsApp:    "live",
			SrsStream: req.GetRoomId(),
			Status:    livev1.RoomStatus_ROOM_STATUS_LIVE,
		},
	}, nil
}

func TestBffHTTPServer_EnterRoomRouteAndJWT(t *testing.T) {
	const secret = "http-test-secret"
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: &mockLive{}})
	svc := service.NewBffService(uc)
	srv := server.NewHTTPServer(":0", secret, false, svc)

	// Unauthenticated request must return 401
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/r100/enter", nil)
	recUnauth := httptest.NewRecorder()
	srv.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without JWT, got %d body=%s", recUnauth.Code, recUnauth.Body.String())
	}

	// Authenticated request succeeds with fallback SRS stream lines
	tok, err := middleware.SignJWT(middleware.UserClaims{
		UserID:  "u-http-1",
		Role:    "viewer",
		ExpUnix: time.Now().Add(time.Hour).Unix(),
	}, secret)
	if err != nil {
		t.Fatalf("SignJWT failed: %v", err)
	}
	reqAuth := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/r100/enter", nil)
	reqAuth.Header.Set("Authorization", "Bearer "+tok)
	recAuth := httptest.NewRecorder()
	srv.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", recAuth.Code, recAuth.Body.String())
	}

	var parsed bffwebv1.EnterLiveRoomResponse
	if err := protojson.Unmarshal(recAuth.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("protojson unmarshal failed: %v body=%s", err, recAuth.Body.String())
	}
	if parsed.GetRoom() == nil || parsed.GetRoom().GetRoomId() != "r100" {
		t.Fatalf("unexpected room payload: %+v", parsed.GetRoom())
	}
}

type routeMockLive struct {
	livev1.LiveServiceClient
	room        *livev1.LiveRoom
	getRoomErr  error
	ensureErr   error
	ensureResp  *livev1.EnsureLiveABRResponse
	ensureCalls atomic.Int32
}

func (m *routeMockLive) GetRoom(_ context.Context, _ *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	if m.getRoomErr != nil {
		return nil, m.getRoomErr
	}
	return &livev1.GetRoomResponse{Room: m.room}, nil
}

func (m *routeMockLive) EnsureLiveABR(_ context.Context, _ *livev1.EnsureLiveABRRequest, _ ...grpc.CallOption) (*livev1.EnsureLiveABRResponse, error) {
	m.ensureCalls.Add(1)
	if m.ensureErr != nil {
		return nil, m.ensureErr
	}
	if m.ensureResp != nil {
		return m.ensureResp, nil
	}
	return &livev1.EnsureLiveABRResponse{
		Mode:         "pull_on_demand",
		SrsApp:       "live",
		MasterStream: m.room.GetSrsStream(),
		Profiles: []*commonv1.MediaProfile{
			{Quality: "origin", Width: 1920, Height: 1080, BitrateKbps: 5000, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, PlaylistPath: "/live/room.m3u8"},
		},
	}, nil
}

type routeProber struct {
	streams []srs.StreamInfo
	err     error
}

func (p routeProber) ListActiveStreams(_ context.Context) ([]srs.StreamInfo, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.streams, nil
}

func liveRouteRoom(roomID string, status livev1.RoomStatus) *livev1.LiveRoom {
	return &livev1.LiveRoom{
		RoomId:    roomID,
		Title:     "Master Playlist Room",
		SrsApp:    "live",
		SrsStream: roomID,
		Status:    status,
	}
}

func TestBffHTTPServer_MasterPlaylistRoute(t *testing.T) {
	const secret = "http-master-test-secret"

	t.Run("200 multi-variant with headers", func(t *testing.T) {
		live := &routeMockLive{room: liveRouteRoom("r200", livev1.RoomStatus_ROOM_STATUS_LIVE)}
		prober := routeProber{streams: []srs.StreamInfo{
			{App: "live", Name: "r200", Active: true, Width: 1920, Height: 1080, BitrateKbps: 5000, VideoCodec: "H264"},
			{App: "live", Name: "r200_720p", Active: true, Width: 1280, Height: 720, BitrateKbps: 2500, VideoCodec: "H264"},
		}}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live}).WithLiveStreamProber(prober)
		srv := server.NewHTTPServer(":0", secret, false, service.NewBffService(uc))

		req := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/r200/master.m3u8", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "application/vnd.apple.mpegurl; charset=utf-8" {
			t.Fatalf("unexpected Content-Type: %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache, no-store, must-revalidate" {
			t.Fatalf("unexpected Cache-Control: %q", got)
		}
		body := rec.Body.String()
		if !strings.HasPrefix(body, "#EXTM3U\n") {
			t.Fatalf("response must be raw M3U8 text, got:\n%s", body)
		}
		if !strings.Contains(body, "/srs-live/live/r200.m3u8") || !strings.Contains(body, "/srs-live/live/r200_720p.m3u8") {
			t.Fatalf("missing expected variant URIs:\n%s", body)
		}
		if live.ensureCalls.Load() != 1 {
			t.Fatalf("expected EnsureLiveABR call once, got %d", live.ensureCalls.Load())
		}
	})

	t.Run("404 room not found", func(t *testing.T) {
		live := &routeMockLive{getRoomErr: commonv1.ErrorErrorReasonRoomNotFound("room not found")}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		srv := server.NewHTTPServer(":0", secret, false, service.NewBffService(uc))

		req := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/missing/master.m3u8", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("403 banned room", func(t *testing.T) {
		live := &routeMockLive{room: liveRouteRoom("r403", livev1.RoomStatus_ROOM_STATUS_BANNED)}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		srv := server.NewHTTPServer(":0", secret, false, service.NewBffService(uc))

		req := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/r403/master.m3u8", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("400 empty room_id", func(t *testing.T) {
		live := &routeMockLive{room: liveRouteRoom("r400", livev1.RoomStatus_ROOM_STATUS_LIVE)}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		svc := service.NewBffService(uc)
		srv := server.NewHTTPServer(":0", secret, false, svc)

		if _, err := svc.BuildLiveMasterPlaylist(context.Background(), "  "); !commonv1.IsErrorReasonInvalidArgument(err) {
			t.Fatalf("expected InvalidArgument for blank room_id, got %v", err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/%20/master.m3u8", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("origin fallback when prober missing", func(t *testing.T) {
		live := &routeMockLive{room: liveRouteRoom("r_origin", livev1.RoomStatus_ROOM_STATUS_LIVE)}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		srv := server.NewHTTPServer(":0", secret, false, service.NewBffService(uc))

		req := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/r_origin/master.m3u8", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Type") != "application/vnd.apple.mpegurl; charset=utf-8" {
			t.Fatalf("unexpected Content-Type: %q", rec.Header().Get("Content-Type"))
		}
		if rec.Header().Get("Cache-Control") != "no-cache, no-store, must-revalidate" {
			t.Fatalf("unexpected Cache-Control: %q", rec.Header().Get("Cache-Control"))
		}
		body := rec.Body.String()
		if strings.Count(body, "#EXT-X-STREAM-INF:") != 1 || !strings.Contains(body, "/srs-live/live/r_origin.m3u8") {
			t.Fatalf("expected origin-only fallback, got:\n%s", body)
		}
	})
}
