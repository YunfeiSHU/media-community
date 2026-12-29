package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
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

type routeMockVod struct {
	vodv1.VodServiceClient
	createResp      *vodv1.CreateUploadSessionResponse
	completeResp    *vodv1.CompleteUploadResponse
	signResp        *vodv1.SignUploadPartsResponse
	listResp        *vodv1.ListUploadPartsResponse
	abortResp       *vodv1.AbortUploadResponse
	lastCreateReq   *vodv1.CreateUploadSessionRequest
	lastCompleteReq *vodv1.CompleteUploadRequest
	lastSignReq     *vodv1.SignUploadPartsRequest
	lastListReq     *vodv1.ListUploadPartsRequest
	lastAbortReq    *vodv1.AbortUploadRequest
	err             error
}

func (m *routeMockVod) CreateUploadSession(_ context.Context, req *vodv1.CreateUploadSessionRequest, _ ...grpc.CallOption) (*vodv1.CreateUploadSessionResponse, error) {
	m.lastCreateReq = req
	if m.err != nil {
		return nil, m.err
	}
	if m.createResp != nil {
		return m.createResp, nil
	}
	return &vodv1.CreateUploadSessionResponse{}, nil
}

func (m *routeMockVod) CompleteUpload(_ context.Context, req *vodv1.CompleteUploadRequest, _ ...grpc.CallOption) (*vodv1.CompleteUploadResponse, error) {
	m.lastCompleteReq = req
	if m.err != nil {
		return nil, m.err
	}
	if m.completeResp != nil {
		return m.completeResp, nil
	}
	return &vodv1.CompleteUploadResponse{}, nil
}

func (m *routeMockVod) SignUploadParts(_ context.Context, req *vodv1.SignUploadPartsRequest, _ ...grpc.CallOption) (*vodv1.SignUploadPartsResponse, error) {
	m.lastSignReq = req
	if m.err != nil {
		return nil, m.err
	}
	if m.signResp != nil {
		return m.signResp, nil
	}
	return &vodv1.SignUploadPartsResponse{}, nil
}

func (m *routeMockVod) ListUploadParts(_ context.Context, req *vodv1.ListUploadPartsRequest, _ ...grpc.CallOption) (*vodv1.ListUploadPartsResponse, error) {
	m.lastListReq = req
	if m.err != nil {
		return nil, m.err
	}
	if m.listResp != nil {
		return m.listResp, nil
	}
	return &vodv1.ListUploadPartsResponse{}, nil
}

func (m *routeMockVod) AbortUpload(_ context.Context, req *vodv1.AbortUploadRequest, _ ...grpc.CallOption) (*vodv1.AbortUploadResponse, error) {
	m.lastAbortReq = req
	if m.err != nil {
		return nil, m.err
	}
	if m.abortResp != nil {
		return m.abortResp, nil
	}
	return &vodv1.AbortUploadResponse{}, nil
}

func signVodRouteToken(t *testing.T, secret, uid string) string {
	t.Helper()
	tok, err := middleware.SignJWT(middleware.UserClaims{
		UserID:  uid,
		Role:    "uploader",
		ExpUnix: time.Now().Add(time.Hour).Unix(),
	}, secret)
	if err != nil {
		t.Fatalf("SignJWT failed: %v", err)
	}
	return tok
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body failed: %v", err)
	}
	return body
}

