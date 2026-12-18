package biz_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/media/srs"
	"google.golang.org/grpc"
)

type abrMockLiveClient struct {
	livev1.LiveServiceClient
	room        *livev1.LiveRoom
	getRoomErr  error
	ensureResp  *livev1.EnsureLiveABRResponse
	ensureErr   error
	ensureCalls atomic.Int32
}

func (m *abrMockLiveClient) GetRoom(_ context.Context, _ *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	if m.getRoomErr != nil {
		return nil, m.getRoomErr
	}
	return &livev1.GetRoomResponse{Room: m.room}, nil
}

func (m *abrMockLiveClient) EnsureLiveABR(_ context.Context, _ *livev1.EnsureLiveABRRequest, _ ...grpc.CallOption) (*livev1.EnsureLiveABRResponse, error) {
	m.ensureCalls.Add(1)
	if m.ensureErr != nil {
		return nil, m.ensureErr
	}
	return m.ensureResp, nil
}

// panicLiveClient deliberately embeds a nil LiveServiceClient so EnsureLiveABR panics.
type panicLiveClient struct {
	livev1.LiveServiceClient
	room *livev1.LiveRoom
}

func (m *panicLiveClient) GetRoom(_ context.Context, _ *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	return &livev1.GetRoomResponse{Room: m.room}, nil
}

type fakeLiveProber struct {
	streams []srs.StreamInfo
	err     error
	delay   time.Duration
}

func (p *fakeLiveProber) ListActiveStreams(ctx context.Context) ([]srs.StreamInfo, error) {
	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.err != nil {
		return nil, p.err
	}
	return p.streams, nil
}

func abrTestRoom(status livev1.RoomStatus) *livev1.LiveRoom {
	return &livev1.LiveRoom{
		RoomId:    "room_abr",
		Title:     "ABR Room",
		Status:    status,
		SrsApp:    "live",
		SrsStream: "room_abr",
	}
}

func abrEnsureResponse(qualities ...string) *livev1.EnsureLiveABRResponse {
	profiles := make([]*commonv1.MediaProfile, 0, len(qualities))
	for _, q := range qualities {
		p := &commonv1.MediaProfile{Quality: q, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264}
		switch q {
		case "origin":
			p.Width, p.Height, p.BitrateKbps = 1920, 1080, 5000
			p.PlaylistPath = "/live/room_abr.m3u8"
		case "720p":
			p.Width, p.Height, p.BitrateKbps = 1280, 720, 2500
			p.PlaylistPath = "/live/room_abr_720p.m3u8"
		case "480p":
			p.Width, p.Height, p.BitrateKbps = 854, 480, 1000
			p.PlaylistPath = "/live/room_abr_480p.m3u8"
		case "360p":
			p.Width, p.Height, p.BitrateKbps = 640, 360, 600
			p.PlaylistPath = "/live/room_abr_360p.m3u8"
		}
		profiles = append(profiles, p)
	}
	return &livev1.EnsureLiveABRResponse{
		Mode:              "pull_on_demand",
		TranscodingActive: true,
		SrsApp:            "live",
		MasterStream:      "room_abr",
		Profiles:          profiles,
	}
}

