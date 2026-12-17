package data

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"google.golang.org/grpc"
)

func TestParseProbeMetadata(t *testing.T) {
	sample := `
Input #0, mov,mp4,m4a,3gp,3g2,mj2, from 'input.mp4':
  Duration: 00:01:23.45, start: 0.000000, bitrate: 2569 kb/s
  Stream #0:0[0x1](und): Video: h264 (High), yuv420p(progressive), 1920x1080 [SAR 1:1 DAR 16:9], 2246 kb/s
  Stream #0:1[0x2](und): Audio: aac (LC), 48000 Hz, stereo, fltp, 128 kb/s
`
	meta := parseProbeMetadata(sample)
	if meta.DurationMs != 83450 {
		t.Fatalf("duration = %d, want 83450", meta.DurationMs)
	}
	if meta.Width != 1920 || meta.Height != 1080 || meta.Codec != "h264" {
		t.Fatalf("unexpected video metadata: %+v", meta)
	}
	if !meta.HasAudio {
		t.Fatalf("expected HasAudio=true")
	}

	hevc := parseProbeMetadata(`Duration: 00:00:10.00, start: 0.0
  Stream #0:0: Video: hevc (Main), yuv420p(tv), 3840x2160`)
	if !isHEVCCodec(hevc.Codec) || hevc.Width != 3840 || hevc.Height != 2160 {
		t.Fatalf("unexpected hevc metadata: %+v", hevc)
	}
}

func TestBuildSpriteFilter_10x6And60Frames(t *testing.T) {
	filter := buildSpriteFilter(12.345)
	want := "fps=60/12.345,scale=160:90,tile=10x6"
	if filter != want {
		t.Fatalf("sprite filter = %q, want %q", filter, want)
	}
	args := buildSpriteArgs(filter, "sprite.jpg")
	if !slices.Contains(args, "-vf") || !slices.Contains(args, filter) || !slices.Contains(args, "sprite.jpg") {
		t.Fatalf("unexpected sprite args: %v", args)
	}
}

func TestBuildCMAFArgs_HEVCAndH264(t *testing.T) {
	hevcArgs := buildCMAFArgs("in.mp4", "out/seg_%03d.m4s", "out/master.m3u8", true, false)
	joined := strings.Join(hevcArgs, " ")
	for _, needle := range []string{
		"-c:v copy", "-tag:v hvc1", "-f hls", "-hls_segment_type fmp4",
		"-hls_fmp4_init_filename init.mp4", "-hls_segment_filename out/seg_%03d.m4s",
		"out/master.m3u8",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("HEVC CMAF args missing %q: %s", needle, joined)
		}
	}
	if strings.Contains(joined, "libx264") {
		t.Fatalf("HEVC copy mode should not transcode: %s", joined)
	}

	h264Args := buildCMAFArgs("in.mp4", "out/seg_%03d.m4s", "out/master.m3u8", false, true)
	if !slices.Contains(h264Args, "copy") || slices.Contains(h264Args, "hvc1") {
		t.Fatalf("unexpected H264 copy args: %v", h264Args)
	}
	fallbackArgs := buildCMAFArgs("in.mp4", "out/seg_%03d.m4s", "out/master.m3u8", false, false)
	if !slices.Contains(fallbackArgs, "libx264") {
		t.Fatalf("fallback should transcode with libx264: %v", fallbackArgs)
	}
}

func TestPresignS3URL_SigV4Format(t *testing.T) {
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	signed, err := PresignS3URL(
		http.MethodGet, "http://127.0.0.1:9000", "minioadmin", "minioadmin",
		"us-east-1", "raw-upload", "raw/guest/vid_1.mp4", 15*time.Minute, now,
	)
	if err != nil {
		t.Fatalf("PresignS3URL failed: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if u.Host != "127.0.0.1:9000" || u.Path != "/raw-upload/raw/guest/vid_1.mp4" {
		t.Fatalf("unexpected url: %s", signed)
	}
	q := u.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" || len(q.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("unexpected SigV4 query: %s", signed)
	}
}

func TestVodTranscodeInput_JSONRoundTripBothNamingStyles(t *testing.T) {
	input := biz.VodTranscodeInput{VideoID: "vid_9", RawObjectKey: "raw/x.mp4", EnableDRM: true}
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded biz.VodTranscodeInput
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != input {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", decoded, input)
	}
	var camel biz.VodTranscodeInput
	if err := json.Unmarshal([]byte(`{"VideoID":"v","RawObjectKey":"r","EnableDRM":true}`), &camel); err != nil {
		t.Fatalf("unmarshal camel: %v", err)
	}
	if camel.VideoID != "v" || camel.RawObjectKey != "r" || !camel.EnableDRM {
		t.Fatalf("camel decode mismatch: %+v", camel)
	}
}

func TestLoadVODPipelineConfigFromEnv_HostMode(t *testing.T) {
	t.Setenv("VOD_FFMPEG_DOCKER_CONTAINER", "")
	t.Setenv("VOD_FFMPEG_MODE", "host")
	t.Setenv("VOD_FFMPEG_BIN", "")
	t.Setenv("MINIO_ENDPOINT", "http://minio.local:9000/")
	t.Setenv("VOD_GRPC_ADDR", "127.0.0.1:19001")
	cfg := LoadVODPipelineConfigFromEnv()
	if cfg.UseDocker {
		t.Fatalf("expected host ffmpeg mode")
	}
	if cfg.FFmpegBin != "ffmpeg" {
		t.Fatalf("FFmpegBin = %q, want ffmpeg", cfg.FFmpegBin)
	}
	if cfg.Endpoint != "http://minio.local:9000" || cfg.RawBucket != "raw-upload" || cfg.VodBucket != "vod-media" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.VODGRPCAddr != "127.0.0.1:19001" {
		t.Fatalf("VODGRPCAddr = %q", cfg.VODGRPCAddr)
	}
}