func TestBffHTTPServer_VodMultipartRoutes(t *testing.T) {
	const secret = "http-vod-multipart-secret"
	const tokenUID = "u-http-vod"
	token := signVodRouteToken(t, secret, tokenUID)

	newServer := func(vod *routeMockVod) *httptest.Server {
		uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vod})
		srv := server.NewHTTPServer(":0", secret, false, service.NewBffService(uc))
		return httptest.NewServer(http.HandlerFunc(srv.ServeHTTP))
	}

	t.Run("POST /api/v1/vod/uploads multipart response", func(t *testing.T) {
		vod := &routeMockVod{
			createResp: &vodv1.CreateUploadSessionResponse{
				VideoId:       "vid_http_mp",
				InstantHit:    false,
				RawObjectKey:  "raw/u-http-vod/vid_http_mp.mp4",
				ExpiresAtUnix: 1_700_001_000,
				UploadMode:    "multipart",
				UploadId:      "upload-http-1",
				PartSizeBytes: 8 * 1024 * 1024,
				TotalParts:    4,
				Resumed:       true,
				UploadedParts: []*vodv1.UploadedPart{{PartNumber: 1, Etag: "etag-1", SizeBytes: 8 * 1024 * 1024}},
			},
		}
		srv := newServer(vod)
		defer srv.Close()

		body, err := protojson.Marshal(&bffwebv1.CreateVodUploadRequest{
			Title:     "HTTP Multipart",
			Filename:  "multipart.mp4",
			SizeBytes: 30 * 1024 * 1024,
			Sha256:    "abc123",
		})
		if err != nil {
			t.Fatalf("protojson marshal failed: %v", err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/vod/uploads", strings.NewReader(string(body)))
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		var parsed bffwebv1.CreateVodUploadResponse
		if err := protojson.Unmarshal(readAll(t, resp), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v", err)
		}
		if parsed.GetUploadMode() != "multipart" || parsed.GetUploadId() != "upload-http-1" ||
			parsed.GetPartSizeBytes() != 8*1024*1024 || parsed.GetTotalParts() != 4 || !parsed.GetResumed() {
			t.Fatalf("unexpected multipart response: %+v", &parsed)
		}
		if len(parsed.GetUploadedParts()) != 1 || parsed.GetUploadedParts()[0].GetPartNumber() != 1 ||
			parsed.GetUploadedParts()[0].GetEtag() != "etag-1" {
			t.Fatalf("unexpected uploaded_parts: %+v", parsed.GetUploadedParts())
		}
		if vod.lastCreateReq.GetOwnerUid() != tokenUID || vod.lastCreateReq.GetTitle() != "HTTP Multipart" ||
			vod.lastCreateReq.GetFilename() != "multipart.mp4" || vod.lastCreateReq.GetSizeBytes() != 30*1024*1024 ||
			vod.lastCreateReq.GetSha256() != "abc123" {
			t.Fatalf("create request fields not forwarded: %+v", vod.lastCreateReq)
		}
	})

	t.Run("POST /api/v1/vod/uploads/{video_id}/parts/sign", func(t *testing.T) {
		vod := &routeMockVod{
			signResp: &vodv1.SignUploadPartsResponse{
				VideoId:  "vid_sign",
				UploadId: "upload-sign",
				Parts: []*vodv1.SignedUploadPart{
					{PartNumber: 1, UploadUrl: "http://minio/part1", ExpiresAtUnix: 1_700_002_000},
					{PartNumber: 2, UploadUrl: "http://minio/part2", ExpiresAtUnix: 1_700_002_000},
				},
			},
		}
		srv := newServer(vod)
		defer srv.Close()

		body, err := protojson.Marshal(&bffwebv1.SignVodUploadPartsRequest{
			UploadId:    "upload-sign",
			PartNumbers: []int32{1, 2},
		})
		if err != nil {
			t.Fatalf("protojson marshal failed: %v", err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/vod/uploads/vid_sign/parts/sign", strings.NewReader(string(body)))
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		var parsed bffwebv1.SignVodUploadPartsResponse
		if err := protojson.Unmarshal(readAll(t, resp), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v", err)
		}
		if parsed.GetVideoId() != "vid_sign" || parsed.GetUploadId() != "upload-sign" || len(parsed.GetParts()) != 2 {
			t.Fatalf("unexpected sign response: %+v", &parsed)
		}
		if parsed.GetParts()[1].GetPartNumber() != 2 || parsed.GetParts()[1].GetUploadUrl() != "http://minio/part2" {
			t.Fatalf("unexpected signed parts: %+v", parsed.GetParts())
		}
		if vod.lastSignReq.GetOwnerUid() != tokenUID || vod.lastSignReq.GetVideoId() != "vid_sign" ||
			vod.lastSignReq.GetUploadId() != "upload-sign" || len(vod.lastSignReq.GetPartNumbers()) != 2 ||
			vod.lastSignReq.GetPartNumbers()[0] != 1 || vod.lastSignReq.GetPartNumbers()[1] != 2 {
			t.Fatalf("sign request fields not forwarded: %+v", vod.lastSignReq)
		}
	})

	t.Run("GET /api/v1/vod/uploads/{video_id}/parts", func(t *testing.T) {
		vod := &routeMockVod{
			listResp: &vodv1.ListUploadPartsResponse{
				VideoId:       "vid_list_http",
				UploadId:      "upload-list-http",
				PartSizeBytes: 8 * 1024 * 1024,
				TotalParts:    3,
				Parts: []*vodv1.UploadedPart{
					{PartNumber: 1, Etag: "etag-1", SizeBytes: 8 * 1024 * 1024},
				},
			},
		}
		srv := newServer(vod)
		defer srv.Close()

		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/vod/uploads/vid_list_http/parts?upload_id=upload-list-http", nil)
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		var parsed bffwebv1.ListVodUploadPartsResponse
		if err := protojson.Unmarshal(readAll(t, resp), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v", err)
		}
		if parsed.GetVideoId() != "vid_list_http" || parsed.GetUploadId() != "upload-list-http" ||
			parsed.GetPartSizeBytes() != 8*1024*1024 || parsed.GetTotalParts() != 3 || len(parsed.GetParts()) != 1 {
			t.Fatalf("unexpected list response: %+v", &parsed)
		}
		if parsed.GetParts()[0].GetPartNumber() != 1 || parsed.GetParts()[0].GetEtag() != "etag-1" {
			t.Fatalf("unexpected uploaded parts: %+v", parsed.GetParts())
		}
		if vod.lastListReq.GetOwnerUid() != tokenUID || vod.lastListReq.GetVideoId() != "vid_list_http" ||
			vod.lastListReq.GetUploadId() != "upload-list-http" {
			t.Fatalf("list request fields not forwarded: %+v", vod.lastListReq)
		}
	})

	t.Run("POST /api/v1/vod/videos/{video_id}/complete with parts", func(t *testing.T) {
		vod := &routeMockVod{
			completeResp: &vodv1.CompleteUploadResponse{
				WorkflowId: "wf-http-1",
				Status:     vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
			},
		}
		srv := newServer(vod)
		defer srv.Close()

		body, err := protojson.Marshal(&bffwebv1.CompleteVodUploadRequest{
			RawObjectKey: "raw/u-http-vod/vid_complete.mp4",
			UploadId:     "upload-complete",
			Parts: []*vodv1.UploadedPart{
				{PartNumber: 1, Etag: "etag-1"},
				{PartNumber: 2, Etag: "etag-2"},
			},
		})
		if err != nil {
			t.Fatalf("protojson marshal failed: %v", err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/vod/videos/vid_complete/complete", strings.NewReader(string(body)))
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		var parsed bffwebv1.CompleteVodUploadResponse
		if err := protojson.Unmarshal(readAll(t, resp), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v", err)
		}
		if parsed.GetWorkflowId() != "wf-http-1" || parsed.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING {
			t.Fatalf("unexpected complete response: %+v", &parsed)
		}
		if vod.lastCompleteReq.GetVideoId() != "vid_complete" ||
			vod.lastCompleteReq.GetRawObjectKey() != "raw/u-http-vod/vid_complete.mp4" ||
			vod.lastCompleteReq.GetUploadId() != "upload-complete" || len(vod.lastCompleteReq.GetParts()) != 2 ||
			vod.lastCompleteReq.GetOwnerUid() != tokenUID {
			t.Fatalf("complete request fields not forwarded: %+v", vod.lastCompleteReq)
		}
		if vod.lastCompleteReq.GetParts()[0].GetPartNumber() != 1 || vod.lastCompleteReq.GetParts()[0].GetEtag() != "etag-1" ||
			vod.lastCompleteReq.GetParts()[1].GetPartNumber() != 2 || vod.lastCompleteReq.GetParts()[1].GetEtag() != "etag-2" {
			t.Fatalf("complete parts not forwarded: %+v", vod.lastCompleteReq.GetParts())
		}
	})

	t.Run("POST /api/v1/vod/uploads/{video_id}/abort", func(t *testing.T) {
		vod := &routeMockVod{
			abortResp: &vodv1.AbortUploadResponse{Aborted: true},
		}
		srv := newServer(vod)
		defer srv.Close()

		body, err := protojson.Marshal(&bffwebv1.AbortVodUploadRequest{UploadId: "upload-abort"})
		if err != nil {
			t.Fatalf("protojson marshal failed: %v", err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/vod/uploads/vid_abort/abort", strings.NewReader(string(body)))
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		var parsed bffwebv1.AbortVodUploadResponse
		if err := protojson.Unmarshal(readAll(t, resp), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v", err)
		}
		if !parsed.GetAborted() {
			t.Fatalf("expected aborted=true, got %+v", &parsed)
		}
		if vod.lastAbortReq.GetOwnerUid() != tokenUID || vod.lastAbortReq.GetVideoId() != "vid_abort" ||
			vod.lastAbortReq.GetUploadId() != "upload-abort" {
			t.Fatalf("abort request fields not forwarded: %+v", vod.lastAbortReq)
		}
	})
}

type routeMockLive struct {
	livev1.LiveServiceClient
	room         *livev1.LiveRoom
	getRoomErr   error
	ensureErr    error
	ensureResp   *livev1.EnsureLiveABRResponse
	ensureCalls  atomic.Int32
	leaveMu      sync.Mutex
	leaveResp    *livev1.LeaveLinkMicResponse
	leaveErr     error
	lastLeaveReq *livev1.LeaveLinkMicRequest
	leaveCalls   atomic.Int32
	stopResp     *livev1.StopPublishResponse
	stopErr      error
	lastStopReq  *livev1.StopPublishRequest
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

func (m *routeMockLive) LeaveLinkMic(_ context.Context, req *livev1.LeaveLinkMicRequest, _ ...grpc.CallOption) (*livev1.LeaveLinkMicResponse, error) {
	m.leaveCalls.Add(1)
	m.leaveMu.Lock()
	m.lastLeaveReq = req
	resp := m.leaveResp
	err := m.leaveErr
	m.leaveMu.Unlock()
	if err != nil {
		return nil, err
	}
	if resp != nil {
		return resp, nil
	}
	return &livev1.LeaveLinkMicResponse{
		Status:        livev1.RoomStatus_ROOM_STATUS_LIVE,
		ActiveMicUids: []string{},
	}, nil
}

func (m *routeMockLive) lastLeave() *livev1.LeaveLinkMicRequest {
	m.leaveMu.Lock()
	defer m.leaveMu.Unlock()
	return m.lastLeaveReq
}

func (m *routeMockLive) StopPublish(_ context.Context, req *livev1.StopPublishRequest, _ ...grpc.CallOption) (*livev1.StopPublishResponse, error) {
	m.leaveMu.Lock()
	m.lastStopReq = req
	resp := m.stopResp
	err := m.stopErr
	m.leaveMu.Unlock()
	if err != nil {
		return nil, err
	}
	if resp != nil {
		return resp, nil
	}
	return &livev1.StopPublishResponse{Stale: false, PendingUntil: 1700000100}, nil
}

type routeMockQoe struct {
	qoev1.QoeServiceClient
	qualityResp *qoev1.RoomQualityResponse
	qualityErr  error
}

func (m *routeMockQoe) RoomQuality(_ context.Context, _ *qoev1.RoomQualityRequest, _ ...grpc.CallOption) (*qoev1.RoomQualityResponse, error) {
	if m.qualityErr != nil {
		return nil, m.qualityErr
	}
	if m.qualityResp != nil {
		return m.qualityResp, nil
	}
	return &qoev1.RoomQualityResponse{
		Sessions:  2,
		Errors:    1,
		PlayMs:    9200,
		StallMs:   800,
		LatestMs:  1700000000500,
		Source:    "memory",
		Starts:    2,
		TtffSumMs: 640,
	}, nil
}

type leaveLinkMicJSON struct {
	Status        string   `json:"status"`
	ActiveMicUIDs []string `json:"activeMicUids"`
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
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=1, s-maxage=1, stale-while-revalidate=1" {
			t.Fatalf("unexpected Cache-Control: %q", got)
		}
		if got := rec.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Fatalf("unexpected Vary: %q", got)
		}
		if got := rec.Header().Get("Link"); got != "</srs-live/live/r200.m3u8>; rel=preload; as=fetch; crossorigin" {
			t.Fatalf("unexpected Link preload header: %q", got)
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
		if rec.Header().Get("Cache-Control") != "public, max-age=1, s-maxage=1, stale-while-revalidate=1" {
			t.Fatalf("unexpected Cache-Control: %q", rec.Header().Get("Cache-Control"))
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("unexpected Vary: %q", rec.Header().Get("Vary"))
		}
		if rec.Header().Get("Link") != "</srs-live/live/r_origin.m3u8>; rel=preload; as=fetch; crossorigin" {
			t.Fatalf("unexpected Link header: %q", rec.Header().Get("Link"))
		}
		body := rec.Body.String()
		if strings.Count(body, "#EXT-X-STREAM-INF:") != 1 || !strings.Contains(body, "/srs-live/live/r_origin.m3u8") {
			t.Fatalf("expected origin-only fallback, got:\n%s", body)
		}
	})
}

type liveABREnsureJSON struct {
	Mode              string   `json:"mode"`
	TranscodingActive bool     `json:"transcodingActive"`
	SrsApp            string   `json:"srsApp"`
	MasterStream      string   `json:"masterStream"`
	ReadyQualities    []string `json:"readyQualities"`
	Profiles          []struct {
		Quality      string `json:"quality"`
		Width        int32  `json:"width"`
		Height       int32  `json:"height"`
		BitrateKbps  int32  `json:"bitrateKbps"`
		Codec        string `json:"codec"`
		PlaylistPath string `json:"playlistPath"`
	} `json:"profiles"`
}

func TestBffHTTPServer_LiveABREnsureRoute(t *testing.T) {
	const secret = "http-abr-ensure-secret"
	live := &routeMockLive{
		room: liveRouteRoom("r_abr", livev1.RoomStatus_ROOM_STATUS_LIVE),
		ensureResp: &livev1.EnsureLiveABRResponse{
			Mode:              "pull_on_demand",
			TranscodingActive: true,
			SrsApp:            "live",
			MasterStream:      "r_abr",
			Profiles: []*commonv1.MediaProfile{
				{Quality: "origin", Width: 1920, Height: 1080, BitrateKbps: 5000, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, PlaylistPath: "/live/r_abr.m3u8"},
				{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, PlaylistPath: "/live/r_abr_720p.m3u8"},
			},
		},
	}
	prober := routeProber{streams: []srs.StreamInfo{
		{App: "live", Name: "r_abr", Active: true, Width: 1920, Height: 1080, BitrateKbps: 5000, VideoCodec: "H264"},
		{App: "live", Name: "r_abr_720p", Active: true, Width: 1280, Height: 720, BitrateKbps: 2500, VideoCodec: "H264"},
	}}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live}).WithLiveStreamProber(prober)
	srv := server.NewHTTPServer(":0", secret, false, service.NewBffService(uc))

	t.Run("401 without JWT and no ensure call", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/live/rooms/r_abr/abr/ensure", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d body=%s", rec.Code, rec.Body.String())
		}
		if live.ensureCalls.Load() != 0 {
			t.Fatalf("unauthenticated request must not call EnsureLiveABR, calls=%d", live.ensureCalls.Load())
		}
	})

	t.Run("200 triggers ensure and returns readyQualities", func(t *testing.T) {
		token := signVodRouteToken(t, secret, "viewer-abr")
		req := httptest.NewRequest(http.MethodPost, "/api/v1/live/rooms/r_abr/abr/ensure", strings.NewReader(`{"quality":"720p"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Fatalf("unexpected Content-Type: %q", got)
		}
		if live.ensureCalls.Load() != 1 {
			t.Fatalf("EnsureLiveABR calls = %d, want 1", live.ensureCalls.Load())
		}
		var parsed liveABREnsureJSON
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("decode ensure response failed: %v body=%s", err, rec.Body.String())
		}
		if parsed.Mode != "pull_on_demand" || !parsed.TranscodingActive ||
			parsed.SrsApp != "live" || parsed.MasterStream != "r_abr" {
			t.Fatalf("unexpected ensure response: %+v", parsed)
		}
		if strings.Join(parsed.ReadyQualities, ",") != "720p" {
			t.Fatalf("readyQualities = %v, want [720p]", parsed.ReadyQualities)
		}
		if len(parsed.Profiles) != 2 || parsed.Profiles[1].Quality != "720p" ||
			parsed.Profiles[1].BitrateKbps != 2500 || parsed.Profiles[1].Codec != "H264" ||
			parsed.Profiles[1].PlaylistPath != "/live/r_abr_720p.m3u8" {
			t.Fatalf("unexpected profiles JSON: %+v", parsed.Profiles)
		}
	})

	t.Run("404 missing room", func(t *testing.T) {
		missing := &routeMockLive{getRoomErr: commonv1.ErrorErrorReasonRoomNotFound("room not found")}
		missingUC := biz.NewBffUsecase(biz.DownstreamClients{Live: missing})
		missingSrv := server.NewHTTPServer(":0", secret, false, service.NewBffService(missingUC))
		token := signVodRouteToken(t, secret, "viewer-abr")
		req := httptest.NewRequest(http.MethodPost, "/api/v1/live/rooms/missing/abr/ensure", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		missingSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d body=%s", rec.Code, rec.Body.String())
		}
		if missing.ensureCalls.Load() != 0 {
			t.Fatalf("missing room must not call EnsureLiveABR")
		}
	})
}

func TestBffHTTPServer_LinkMicLeaveRoute(t *testing.T) {
	const secret = "http-linkmic-leave-secret"
	newServer := func(live *routeMockLive, optionalAuth bool) *httptest.Server {
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		srv := server.NewHTTPServer(":0", secret, optionalAuth, service.NewBffService(uc))
		return httptest.NewServer(http.HandlerFunc(srv.ServeHTTP))
	}
	doLeave := func(t *testing.T, srvURL, token, roomID, body string) *http.Response {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequest(http.MethodPost, srvURL+"/api/v1/live/rooms/"+roomID+"/link-mic/leave", reader)
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		return resp
	}

	t.Run("401 without JWT and no downstream call", func(t *testing.T) {
		live := &routeMockLive{}
		srv := newServer(live, false)
		defer srv.Close()
		resp := doLeave(t, srv.URL, "", "room_leave", "")
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		if live.leaveCalls.Load() != 0 {
			t.Fatalf("unauthenticated request must not call downstream")
		}
	})

	t.Run("self leave with empty body", func(t *testing.T) {
		live := &routeMockLive{leaveResp: &livev1.LeaveLinkMicResponse{
			Status:        livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
			ActiveMicUids: []string{"guest-2"},
		}}
		srv := newServer(live, false)
		defer srv.Close()
		token := signVodRouteToken(t, secret, "viewer-self")
		resp := doLeave(t, srv.URL, token, "room_leave", "")
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		var parsed leaveLinkMicJSON
		if err := json.Unmarshal(readAll(t, resp), &parsed); err != nil {
			t.Fatalf("decode response failed: %v", err)
		}
		if parsed.Status != "ROOM_STATUS_LINK_MIC" || len(parsed.ActiveMicUIDs) != 1 || parsed.ActiveMicUIDs[0] != "guest-2" {
			t.Fatalf("unexpected response body: %+v", parsed)
		}
		last := live.lastLeave()
		if last == nil || last.GetRoomId() != "room_leave" || last.GetOperatorUid() != "viewer-self" ||
			last.GetTargetUid() != "viewer-self" || last.GetMuteOnly() {
			t.Fatalf("unexpected self-leave downstream request: %+v", last)
		}
	})

	t.Run("anchor kicks guest with camelCase JSON", func(t *testing.T) {
		live := &routeMockLive{leaveResp: &livev1.LeaveLinkMicResponse{
			Status:        livev1.RoomStatus_ROOM_STATUS_LIVE,
			ActiveMicUids: []string{},
		}}
		srv := newServer(live, false)
		defer srv.Close()
		token := signVodRouteToken(t, secret, "anchor-1")
		resp := doLeave(t, srv.URL, token, "room_leave", `{"targetUid":"guest-9","muteOnly":false}`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		bodyBytes := readAll(t, resp)
		var parsed leaveLinkMicJSON
		if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
			t.Fatalf("decode response failed: %v body=%s", err, bodyBytes)
		}
		if parsed.Status != "ROOM_STATUS_LIVE" || parsed.ActiveMicUIDs == nil || len(parsed.ActiveMicUIDs) != 0 {
			t.Fatalf("unexpected kick response: %+v body=%s", parsed, bodyBytes)
		}
		last := live.lastLeave()
		if last == nil || last.GetOperatorUid() != "anchor-1" || last.GetTargetUid() != "guest-9" || last.GetMuteOnly() {
			t.Fatalf("unexpected anchor kick request: %+v", last)
		}
	})

	t.Run("anchor mutes guest with snake_case JSON", func(t *testing.T) {
		live := &routeMockLive{leaveResp: &livev1.LeaveLinkMicResponse{
			Status:        livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
			ActiveMicUids: []string{"guest-7"},
		}}
		srv := newServer(live, false)
		defer srv.Close()
		token := signVodRouteToken(t, secret, "anchor-1")
		resp := doLeave(t, srv.URL, token, "room_leave", `{"target_uid":"guest-7","mute_only":true}`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		var parsed leaveLinkMicJSON
		if err := json.Unmarshal(readAll(t, resp), &parsed); err != nil {
			t.Fatalf("decode response failed: %v", err)
		}
		if parsed.Status != "ROOM_STATUS_LINK_MIC" || len(parsed.ActiveMicUIDs) != 1 || parsed.ActiveMicUIDs[0] != "guest-7" {
			t.Fatalf("unexpected mute response: %+v", parsed)
		}
		last := live.lastLeave()
		if last == nil || last.GetOperatorUid() != "anchor-1" || last.GetTargetUid() != "guest-7" || !last.GetMuteOnly() {
			t.Fatalf("unexpected anchor mute request: %+v", last)
		}
	})

	t.Run("malformed JSON returns 400", func(t *testing.T) {
		live := &routeMockLive{}
		srv := newServer(live, false)
		defer srv.Close()
		token := signVodRouteToken(t, secret, "viewer-bad-json")
		resp := doLeave(t, srv.URL, token, "room_leave", `{"targetUid":`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		if live.leaveCalls.Load() != 0 {
			t.Fatalf("malformed body must not call downstream")
		}
	})

	t.Run("optional auth passes guest through middleware chain", func(t *testing.T) {
		live := &routeMockLive{}
		srv := newServer(live, true)
		defer srv.Close()
		resp := doLeave(t, srv.URL, "", "room_leave", "")
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 with optionalAuth, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		last := live.lastLeave()
		if last == nil || last.GetOperatorUid() != "guest" || last.GetTargetUid() != "guest" {
			t.Fatalf("optionalAuth guest request = %+v", last)
		}
	})

	t.Run("optional auth forwards valid link-mic guest header identity", func(t *testing.T) {
		live := &routeMockLive{}
		srv := newServer(live, true)
		defer srv.Close()
		req, err := http.NewRequest(
			http.MethodPost,
			srv.URL+"/api/v1/live/rooms/room_leave/link-mic/leave",
			strings.NewReader(`{"targetUid":"guest_peer2"}`),
		)
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-LinkMic-Guest-ID", "guest_peer2")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 with optionalAuth, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		last := live.lastLeave()
		if last == nil || last.GetOperatorUid() != "guest_peer2" || last.GetTargetUid() != "guest_peer2" {
			t.Fatalf("guest header leave request = %+v", last)
		}
	})

	t.Run("optional auth ignores forged link-mic guest header identity", func(t *testing.T) {
		live := &routeMockLive{}
		srv := newServer(live, true)
		defer srv.Close()
		req, err := http.NewRequest(
			http.MethodPost,
			srv.URL+"/api/v1/live/rooms/room_leave/link-mic/leave",
			nil,
		)
		if err != nil {
			t.Fatalf("new request failed: %v", err)
		}
		req.Header.Set("X-LinkMic-Guest-ID", "anchor_1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 with optionalAuth, got %d body=%s", resp.StatusCode, readAll(t, resp))
		}
		last := live.lastLeave()
		if last == nil || last.GetOperatorUid() != "guest" || last.GetTargetUid() != "guest" {
			t.Fatalf("forged guest header must fall back to guest, got %+v", last)
		}
	})
}

func TestBffHTTPServer_StudioProtoRoutes(t *testing.T) {
	const secret = "http-studio-proto-secret"
	ownerToken := signVodRouteToken(t, secret, "anchor_studio")
	viewerToken := signVodRouteToken(t, secret, "viewer_other")

	live := &routeMockLive{
		room: &livev1.LiveRoom{
			RoomId:        "room_studio",
			AnchorUid:     "anchor_studio",
			StreamKey:     "sk_never_expose",
			SrsApp:        "live",
			SrsStream:     "room_studio",
			Status:        livev1.RoomStatus_ROOM_STATUS_LIVE,
			PublishId:     "pub-current",
			ActiveMicUids: []string{"anchor_studio", "guest_1"},
			StartedAtUnix: 1700000000,
		},
	}
	qoe := &routeMockQoe{}
	prober := routeProber{streams: []srs.StreamInfo{
		{App: "live", Name: "room_studio", Active: true, Clients: 12, Width: 1920, Height: 1080, BitrateKbps: 4800, AudioCodec: "AAC", VideoCodec: "H264", RecvBytes: 987654, LiveMs: 12345},
	}}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live, Qoe: qoe}).WithLiveStreamProber(prober)
	srv := server.NewHTTPServer(":0", secret, false, service.NewBffService(uc))

	t.Run("snapshot returns 200 with no-store and stream metadata", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/studio/rooms/room_studio/snapshot", nil)
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Fatalf("Cache-Control = %q, want private, no-store", got)
		}
		if strings.Contains(rec.Body.String(), "sk_never_expose") {
			t.Fatalf("snapshot leaked stream key: %s", rec.Body.String())
		}
		var parsed bffwebv1.GetStudioSnapshotResponse
		if err := protojson.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v body=%s", err, rec.Body.String())
		}
		if parsed.GetRoomId() != "room_studio" || parsed.GetPublishId() != "pub-current" ||
			parsed.GetMedia() != "active" || len(parsed.GetActiveMicUids()) != 1 || parsed.GetActiveMicUids()[0] != "guest_1" ||
			parsed.GetStream() == nil || parsed.GetStream().GetBitrateKbps() != 4800 {
			t.Fatalf("unexpected snapshot: %+v", &parsed)
		}
	})

	t.Run("snapshot forbids non-owner with 403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/studio/rooms/room_studio/snapshot", nil)
		req.Header.Set("Authorization", "Bearer "+viewerToken)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("quality returns 200 with no-store and windowSeconds 180", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/studio/rooms/room_studio/quality", nil)
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Fatalf("Cache-Control = %q, want private, no-store", got)
		}
		var parsed bffwebv1.GetStudioQualityResponse
		if err := protojson.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v body=%s", err, rec.Body.String())
		}
		if parsed.GetSessions() != 2 || parsed.GetPlayMs() != 9200 || parsed.GetStallMs() != 800 ||
			parsed.GetWindowSeconds() != 180 || parsed.GetSource() != "memory" {
			t.Fatalf("unexpected quality: %+v", &parsed)
		}
	})

	t.Run("stop returns 202 Accepted, 409 on stale, 400 on missing or oversized body", func(t *testing.T) {
		// 202 Accepted
		req := httptest.NewRequest(http.MethodPost, "/api/v1/studio/rooms/room_studio/stop", strings.NewReader(`{"publishId":"pub-current"}`))
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202 Accepted, got %d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Fatalf("Cache-Control = %q, want private, no-store", got)
		}
		var parsed bffwebv1.StopStudioPublishResponse
		if err := protojson.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("protojson unmarshal failed: %v body=%s", err, rec.Body.String())
		}
		if parsed.GetStatus() != "pending" || parsed.GetPendingUntil() != 1700000100 {
			t.Fatalf("unexpected stop response: %+v", &parsed)
		}

		// 409 Conflict when stale
		live.stopResp = &livev1.StopPublishResponse{Stale: true}
		reqStale := httptest.NewRequest(http.MethodPost, "/api/v1/studio/rooms/room_studio/stop", strings.NewReader(`{"publishId":"pub-old"}`))
		reqStale.Header.Set("Authorization", "Bearer "+ownerToken)
		reqStale.Header.Set("Content-Type", "application/json")
		recStale := httptest.NewRecorder()
		srv.ServeHTTP(recStale, reqStale)
		if recStale.Code != http.StatusConflict {
			t.Fatalf("expected 409 Conflict, got %d body=%s", recStale.Code, recStale.Body.String())
		}
		live.stopResp = nil

		// 400 on missing publishId
		reqMissing := httptest.NewRequest(http.MethodPost, "/api/v1/studio/rooms/room_studio/stop", strings.NewReader(`{}`))
		reqMissing.Header.Set("Authorization", "Bearer "+ownerToken)
		reqMissing.Header.Set("Content-Type", "application/json")
		recMissing := httptest.NewRecorder()
		srv.ServeHTTP(recMissing, reqMissing)
		if recMissing.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 BadRequest, got %d body=%s", recMissing.Code, recMissing.Body.String())
		}

		// 400 on > 1024 byte body
		reqBig := httptest.NewRequest(http.MethodPost, "/api/v1/studio/rooms/room_studio/stop", strings.NewReader(`{"publishId":"`+strings.Repeat("a", 1100)+`"}`))
		reqBig.Header.Set("Authorization", "Bearer "+ownerToken)
		reqBig.Header.Set("Content-Type", "application/json")
		recBig := httptest.NewRecorder()
		srv.ServeHTTP(recBig, reqBig)
		if recBig.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on oversized stop body, got %d body=%s", recBig.Code, recBig.Body.String())
		}
	})
}