func TestRenderLiveMasterPlaylist_SortsDescendingAndFormats(t *testing.T) {
	out := biz.RenderLiveMasterPlaylist([]biz.LiveMasterVariant{
		{Name: "360p", URI: "/srs-live/live/room_1_360p.m3u8", Bandwidth: 728000, Width: 640, Height: 360, Codecs: "avc1.4d401e,mp4a.40.2"},
		{Name: "origin", URI: "/srs-live/live/room_1.m3u8", Bandwidth: 5000000, Width: 1920, Height: 1080, Codecs: "avc1.640028,mp4a.40.2"},
		{Name: "720p", URI: "/srs-live/live/room_1_720p.m3u8", Bandwidth: 2628000, Width: 1280, Height: 720, Codecs: "avc1.4d401f,mp4a.40.2"},
	})

	if !strings.HasPrefix(out, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-INDEPENDENT-SEGMENTS\n") {
		t.Fatalf("unexpected playlist header:\n%s", out)
	}
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("playlist must end with newline")
	}
	origin := "#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,CODECS=\"avc1.640028,mp4a.40.2\",NAME=\"origin\"\n/srs-live/live/room_1.m3u8\n"
	hd := "#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,CODECS=\"avc1.4d401f,mp4a.40.2\",NAME=\"720p\"\n/srs-live/live/room_1_720p.m3u8\n"
	sd := "#EXT-X-STREAM-INF:BANDWIDTH=728000,RESOLUTION=640x360,CODECS=\"avc1.4d401e,mp4a.40.2\",NAME=\"360p\"\n/srs-live/live/room_1_360p.m3u8\n"
	io, ih, is := strings.Index(out, origin), strings.Index(out, hd), strings.Index(out, sd)
	if io < 0 || ih < 0 || is < 0 {
		t.Fatalf("missing expected variant entries:\n%s", out)
	}
	if io >= ih || ih >= is {
		t.Fatalf("variants must be sorted by bandwidth descending:\n%s", out)
	}
	if got := strings.Count(out, "#EXT-X-STREAM-INF:"); got != 3 {
		t.Fatalf("expected 3 variant entries, got %d", got)
	}
}

func TestRenderLiveMasterPlaylist_EmptyAndBandwidthEstimate(t *testing.T) {
	empty := biz.RenderLiveMasterPlaylist(nil)
	if empty != "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-INDEPENDENT-SEGMENTS\n" {
		t.Fatalf("unexpected empty playlist: %q", empty)
	}
	if strings.Contains(empty, "#EXT-X-STREAM-INF") {
		t.Fatalf("empty playlist must not contain variant entries")
	}

	out := biz.RenderLiveMasterPlaylist([]biz.LiveMasterVariant{
		{Name: "720p", URI: "/srs-live/live/r_720p.m3u8", Width: 1280, Height: 720},
	})
	if !strings.Contains(out, "#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,CODECS=\"avc1.4d401f,mp4a.40.2\",NAME=\"720p\"") {
		t.Fatalf("expected estimated bandwidth and default codecs, got:\n%s", out)
	}
}

func TestBuildLiveMasterPlaylist_ColdStartOnlyOrigin(t *testing.T) {
	live := &abrMockLiveClient{
		room:       abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE),
		ensureResp: abrEnsureResponse("origin", "720p"),
	}
	prober := &fakeLiveProber{streams: []srs.StreamInfo{
		{App: "live", Name: "room_abr", Active: true, Width: 1920, Height: 1080, BitrateKbps: 5000, VideoCodec: "H264"},
	}}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live}).WithLiveStreamProber(prober)

	out, err := uc.BuildLiveMasterPlaylist(context.Background(), "room_abr")
	if err != nil {
		t.Fatalf("BuildLiveMasterPlaylist failed: %v", err)
	}
	if live.ensureCalls.Load() != 1 {
		t.Fatalf("expected EnsureLiveABR to be called once, got %d", live.ensureCalls.Load())
	}
	if !strings.Contains(out, "/srs-live/live/room_abr.m3u8") {
		t.Fatalf("expected origin URI, got:\n%s", out)
	}
	if strings.Contains(out, "room_abr_720p.m3u8") || strings.Contains(out, `NAME="720p"`) {
		t.Fatalf("cold start must only expose origin variant, got:\n%s", out)
	}
	if got := strings.Count(out, "#EXT-X-STREAM-INF:"); got != 1 {
		t.Fatalf("expected single origin variant, got %d:\n%s", got, out)
	}
	if !strings.Contains(out, "BANDWIDTH=5000000") {
		t.Fatalf("expected origin bandwidth from SRS probe, got:\n%s", out)
	}
}

