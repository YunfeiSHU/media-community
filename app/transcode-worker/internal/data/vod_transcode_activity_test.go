package data

import (
	"context"
	"encoding/json"
	"errors"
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
	"go.temporal.io/sdk/temporal"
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

func TestBuildABRLadder_AdaptiveSelectionWithoutUpscaling(t *testing.T) {
	tests := []struct {
		name     string
		meta     probeMetadata
		qualitys []string
		bitrates []int32
		copyTop  bool
		topCodec string
		heights  []int32
	}{
		{
			name:     "1080p h264 transcodes all rungs",
			meta:     probeMetadata{Width: 1920, Height: 1080, Codec: "h264"},
			qualitys: []string{"1080p", "720p", "480p"},
			bitrates: []int32{5000, 2500, 1000},
			copyTop:  false,
			topCodec: "h264",
			heights:  []int32{1080, 720, 480},
		},
		{
			name:     "4K hevc transcodes all rungs to h264 capped at 1080p",
			meta:     probeMetadata{Width: 3840, Height: 2160, Codec: "hevc"},
			qualitys: []string{"1080p", "720p", "480p"},
			bitrates: []int32{5000, 2500, 1000},
			copyTop:  false,
			topCodec: "h264",
			heights:  []int32{1080, 720, 480},
		},
		{
			name:     "1080p vp9 transcodes top rung to h264",
			meta:     probeMetadata{Width: 1920, Height: 1080, Codec: "vp9"},
			qualitys: []string{"1080p", "720p", "480p"},
			bitrates: []int32{5000, 2500, 1000},
			copyTop:  false,
			topCodec: "h264",
			heights:  []int32{1080, 720, 480},
		},
		{
			name:     "720p range transcodes top rung",
			meta:     probeMetadata{Width: 1280, Height: 800, Codec: "h264"},
			qualitys: []string{"720p", "480p"},
			bitrates: []int32{2500, 1000},
			copyTop:  false,
			topCodec: "h264",
			heights:  []int32{720, 480},
		},
		{
			name:     "480p range transcodes top rung",
			meta:     probeMetadata{Width: 960, Height: 600, Codec: "h264"},
			qualitys: []string{"480p", "360p"},
			bitrates: []int32{1000, 600},
			copyTop:  false,
			topCodec: "h264",
			heights:  []int32{480, 360},
		},
		{
			name:     "below 480p h264 single native transcode rung",
			meta:     probeMetadata{Width: 320, Height: 180, Codec: "h264"},
			qualitys: []string{"360p"},
			bitrates: []int32{600},
			copyTop:  false,
			topCodec: "h264",
			heights:  []int32{180},
		},
		{
			name:     "below 480p vp9 single native transcode rung",
			meta:     probeMetadata{Width: 320, Height: 180, Codec: "vp9"},
			qualitys: []string{"360p"},
			bitrates: []int32{600},
			copyTop:  false,
			topCodec: "h264",
			heights:  []int32{180},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rungs := buildABRLadder(tc.meta)
			if len(rungs) != len(tc.qualitys) {
				t.Fatalf("rung count = %d, want %d: %+v", len(rungs), len(tc.qualitys), rungs)
			}
			for i, rung := range rungs {
				if rung.Quality != tc.qualitys[i] {
					t.Fatalf("rung[%d].Quality = %q, want %q", i, rung.Quality, tc.qualitys[i])
				}
				if rung.BitrateKbps != tc.bitrates[i] {
					t.Fatalf("rung[%d].BitrateKbps = %d, want %d", i, rung.BitrateKbps, tc.bitrates[i])
				}
				if rung.Height != tc.heights[i] {
					t.Fatalf("rung[%d].Height = %d, want %d", i, rung.Height, tc.heights[i])
				}
				if rung.Width <= 0 || rung.Width%2 != 0 {
					t.Fatalf("rung[%d].Width = %d, want positive even width", i, rung.Width)
				}
				if rung.Height > tc.meta.Height {
					t.Fatalf("rung[%d] upscaled source: height %d > %d", i, rung.Height, tc.meta.Height)
				}
			}
			if rungs[0].CopyVideo != tc.copyTop {
				t.Fatalf("top CopyVideo = %v, want %v", rungs[0].CopyVideo, tc.copyTop)
			}
			if rungs[0].Codec != tc.topCodec {
				t.Fatalf("top Codec = %q, want %q", rungs[0].Codec, tc.topCodec)
			}
			if tc.copyTop {
				if rungs[0].Width != tc.meta.Width {
					t.Fatalf("copy top width = %d, want source width %d", rungs[0].Width, tc.meta.Width)
				}
			} else {
				wantW := evenWidthForHeight(tc.meta.Width, tc.meta.Height, rungs[0].Height)
				if rungs[0].Width != wantW {
					t.Fatalf("top width = %d, want %d", rungs[0].Width, wantW)
				}
			}
		})
	}

	// 1920x1080 -> 480p width should preserve 16:9 with an even value.
	rungs := buildABRLadder(probeMetadata{Width: 1920, Height: 1080, Codec: "h264"})
	if rungs[2].Width != 854 || rungs[2].Height != 480 {
		t.Fatalf("unexpected 480p dimensions: %dx%d", rungs[2].Width, rungs[2].Height)
	}
	if rungs[1].Width != 1280 || rungs[1].Height != 720 {
		t.Fatalf("unexpected 720p dimensions: %dx%d", rungs[1].Width, rungs[1].Height)
	}
}