func TestVodTranscodeActivity_RealFFmpegHostPipeline(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	tmp := t.TempDir()
	src := filepath.Join(tmp, "source.mp4")
	gen := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=1000:duration=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", src,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("synthesize source failed: %v: %s", err, string(out))
	}
	sourceBytes, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}

	var mu sync.Mutex
	objects := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	rawKey := "raw/guest/source.mp4"
	objects["/raw-upload/"+rawKey] = sourceBytes
	cfg := VODPipelineConfig{
		Endpoint:    server.URL,
		AccessKey:   "minioadmin",
		SecretKey:   "minioadmin",
		Region:      "us-east-1",
		RawBucket:   "raw-upload",
		VodBucket:   "vod-media",
		FFmpegBin:   "ffmpeg",
		UseDocker:   false,
		VODGRPCAddr: "127.0.0.1:1",
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	result, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_host_it",
		RawObjectKey: rawKey,
	})
	if err != nil {
		t.Fatalf("runPipeline failed: %v", err)
	}
	if result.DurationMs <= 0 || result.Width != 320 || result.Height != 180 || result.CoverPath != "/vod-media/vid_host_it/cover.jpg" {
		t.Fatalf("unexpected pipeline result: %+v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	required := []string{
		"/vod-media/vid_host_it/cover.jpg",
		"/vod-media/vid_host_it/sprite.jpg",
		"/vod-media/vid_host_it/master.m3u8",
		"/vod-media/vid_host_it/init.mp4",
	}
	for _, key := range required {
		data, ok := objects[key]
		if !ok || len(data) == 0 {
			t.Fatalf("missing or empty uploaded object %s", key)
		}
	}
	segmentCount := 0
	for key := range objects {
		if strings.HasPrefix(key, "/vod-media/vid_host_it/seg_") && strings.HasSuffix(key, ".m4s") {
			segmentCount++
		}
	}
	if segmentCount == 0 {
		t.Fatalf("expected CMAF segments uploaded, got keys=%v", mapKeys(objects))
	}
	if !strings.Contains(string(objects["/vod-media/vid_host_it/master.m3u8"]), "#EXTM3U") {
		t.Fatalf("master.m3u8 is not a valid HLS playlist")
	}
}

func mapKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

type fakeVodService struct {
	vodv1.UnimplementedVodServiceServer
	mu        sync.Mutex
	transcode *vodv1.UpdateTranscodeResultRequest
	audit     *vodv1.ApplyModerationResultRequest
}

func (f *fakeVodService) UpdateTranscodeResult(_ context.Context, req *vodv1.UpdateTranscodeResultRequest) (*vodv1.UpdateTranscodeResultResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.transcode = req
	return &vodv1.UpdateTranscodeResultResponse{Status: vodv1.VideoStatus_VIDEO_STATUS_AUDITING}, nil
}

func (f *fakeVodService) ApplyModerationResult(_ context.Context, req *vodv1.ApplyModerationResultRequest) (*vodv1.ApplyModerationResultResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audit = req
	return &vodv1.ApplyModerationResultResponse{Status: vodv1.VideoStatus_VIDEO_STATUS_READY}, nil
}

func TestVodTranscodeActivity_ReportSuccessCallsVodGRPC(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer lis.Close()
	gsrv := grpc.NewServer()
	fake := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	cfg := VODPipelineConfig{VODGRPCAddr: lis.Addr().String()}
	act := NewVodTranscodeActivityWithConfig(cfg)
	err = act.reportSuccess(context.Background(), biz.VodTranscodeInput{
		VideoID: "vid_grpc_it", EnableDRM: true,
	}, &vodPipelineResult{
		DurationMs: 5000, Width: 1280, Height: 720, Codec: "h264",
		CoverPath:        "/vod-media/vid_grpc_it/cover.jpg",
		SpritePath:       "/vod-media/vid_grpc_it/sprite.jpg",
		HlsManifestPath:  "/vod-media/vid_grpc_it/master.m3u8",
		DashManifestPath: "/vod-media/vid_grpc_it/master.m3u8",
	})
	if err != nil {
		t.Fatalf("reportSuccess failed: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.transcode == nil || !fake.transcode.GetSuccess() || fake.transcode.GetDurationMs() != 5000 {
		t.Fatalf("unexpected UpdateTranscodeResult request: %+v", fake.transcode)
	}
	if len(fake.transcode.GetProfiles()) != 1 || fake.transcode.GetProfiles()[0].GetCodec() != commonv1.VideoCodec_VIDEO_CODEC_H264 {
		t.Fatalf("unexpected profiles: %+v", fake.transcode.GetProfiles())
	}
	if fake.audit == nil || fake.audit.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED {
		t.Fatalf("unexpected ApplyModerationResult request: %+v", fake.audit)
	}
}