func TestBuildLiveMasterPlaylist_FullLadderSortedWithNoCDN(t *testing.T) {
	live := &abrMockLiveClient{
		room:       abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE),
		ensureResp: abrEnsureResponse("origin", "720p", "480p", "360p"),
	}
	prober := &fakeLiveProber{streams: []srs.StreamInfo{
		{App: "live", Name: "room_abr_360p", Active: true, Width: 640, Height: 360, BitrateKbps: 600, VideoCodec: "H264"},
		{App: "live", Name: "room_abr", Active: true, Width: 1920, Height: 1080, BitrateKbps: 5000, VideoCodec: "H264"},
		{App: "live", Name: "room_abr_480p", Active: true, Width: 854, Height: 480, BitrateKbps: 1000, VideoCodec: "H264"},
		{App: "live", Name: "room_abr_720p", Active: true, Width: 1280, Height: 720, BitrateKbps: 2500, VideoCodec: "H264"},
		{App: "live", Name: "other_720p", Active: true, Width: 1280, Height: 720, BitrateKbps: 2500},
		{App: "other-app", Name: "room_abr_480p", Active: true, Width: 854, Height: 480, BitrateKbps: 1000},
		{App: "live", Name: "room_abr_720p", Active: false, Width: 1280, Height: 720, BitrateKbps: 2500},
	}}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live}).WithLiveStreamProber(prober)

	out, err := uc.BuildLiveMasterPlaylist(context.Background(), "room_abr")
	if err != nil {
		t.Fatalf("BuildLiveMasterPlaylist failed: %v", err)
	}
	if strings.Contains(out, "http://") || strings.Contains(out, "https://") {
		t.Fatalf("playlist must not hardcode any CDN domain:\n%s", out)
	}
	if got := strings.Count(out, "#EXT-X-STREAM-INF:"); got != 4 {
		t.Fatalf("expected 4 active variants, got %d:\n%s", got, out)
	}
	origin := "#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,CODECS=\"avc1.640028,mp4a.40.2\",NAME=\"origin\"\n/srs-live/live/room_abr.m3u8\n"
	hd := "#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,CODECS=\"avc1.4d401f,mp4a.40.2\",NAME=\"720p\"\n/srs-live/live/room_abr_720p.m3u8\n"
	sd480 := "#EXT-X-STREAM-INF:BANDWIDTH=1128000,RESOLUTION=854x480,CODECS=\"avc1.4d401e,mp4a.40.2\",NAME=\"480p\"\n/srs-live/live/room_abr_480p.m3u8\n"
	sd360 := "#EXT-X-STREAM-INF:BANDWIDTH=728000,RESOLUTION=640x360,CODECS=\"avc1.4d401e,mp4a.40.2\",NAME=\"360p\"\n/srs-live/live/room_abr_360p.m3u8\n"
	io, ih, i480, i360 := strings.Index(out, origin), strings.Index(out, hd), strings.Index(out, sd480), strings.Index(out, sd360)
	if io < 0 || ih < 0 || i480 < 0 || i360 < 0 {
		t.Fatalf("missing expected variant entries:\n%s", out)
	}
	if io >= ih || ih >= i480 || i480 >= i360 {
		t.Fatalf("variants must be sorted descending:\n%s", out)
	}
}

func TestBuildLiveMasterPlaylist_ProbeErrorAndTimeoutFallback(t *testing.T) {
	t.Run("probe error", func(t *testing.T) {
		live := &abrMockLiveClient{
			room:       abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE),
			ensureResp: abrEnsureResponse("origin", "720p"),
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live}).
			WithLiveStreamProber(&fakeLiveProber{err: errors.New("srs unavailable")})
		out, err := uc.BuildLiveMasterPlaylist(context.Background(), "room_abr")
		if err != nil {
			t.Fatalf("probe error must not fail playlist: %v", err)
		}
		if strings.Count(out, "#EXT-X-STREAM-INF:") != 1 || !strings.Contains(out, "/srs-live/live/room_abr.m3u8") {
			t.Fatalf("expected origin-only fallback, got:\n%s", out)
		}
	})

	t.Run("probe timeout", func(t *testing.T) {
		live := &abrMockLiveClient{
			room:       abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE),
			ensureResp: abrEnsureResponse("origin", "720p"),
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live}).
			WithLiveStreamProber(&fakeLiveProber{delay: 2 * time.Second})
		start := time.Now()
		out, err := uc.BuildLiveMasterPlaylist(context.Background(), "room_abr")
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("probe timeout must not fail playlist: %v", err)
		}
		if elapsed > 1500*time.Millisecond {
			t.Fatalf("probe timeout took too long: %v", elapsed)
		}
		if strings.Count(out, "#EXT-X-STREAM-INF:") != 1 || !strings.Contains(out, "/srs-live/live/room_abr.m3u8") {
			t.Fatalf("expected origin-only fallback, got:\n%s", out)
		}
	})
}