func TestRenderMasterPlaylist_MultiVariant(t *testing.T) {
	rungs := []abrRung{
		{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, CopyVideo: true, Codec: "h264"},
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	want := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		`#EXT-X-STREAM-INF:BANDWIDTH=5128000,RESOLUTION=1920x1080,NAME="1080p",CODECS="avc1.640028"`,
		"1080p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,NAME="720p",CODECS="avc1.64001f"`,
		"720p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=1128000,RESOLUTION=854x480,NAME="480p",CODECS="avc1.4d401e"`,
		"480p/index.m3u8",
		"",
	}, "\n")
	if got := renderMasterPlaylist(rungs); got != want {
		t.Fatalf("master playlist mismatch:\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestBuildRungCMAFArgs_CopyAndTranscode(t *testing.T) {
	h264Meta := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
	copyRung := abrRung{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, CopyVideo: true, Codec: "h264"}
	copyArgs := buildRungCMAFArgs("input.mp4", copyRung, h264Meta, "superfast")
	copyJoined := strings.Join(copyArgs, " ")
	for _, needle := range []string{
		"-map 0:v:0", "-map 0:a:0?", "-c:v copy", "-c:a aac", "-b:a 128k", "-ar 48000", "-ac 2",
		"-f hls", "-hls_time 6", "-hls_list_size 0", "-hls_segment_type fmp4",
		"-hls_fmp4_init_filename init.mp4", "-hls_flags independent_segments",
		"-hls_segment_filename 1080p/seg_%03d.m4s", "1080p/index.m3u8",
	} {
		if !strings.Contains(copyJoined, needle) {
			t.Fatalf("copy rung args missing %q: %s", needle, copyJoined)
		}
	}
	if strings.Contains(copyJoined, "libx264") || strings.Contains(copyJoined, "-b:v") {
		t.Fatalf("copy rung should not transcode video: %s", copyJoined)
	}

	hevcMeta := probeMetadata{Width: 3840, Height: 2160, Codec: "hevc"}
	hevcRung := abrRung{Quality: "1080p", Width: 3840, Height: 2160, BitrateKbps: 5000, CopyVideo: true, Codec: "h265"}
	hevcJoined := strings.Join(buildRungCMAFArgs("input.mp4", hevcRung, hevcMeta, "superfast"), " ")
	if !strings.Contains(hevcJoined, "-c:v copy -tag:v hvc1") {
		t.Fatalf("HEVC copy rung missing hvc1 tag: %s", hevcJoined)
	}

	transcodeRung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	transcodeArgs := buildRungCMAFArgs("input.mp4", transcodeRung, h264Meta, "faster")
	transcodeJoined := strings.Join(transcodeArgs, " ")
	for _, needle := range []string{
		"-c:v libx264", "-preset faster", "-vf scale=-2:720",
		"-b:v 2500k", "-maxrate 2875k", "-bufsize 5000k",
		"-pix_fmt yuv420p", "-g 48", "-keyint_min 48", "-sc_threshold 0",
		"-force_key_frames expr:gte(t,n_forced*6)",
		"-c:a aac", "-b:a 128k", "-ar 48000", "-ac 2",
		"-hls_segment_filename 720p/seg_%03d.m4s", "720p/index.m3u8",
	} {
		if !strings.Contains(transcodeJoined, needle) {
			t.Fatalf("transcode rung args missing %q: %s", needle, transcodeJoined)
		}
	}

	if got := effectiveFFmpegPreset(VODPipelineConfig{}); got != "superfast" {
		t.Fatalf("default preset = %q, want superfast", got)
	}
	t.Setenv("VOD_FFMPEG_PRESET", "veryfast")
	if got := effectiveFFmpegPreset(VODPipelineConfig{}); got != "veryfast" {
		t.Fatalf("env preset = %q, want veryfast", got)
	}
	if got := effectiveFFmpegPreset(VODPipelineConfig{FFmpegPreset: "medium"}); got != "medium" {
		t.Fatalf("config preset = %q, want medium", got)
	}
}

func TestDetectObjectContentType_CMAF(t *testing.T) {
	cases := map[string]string{
		"master.m3u8":      "application/vnd.apple.mpegurl",
		"720p/index.m3u8":  "application/vnd.apple.mpegurl",
		"720p/init.mp4":    "video/mp4",
		"720p/seg_000.m4s": "video/mp4",
		"cover.jpg":        "image/jpeg",
		"sprite.jpg":       "image/jpeg",
	}
	for name, want := range cases {
		if got := detectObjectContentType(name); got != want {
			t.Fatalf("detectObjectContentType(%q) = %q, want %q", name, got, want)
		}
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
	t.Setenv("VOD_FFMPEG_PRESET", "")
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
	if cfg.FFmpegPreset != "superfast" {
		t.Fatalf("FFmpegPreset = %q, want superfast", cfg.FFmpegPreset)
	}
}

func TestVodTranscodeActivity_RealFFmpegHostPipeline(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	tmp := t.TempDir()
	src := filepath.Join(tmp, "source.mp4")
	gen := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=640x480:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=1000:duration=1",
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
	contentTypes := map[string]string{}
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
			contentTypes[key] = r.Header.Get("Content-Type")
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
		Endpoint:     server.URL,
		AccessKey:    "minioadmin",
		SecretKey:    "minioadmin",
		Region:       "us-east-1",
		RawBucket:    "raw-upload",
		VodBucket:    "vod-media",
		FFmpegBin:    "ffmpeg",
		FFmpegPreset: "superfast",
		UseDocker:    false,
		VODGRPCAddr:  "127.0.0.1:1",
		PackagerBin:  "packager-not-installed-for-fallback-test",
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	result, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_host_it",
		RawObjectKey: rawKey,
	})
	if err != nil {
		t.Fatalf("runPipeline failed: %v", err)
	}
	if result.DurationMs <= 0 || result.Width != 640 || result.Height != 480 || result.CoverPath != "/vod-media/vid_host_it/cover.jpg" {
		t.Fatalf("unexpected pipeline result: %+v", result)
	}
	if result.DashManifestPath != "" {
		t.Fatalf("HLS-only fallback must leave DashManifestPath empty, got %q", result.DashManifestPath)
	}
	if result.WatermarkSeed == "" {
		t.Fatalf("expected deterministic watermark seed in pipeline result")
	}
	if len(result.Rungs) != 2 ||
		result.Rungs[0].Quality != "480p" || result.Rungs[0].Width != 640 || result.Rungs[0].Height != 480 ||
		result.Rungs[1].Quality != "360p" || result.Rungs[1].Width != 480 || result.Rungs[1].Height != 360 {
		t.Fatalf("unexpected ABR rungs: %+v", result.Rungs)
	}
	mu.Lock()
	defer mu.Unlock()
	required := []string{
		"/vod-media/vid_host_it/cover.jpg",
		"/vod-media/vid_host_it/sprite.jpg",
		"/vod-media/vid_host_it/master.m3u8",
		"/vod-media/vid_host_it/480p/index.m3u8",
		"/vod-media/vid_host_it/480p/init.mp4",
		"/vod-media/vid_host_it/360p/index.m3u8",
		"/vod-media/vid_host_it/360p/init.mp4",
	}
	for _, key := range required {
		data, ok := objects[key]
		if !ok || len(data) == 0 {
			t.Fatalf("missing or empty uploaded object %s", key)
		}
	}
	for _, quality := range []string{"480p", "360p"} {
		segmentCount := 0
		for key := range objects {
			if strings.HasPrefix(key, "/vod-media/vid_host_it/"+quality+"/seg_") && strings.HasSuffix(key, ".m4s") {
				segmentCount++
			}
		}
		if segmentCount == 0 {
			t.Fatalf("expected CMAF segments for %s, got keys=%v", quality, mapKeys(objects))
		}
	}
	if _, ok := objects["/vod-media/vid_host_it/init.mp4"]; ok {
		t.Fatalf("legacy root init.mp4 should not be uploaded: %v", mapKeys(objects))
	}
	master := string(objects["/vod-media/vid_host_it/master.m3u8"])
	for _, needle := range []string{
		"#EXTM3U", "#EXT-X-VERSION:7", "#EXT-X-INDEPENDENT-SEGMENTS",
		`#EXT-X-STREAM-INF:BANDWIDTH=1128000,RESOLUTION=640x480,NAME="480p"`,
		"480p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=728000,RESOLUTION=480x360,NAME="360p"`,
		"360p/index.m3u8",
	} {
		if !strings.Contains(master, needle) {
			t.Fatalf("master.m3u8 missing %q:\n%s", needle, master)
		}
	}
	if strings.Index(master, "480p/index.m3u8") > strings.Index(master, "360p/index.m3u8") {
		t.Fatalf("master.m3u8 rungs not highest-to-lowest:\n%s", master)
	}
	for _, quality := range []string{"480p", "360p"} {
		playlist := string(objects["/vod-media/vid_host_it/"+quality+"/index.m3u8"])
		for _, needle := range []string{"#EXTM3U", `#EXT-X-MAP:URI="init.mp4"`, "seg_"} {
			if !strings.Contains(playlist, needle) {
				t.Fatalf("%s media playlist missing %q:\n%s", quality, needle, playlist)
			}
		}
	}
	expectedTypes := map[string]string{
		"/vod-media/vid_host_it/master.m3u8":     "application/vnd.apple.mpegurl",
		"/vod-media/vid_host_it/480p/index.m3u8": "application/vnd.apple.mpegurl",
		"/vod-media/vid_host_it/360p/index.m3u8": "application/vnd.apple.mpegurl",
		"/vod-media/vid_host_it/480p/init.mp4":   "video/mp4",
		"/vod-media/vid_host_it/360p/init.mp4":   "video/mp4",
		"/vod-media/vid_host_it/cover.jpg":       "image/jpeg",
		"/vod-media/vid_host_it/sprite.jpg":      "image/jpeg",
	}
	for key, want := range expectedTypes {
		if got := contentTypes[key]; got != want {
			t.Fatalf("content-type for %s = %q, want %q", key, got, want)
		}
	}
	for key, got := range contentTypes {
		if strings.HasSuffix(key, ".m4s") && got != "video/mp4" {
			t.Fatalf("content-type for segment %s = %q, want video/mp4", key, got)
		}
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
	mu             sync.Mutex
	transcode      *vodv1.UpdateTranscodeResultRequest
	transcodeCalls []*vodv1.UpdateTranscodeResultRequest
	audit          *vodv1.ApplyModerationResultRequest
	moderation     *vodv1.SubmitModerationRequest
	moderationResp *vodv1.SubmitModerationResponse
	moderationErr  error
	release        *vodv1.ReleaseHQUpgradeRequest
	releaseResult  bool
	releaseErr     error
}

func (f *fakeVodService) UpdateTranscodeResult(_ context.Context, req *vodv1.UpdateTranscodeResultRequest) (*vodv1.UpdateTranscodeResultResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.transcode = req
	f.transcodeCalls = append(f.transcodeCalls, req)
	return &vodv1.UpdateTranscodeResultResponse{Status: vodv1.VideoStatus_VIDEO_STATUS_AUDITING}, nil
}

func (f *fakeVodService) ApplyModerationResult(_ context.Context, req *vodv1.ApplyModerationResultRequest) (*vodv1.ApplyModerationResultResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audit = req
	return &vodv1.ApplyModerationResultResponse{Status: vodv1.VideoStatus_VIDEO_STATUS_READY}, nil
}

func (f *fakeVodService) SubmitModeration(_ context.Context, req *vodv1.SubmitModerationRequest) (*vodv1.SubmitModerationResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moderation = req
	if f.moderationErr != nil {
		return nil, f.moderationErr
	}
	if f.moderationResp != nil {
		return f.moderationResp, nil
	}
	return &vodv1.SubmitModerationResponse{
		Status:      vodv1.VideoStatus_VIDEO_STATUS_READY,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
	}, nil
}

func (f *fakeVodService) ReleaseHQUpgrade(_ context.Context, req *vodv1.ReleaseHQUpgradeRequest) (*vodv1.ReleaseHQUpgradeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.release = req
	if f.releaseErr != nil {
		return nil, f.releaseErr
	}
	return &vodv1.ReleaseHQUpgradeResponse{Released: f.releaseResult}, nil
}

func TestVodTranscodeActivity_ReportSuccessCallsVodGRPC(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()
	gsrv := grpc.NewServer()
	fake := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	cfg := VODPipelineConfig{VODGRPCAddr: lis.Addr().String()}
	cfg.VodBucket = "vod-media"
	act := NewVodTranscodeActivityWithConfig(cfg)
	err = act.reportSuccess(context.Background(), biz.VodTranscodeInput{
		VideoID: "vid_grpc_it", EnableDRM: true,
	}, &vodPipelineResult{
		DurationMs: 5000, Width: 1920, Height: 1080, Codec: "hevc",
		CoverPath:        "/vod-media/vid_grpc_it/cover.jpg",
		SpritePath:       "/vod-media/vid_grpc_it/sprite.jpg",
		HlsManifestPath:  "/vod-media/vid_grpc_it/master.m3u8",
		DashManifestPath: "/vod-media/vid_grpc_it/cmaf/manifest.mpd",
		WatermarkSeed:    "wm_seed_grpc_it",
		Rungs: []abrRung{
			{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, CopyVideo: true, Codec: "h265"},
			{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
			{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
		},
	})
	if err != nil {
		t.Fatalf("reportSuccess failed: %v", err)
	}
	fake.mu.Lock()
	transcode := fake.transcode
	audit := fake.audit
	fake.mu.Unlock()
	if transcode == nil || !transcode.GetSuccess() || transcode.GetDurationMs() != 5000 {
		t.Fatalf("unexpected UpdateTranscodeResult request: %+v", transcode)
	}
	if transcode.GetStage() != "standard" {
		t.Fatalf("stage = %q, want standard", transcode.GetStage())
	}
	if transcode.GetWatermarkSeed() != "wm_seed_grpc_it" {
		t.Fatalf("watermark seed = %q, want wm_seed_grpc_it", transcode.GetWatermarkSeed())
	}
	if audit != nil {
		t.Fatalf("reportSuccess must not hardcode auto-approval, got %+v", audit)
	}
	profiles := transcode.GetProfiles()
	if len(profiles) != 3 {
		t.Fatalf("expected 3 profiles, got %d: %+v", len(profiles), profiles)
	}
	wantProfiles := []struct {
		quality string
		width   int32
		height  int32
		bitrate int32
		codec   commonv1.VideoCodec
		path    string
	}{
		{"1080p", 1920, 1080, 5000, commonv1.VideoCodec_VIDEO_CODEC_H265, "/vod-media/vid_grpc_it/1080p/index.m3u8"},
		{"720p", 1280, 720, 2500, commonv1.VideoCodec_VIDEO_CODEC_H264, "/vod-media/vid_grpc_it/720p/index.m3u8"},
		{"480p", 854, 480, 1000, commonv1.VideoCodec_VIDEO_CODEC_H264, "/vod-media/vid_grpc_it/480p/index.m3u8"},
	}
	for i, want := range wantProfiles {
		got := profiles[i]
		if got.GetQuality() != want.quality || got.GetWidth() != want.width || got.GetHeight() != want.height ||
			got.GetBitrateKbps() != want.bitrate || got.GetCodec() != want.codec || got.GetPlaylistPath() != want.path {
			t.Fatalf("profile[%d] = %+v, want %+v", i, got, want)
		}
	}
	if audit != nil {
		t.Fatalf("unexpected ApplyModerationResult request: %+v", audit)
	}

	// Fast tier stage-1 callbacks declare stage="fast" and never auto-approve.
	err = act.reportSuccess(context.Background(), biz.VodTranscodeInput{
		VideoID: "vid_grpc_fast", EnableDRM: true, Tier: "fast",
	}, &vodPipelineResult{
		DurationMs: 1000, Width: 1280, Height: 720, Codec: "h264",
		Rungs: []abrRung{{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}},
	})
	if err != nil {
		t.Fatalf("fast reportSuccess failed: %v", err)
	}
	fake.mu.Lock()
	fastTranscode := fake.transcode
	fastAudit := fake.audit
	fake.mu.Unlock()
	if fastTranscode.GetStage() != "fast" {
		t.Fatalf("fast stage = %q, want fast", fastTranscode.GetStage())
	}
	if fastAudit != nil {
		t.Fatalf("fast reportSuccess must not call ApplyModerationResult: %+v", fastAudit)
	}
}

func TestVodTranscodeActivity_ModerateCallsSubmitModerationAndFailsClosed(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()
	gsrv := grpc.NewServer()
	fake := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	act := NewVodTranscodeActivityWithConfig(VODPipelineConfig{VODGRPCAddr: lis.Addr().String()})
	if err := act.Moderate(context.Background(), biz.VodTranscodeInput{VideoID: "vid_mod"}); err != nil {
		t.Fatalf("Moderate failed: %v", err)
	}
	fake.mu.Lock()
	req := fake.moderation
	fake.mu.Unlock()
	if req == nil || req.GetVideoId() != "vid_mod" {
		t.Fatalf("unexpected SubmitModeration request: %+v", req)
	}

	// Risk verdict returns BLOCKED without an RPC error; activity succeeds.
	fake.mu.Lock()
	fake.moderationResp = &vodv1.SubmitModerationResponse{
		Status:      vodv1.VideoStatus_VIDEO_STATUS_BLOCKED,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED,
		Reason:      "risk_labels=nsfw",
	}
	fake.mu.Unlock()
	if err := act.Moderate(context.Background(), biz.VodTranscodeInput{VideoID: "vid_blocked"}); err != nil {
		t.Fatalf("blocked moderation verdict should not be an activity error: %v", err)
	}

	// Auditor/RPC failure must fail closed by returning an error.
	fake.mu.Lock()
	fake.moderationErr = errors.New("content auditor is not configured")
	fake.mu.Unlock()
	if err := act.Moderate(context.Background(), biz.VodTranscodeInput{VideoID: "vid_fail_closed"}); err == nil {
		t.Fatalf("expected moderation error to fail closed")
	}
}

func TestVodTranscodeActivity_ReportFailureActivities(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()
	gsrv := grpc.NewServer()
	fake := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	act := NewVodTranscodeActivityWithConfig(VODPipelineConfig{VODGRPCAddr: lis.Addr().String()})
	if err := act.ReportTranscodeFailed(context.Background(), biz.VodTranscodeFailureInput{
		VideoID: "vid_fail", ErrorMessage: "ffmpeg exited 1",
	}); err != nil {
		t.Fatalf("ReportTranscodeFailed failed: %v", err)
	}
	fake.mu.Lock()
	transcode := fake.transcode
	fake.mu.Unlock()
	if transcode == nil || transcode.GetSuccess() || transcode.GetErrorMessage() != "ffmpeg exited 1" {
		t.Fatalf("unexpected failure report: %+v", transcode)
	}

	if err := act.ReportHeatUpgradeFailed(context.Background(), biz.VodHeatUpgradeFailureInput{
		VideoID: "vid_hq", Permanent: true, Reason: "NoSuchKey",
	}); err != nil {
		t.Fatalf("ReportHeatUpgradeFailed failed: %v", err)
	}
	fake.mu.Lock()
	release := fake.release
	fake.mu.Unlock()
	if release == nil || release.GetVideoId() != "vid_hq" || !release.GetPermanent() ||
		release.GetReason() != "NoSuchKey" {
		t.Fatalf("unexpected ReleaseHQUpgrade request: %+v", release)
	}
}

func TestVodTranscodeActivity_PermanentInputErrorIsNonRetryable(t *testing.T) {
	act := NewVodTranscodeActivityWithConfig(VODPipelineConfig{})
	err := act.Execute(context.Background(), biz.VodTranscodeInput{})
	if err == nil {
		t.Fatalf("expected validation error")
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		t.Fatalf("error = %T, want *temporal.ApplicationError", err)
	}
	if appErr.Type() != biz.NonRetryableTranscodeErrorType || !appErr.NonRetryable() {
		t.Fatalf("unexpected application error: type=%q nonRetryable=%v",
			appErr.Type(), appErr.NonRetryable())
	}
}

func TestVodTranscodeActivity_ReportSuccessLegacySingleProfileFallback(t *testing.T) {
	profiles := buildResultProfiles("/vod-media/vid_legacy", &vodPipelineResult{
		Width: 1280, Height: 720, Codec: "h264",
	})
	if len(profiles) != 1 {
		t.Fatalf("expected 1 fallback profile, got %d", len(profiles))
	}
	got := profiles[0]
	if got.GetQuality() != "720p" || got.GetBitrateKbps() != 2500 ||
		got.GetPlaylistPath() != "/vod-media/vid_legacy/720p/index.m3u8" {
		t.Fatalf("unexpected fallback profile: %+v", got)
	}
}

func TestLoadVODPipelineConfigFromEnv_OptionAB(t *testing.T) {
	t.Setenv("VOD_FFMPEG_MODE", "")
	t.Setenv("VOD_FFMPEG_DOCKER_CONTAINER", "")
	t.Setenv("VOD_WORK_DIR", "/scratch")
	t.Setenv("VOD_SCRATCH_TTL", "90m")

	cfg := LoadVODPipelineConfigFromEnv()
	if cfg.WorkDir != "/scratch" {
		t.Fatalf("WorkDir = %q, want /scratch", cfg.WorkDir)
	}
	if cfg.ScratchTTL != 90*time.Minute {
		t.Fatalf("ScratchTTL = %v, want 90m", cfg.ScratchTTL)
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		if cfg.UseDocker {
			t.Fatalf("expected UseDocker=false when local ffmpeg is on PATH (Option A/B)")
		}
		if cfg.FFmpegBin != "ffmpeg" {
			t.Fatalf("FFmpegBin = %q, want ffmpeg", cfg.FFmpegBin)
		}
	}

	t.Setenv("VOD_FFMPEG_MODE", "docker")
	t.Setenv("VOD_FFMPEG_DOCKER_CONTAINER", "local-infra-srs-1")
	t.Setenv("VOD_FFMPEG_BIN", "")
	dockerCfg := LoadVODPipelineConfigFromEnv()
	if _, err := exec.LookPath("docker"); err == nil && !dockerCfg.UseDocker {
		t.Fatalf("expected explicit VOD_FFMPEG_MODE=docker to enable UseDocker fallback")
	}

	t.Setenv("VOD_FFMPEG_MODE", "host")
	hostCfg := LoadVODPipelineConfigFromEnv()
	if hostCfg.UseDocker {
		t.Fatalf("expected VOD_FFMPEG_MODE=host to disable UseDocker")
	}
}

func TestReapStaleScratchDirs(t *testing.T) {
	root := t.TempDir()
	staleDir := filepath.Join(root, "vod-worker-vid_old-123")
	freshDir := filepath.Join(root, "vod-worker-vid_new-456")
	otherDir := filepath.Join(root, "unrelated-dir")
	for _, dir := range []string{staleDir, freshDir, otherDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	now := time.Now()
	staleTime := now.Add(-3 * time.Hour)
	if err := os.Chtimes(staleDir, staleTime, staleTime); err != nil {
		t.Fatalf("chtimes staleDir: %v", err)
	}

	reclaimed, err := ReapStaleScratchDirs(root, 2*time.Hour, now)
	if err != nil {
		t.Fatalf("ReapStaleScratchDirs failed: %v", err)
	}
	if reclaimed != 1 {
		t.Fatalf("reclaimed = %d, want 1", reclaimed)
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("staleDir should have been removed, stat err = %v", err)
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Fatalf("freshDir should remain, stat err = %v", err)
	}
	if _, err := os.Stat(otherDir); err != nil {
		t.Fatalf("otherDir should remain, stat err = %v", err)
	}
}