func TestBuildLiveMasterPlaylist_ValidationAndErrors(t *testing.T) {
	live := &abrMockLiveClient{
		room:       abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE),
		ensureResp: abrEnsureResponse("origin"),
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})

	if _, err := uc.BuildLiveMasterPlaylist(context.Background(), "   "); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for empty room_id, got %v", err)
	}
	if live.ensureCalls.Load() != 0 {
		t.Fatalf("EnsureLiveABR must not be called for invalid room_id")
	}

	missing := &abrMockLiveClient{getRoomErr: commonv1.ErrorErrorReasonRoomNotFound("not found")}
	ucMissing := biz.NewBffUsecase(biz.DownstreamClients{Live: missing})
	if _, err := ucMissing.BuildLiveMasterPlaylist(context.Background(), "room_x"); !commonv1.IsErrorReasonRoomNotFound(err) {
		t.Fatalf("expected RoomNotFound, got %v", err)
	}

	banned := &abrMockLiveClient{room: abrTestRoom(livev1.RoomStatus_ROOM_STATUS_BANNED)}
	ucBanned := biz.NewBffUsecase(biz.DownstreamClients{Live: banned})
	if _, err := ucBanned.BuildLiveMasterPlaylist(context.Background(), "room_abr"); !commonv1.IsErrorReasonContentModerationBlocked(err) {
		t.Fatalf("expected ContentModerationBlocked, got %v", err)
	}
	if banned.ensureCalls.Load() != 0 {
		t.Fatalf("EnsureLiveABR must not be called for banned room")
	}
}

func TestBuildLiveMasterPlaylist_PrefixOverrideAndNoProber(t *testing.T) {
	live := &abrMockLiveClient{
		room:       abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE),
		ensureResp: abrEnsureResponse("origin", "720p"),
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live}).WithLiveHLSPublicPrefix("custom-live/")
	out, err := uc.BuildLiveMasterPlaylist(context.Background(), "room_abr")
	if err != nil {
		t.Fatalf("BuildLiveMasterPlaylist failed: %v", err)
	}
	if !strings.Contains(out, "/custom-live/live/room_abr.m3u8") {
		t.Fatalf("expected overridden public prefix, got:\n%s", out)
	}
	if strings.Count(out, "#EXT-X-STREAM-INF:") != 1 {
		t.Fatalf("without prober expected origin-only playlist, got:\n%s", out)
	}

	t.Setenv("LIVE_HLS_PUBLIC_PREFIX", "/env-hls/")
	envUC := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
	envOut, err := envUC.BuildLiveMasterPlaylist(context.Background(), "room_abr")
	if err != nil {
		t.Fatalf("BuildLiveMasterPlaylist with env prefix failed: %v", err)
	}
	if !strings.Contains(envOut, "/env-hls/live/room_abr.m3u8") {
		t.Fatalf("expected env public prefix, got:\n%s", envOut)
	}
}

func TestEnterLiveRoom_ABRIntegration(t *testing.T) {
	for _, status := range []livev1.RoomStatus{
		livev1.RoomStatus_ROOM_STATUS_LIVE,
		livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
	} {
		live := &abrMockLiveClient{
			room:       abrTestRoom(status),
			ensureResp: abrEnsureResponse("origin", "720p"),
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		resp, err := uc.EnterLiveRoom(context.Background(), &bffwebv1.EnterLiveRoomRequest{RoomId: "room_abr"})
		if err != nil {
			t.Fatalf("EnterLiveRoom status=%v failed: %v", status, err)
		}
		if resp.GetAbrMasterHlsUrl() != "/api/v1/live/rooms/room_abr/master.m3u8" {
			t.Fatalf("unexpected abr_master_hls_url: %q", resp.GetAbrMasterHlsUrl())
		}
		if resp.GetAbrMode() != "pull_on_demand" {
			t.Fatalf("unexpected abr_mode: %q", resp.GetAbrMode())
		}
		if len(resp.GetAbrProfiles()) != 2 {
			t.Fatalf("expected 2 abr_profiles, got %d", len(resp.GetAbrProfiles()))
		}
		if live.ensureCalls.Load() != 1 {
			t.Fatalf("expected EnsureLiveABR called once for status=%v, got %d", status, live.ensureCalls.Load())
		}
		for _, mod := range resp.GetDegradedModules() {
			if mod == "live-abr" {
				t.Fatalf("live-abr must not be degraded on success: %v", resp.GetDegradedModules())
			}
		}
	}
}

func TestEnterLiveRoom_ABRDegradesGracefully(t *testing.T) {
	t.Run("ensure error", func(t *testing.T) {
		live := &abrMockLiveClient{
			room:      abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE),
			ensureErr: errors.New("live-ctrl unavailable"),
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		resp, err := uc.EnterLiveRoom(context.Background(), &bffwebv1.EnterLiveRoomRequest{RoomId: "room_abr"})
		if err != nil {
			t.Fatalf("EnterLiveRoom must degrade instead of failing: %v", err)
		}
		if resp.GetAbrMasterHlsUrl() != "/api/v1/live/rooms/room_abr/master.m3u8" {
			t.Fatalf("unexpected abr_master_hls_url: %q", resp.GetAbrMasterHlsUrl())
		}
		if !containsString(resp.GetDegradedModules(), "live-abr") {
			t.Fatalf("expected live-abr in degraded_modules, got %v", resp.GetDegradedModules())
		}
		if len(resp.GetAbrProfiles()) != 1 || resp.GetAbrProfiles()[0].GetQuality() != "origin" {
			t.Fatalf("expected origin fallback profile, got %+v", resp.GetAbrProfiles())
		}
	})

	t.Run("embedded nil client panic", func(t *testing.T) {
		live := &panicLiveClient{room: abrTestRoom(livev1.RoomStatus_ROOM_STATUS_LIVE)}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		resp, err := uc.EnterLiveRoom(context.Background(), &bffwebv1.EnterLiveRoomRequest{RoomId: "room_abr"})
		if err != nil {
			t.Fatalf("EnterLiveRoom must recover mock panic: %v", err)
		}
		if !containsString(resp.GetDegradedModules(), "live-abr") {
			t.Fatalf("expected live-abr degraded, got %v", resp.GetDegradedModules())
		}
		if len(resp.GetAbrProfiles()) != 1 || resp.GetAbrProfiles()[0].GetQuality() != "origin" {
			t.Fatalf("expected origin fallback profile, got %+v", resp.GetAbrProfiles())
		}
	})

	t.Run("idle room skips ensure", func(t *testing.T) {
		live := &abrMockLiveClient{
			room:       abrTestRoom(livev1.RoomStatus_ROOM_STATUS_IDLE),
			ensureResp: abrEnsureResponse("origin", "720p"),
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Live: live})
		resp, err := uc.EnterLiveRoom(context.Background(), &bffwebv1.EnterLiveRoomRequest{RoomId: "room_abr"})
		if err != nil {
			t.Fatalf("EnterLiveRoom idle failed: %v", err)
		}
		if live.ensureCalls.Load() != 0 {
			t.Fatalf("EnsureLiveABR must not be called for idle room")
		}
		if resp.GetAbrMasterHlsUrl() != "/api/v1/live/rooms/room_abr/master.m3u8" {
			t.Fatalf("master URL must always be set, got %q", resp.GetAbrMasterHlsUrl())
		}
		if containsString(resp.GetDegradedModules(), "live-abr") {
			t.Fatalf("idle room must not degrade live-abr: %v", resp.GetDegradedModules())
		}
		if len(resp.GetAbrProfiles()) != 1 || resp.GetAbrProfiles()[0].GetQuality() != "origin" {
			t.Fatalf("expected origin fallback profile for idle room, got %+v", resp.GetAbrProfiles())
		}
	})
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
