package data

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
)

func TestBuildABRLadderForTier(t *testing.T) {
	legacyMeta := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
	legacy := buildABRLadderForTier(legacyMeta, "", true)
	if len(legacy) != 3 || legacy[0].Quality != "1080p" || legacy[1].Quality != "720p" || legacy[2].Quality != "480p" {
		t.Fatalf("empty tier ladder mismatch: %+v", legacy)
	}

	t.Run("fast 1080p only emits 720p and 480p H.264", func(t *testing.T) {
		rungs := buildABRLadderForTier(legacyMeta, "fast", true)
		if len(rungs) != 2 {
			t.Fatalf("fast rungs = %d, want 2: %+v", len(rungs), rungs)
		}
		wantQualities := []string{"720p", "480p"}
		wantHeights := []int32{720, 480}
		wantBitrates := []int32{2500, 1000}
		for i, rung := range rungs {
			if rung.Quality != wantQualities[i] || rung.Height != wantHeights[i] ||
				rung.BitrateKbps != wantBitrates[i] || rung.CopyVideo || rung.Codec != "h264" {
				t.Fatalf("fast rung[%d] = %+v", i, rung)
			}
		}
	})

	t.Run("fast below 1080p keeps full legacy ladder", func(t *testing.T) {
		meta := probeMetadata{Width: 1280, Height: 720, Codec: "h264"}
		got := buildABRLadderForTier(meta, "fast", true)
		want := buildABRLadder(meta)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("fast 720p mismatch: got %+v want %+v", got, want)
		}
	})

	t.Run("hq 1080p without HEVC only produces 1080p", func(t *testing.T) {
		rungs := buildABRLadderForTier(legacyMeta, "hq", false)
		if len(rungs) != 1 || rungs[0].Quality != "1080p" || rungs[0].CopyVideo ||
			rungs[0].Codec != "h264" || rungs[0].Height != 1080 || rungs[0].BitrateKbps != 5000 {
			t.Fatalf("hq no-HEVC ladder = %+v", rungs)
		}
	})

	t.Run("hq 1080p with HEVC appends 1080p_hevc libx265 rung", func(t *testing.T) {
		rungs := buildABRLadderForTier(legacyMeta, "hq", true)
		if len(rungs) != 2 {
			t.Fatalf("hq HEVC rungs = %d, want 2: %+v", len(rungs), rungs)
		}
		if rungs[0].Quality != "1080p" || rungs[0].Codec != "h264" || rungs[0].CopyVideo {
			t.Fatalf("unexpected H.264 rung: %+v", rungs[0])
		}
		hevc := rungs[1]
		if hevc.Quality != "1080p_hevc" || hevc.Codec != "h265" || hevc.CopyVideo ||
			hevc.Width != 1920 || hevc.Height != 1080 || hevc.BitrateKbps != 3500 {
			t.Fatalf("unexpected HEVC rung: %+v", hevc)
		}
	})

	t.Run("hq 1080p vp9 transcodes H.264 rung and enables HEVC", func(t *testing.T) {
		meta := probeMetadata{Width: 1920, Height: 1080, Codec: "vp9"}
		rungs := buildABRLadderForTier(meta, "hq", true)
		if len(rungs) != 2 || rungs[0].CopyVideo || rungs[0].Codec != "h264" ||
			rungs[1].Quality != "1080p_hevc" || rungs[1].Codec != "h265" {
			t.Fatalf("vp9 hq ladder = %+v", rungs)
		}
	})

	t.Run("hq below 1080p produces native resolution HEVC rung", func(t *testing.T) {
		meta720 := probeMetadata{Width: 1280, Height: 720, Codec: "h264"}
		rungs := buildABRLadderForTier(meta720, "hq", true)
		if len(rungs) != 1 || rungs[0].Quality != "720p_hevc" || rungs[0].Codec != "h265" ||
			rungs[0].Height != 720 || rungs[0].Width != 1280 || rungs[0].BitrateKbps != 1750 ||
			rungs[0].CopyVideo {
			t.Fatalf("720p HEVC ladder = %+v", rungs)
		}
		if disabled := buildABRLadderForTier(meta720, "hq", false); len(disabled) != 0 {
			t.Fatalf("hq below 1080p without HEVC should be empty: %+v", disabled)
		}
		meta480 := probeMetadata{Width: 854, Height: 480, Codec: "h264"}
		rungs480 := buildABRLadderForTier(meta480, "hq", true)
		if len(rungs480) != 1 || rungs480[0].Quality != "480p_hevc" || rungs480[0].Height != 480 ||
			rungs480[0].BitrateKbps != 700 {
			t.Fatalf("480p HEVC ladder = %+v", rungs480)
		}
	})
}

func TestBuildRungCMAFArgs_HEVCTranscode(t *testing.T) {
	meta := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
	rung := abrRung{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265"}
	args := strings.Join(buildRungCMAFArgs("input.mp4", rung, meta, "superfast"), " ")
	for _, needle := range []string{
		"-c:v libx265", "-preset superfast", "-tag:v hvc1",
		"-vf scale=-2:1080", "-b:v 3500k", "-maxrate 4025k", "-bufsize 7000k",
		"-hls_segment_filename 1080p_hevc/seg_%03d.m4s", "1080p_hevc/index.m3u8",
	} {
		if !strings.Contains(args, needle) {
			t.Fatalf("HEVC transcode args missing %q: %s", needle, args)
		}
	}
	if strings.Contains(args, "libx264") {
		t.Fatalf("HEVC rung must not use libx264: %s", args)
	}

	hevcRungs := []abrRung{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "720p_hevc", Width: 1280, Height: 720, BitrateKbps: 1750, Codec: "h265"},
	}
	if mot := buildMOTCMAFArgs("input.mp4", hevcRungs, "superfast"); mot != nil {
		t.Fatalf("MOT should be disabled for HEVC rungs, got %v", mot)
	}
}

func TestParseMergeRenderMasterPlaylist_MultiCodec(t *testing.T) {
	existing := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		`#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,NAME="720p"`,
		"720p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=1128000,RESOLUTION=854x480,NAME="480p"`,
		"480p/index.m3u8",
		"",
	}, "\n")
	parsed := parseMasterPlaylistRungs(existing)
	if len(parsed) != 2 {
		t.Fatalf("parsed rungs = %d, want 2: %+v", len(parsed), parsed)
	}
	if parsed[0].Quality != "720p" || parsed[0].Width != 1280 || parsed[0].Height != 720 ||
		parsed[0].BitrateKbps != 2500 || parsed[0].Codec != "h264" {
		t.Fatalf("parsed 720p rung mismatch: %+v", parsed[0])
	}
	if parsed[1].Quality != "480p" || parsed[1].Height != 480 || parsed[1].BitrateKbps != 1000 {
		t.Fatalf("parsed 480p rung mismatch: %+v", parsed[1])
	}

	added := []abrRung{
		{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, CopyVideo: true, Codec: "h264"},
		{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265"},
	}
	merged := mergeABRLadders(parsed, added)
	if len(merged) != 4 {
		t.Fatalf("merged rungs = %d, want 4: %+v", len(merged), merged)
	}
	wantOrder := []string{"1080p", "1080p_hevc", "720p", "480p"}
	for i, quality := range wantOrder {
		if merged[i].Quality != quality {
			t.Fatalf("merged[%d] = %q, want %q", i, merged[i].Quality, quality)
		}
	}
	deduped := mergeABRLadders(merged, added)
	if len(deduped) != 4 {
		t.Fatalf("deduped rungs = %d, want 4", len(deduped))
	}

	master := renderMasterPlaylist(merged)
	for _, needle := range []string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		`#EXT-X-STREAM-INF:BANDWIDTH=5128000,RESOLUTION=1920x1080,NAME="1080p",CODECS="avc1.640028"`,
		"1080p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=3628000,RESOLUTION=1920x1080,NAME="1080p_hevc",CODECS="hvc1.1.6.L120.90"`,
		"1080p_hevc/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,NAME="720p",CODECS="avc1.64001f"`,
		"720p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=1128000,RESOLUTION=854x480,NAME="480p",CODECS="avc1.4d401e"`,
		"480p/index.m3u8",
	} {
		if !strings.Contains(master, needle) {
			t.Fatalf("merged master missing %q:\n%s", needle, master)
		}
	}
	if strings.Index(master, "1080p/index.m3u8") > strings.Index(master, "1080p_hevc/index.m3u8") ||
		strings.Index(master, "1080p_hevc/index.m3u8") > strings.Index(master, "720p/index.m3u8") ||
		strings.Index(master, "720p/index.m3u8") > strings.Index(master, "480p/index.m3u8") {
		t.Fatalf("master playlist not sorted high-to-low:\n%s", master)
	}

	roundTrip := parseMasterPlaylistRungs(master)
	if len(roundTrip) != 4 {
		t.Fatalf("roundtrip parsed rungs = %d, want 4", len(roundTrip))
	}
	if roundTrip[1].Quality != "1080p_hevc" || roundTrip[1].Codec != "h265" {
		t.Fatalf("roundtrip HEVC rung mismatch: %+v", roundTrip[1])
	}
	if parsedEmpty := parseMasterPlaylistRungs(""); len(parsedEmpty) != 0 {
		t.Fatalf("empty master should yield no rungs: %+v", parsedEmpty)
	}
}

type heatUpgradeHarness struct {
	activity  *VodTranscodeActivity
	apiServer *httptest.Server
	gsrv      *grpc.Server
	lis       net.Listener
	fakeVod   *fakeVodService

	mu           sync.Mutex
	objects      map[string][]byte
	contentTypes map[string]string
	tagRequests  []string
}

func newHeatUpgradeHarness(t *testing.T, failQuality string) *heatUpgradeHarness {
	t.Helper()
	h := &heatUpgradeHarness{
		objects:      make(map[string][]byte),
		contentTypes: make(map[string]string),
		fakeVod:      &fakeVodService{},
	}
	existingMaster := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		`#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,NAME="720p"`,
		"720p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=1128000,RESOLUTION=854x480,NAME="480p"`,
		"480p/index.m3u8",
		"",
	}, "\n")
	h.objects["/raw-upload/raw/guest/vid_hq.mp4"] = []byte("raw-source-bytes")
	h.objects["/vod-media/vid_hq/master.m3u8"] = []byte(existingMaster)
	h.objects["/vod-media/vid_hq/720p/index.m3u8"] = []byte("#EXTM3U\n720p\n")
	h.objects["/vod-media/vid_hq/480p/index.m3u8"] = []byte("#EXTM3U\n480p\n")

	h.apiServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			h.mu.Lock()
			data, ok := h.objects[r.URL.Path]
			h.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(r.URL.RawQuery, "tagging=") {
				h.mu.Lock()
				h.tagRequests = append(h.tagRequests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
				h.mu.Unlock()
				w.WriteHeader(http.StatusOK)
				return
			}
			h.mu.Lock()
			h.objects[r.URL.Path] = body
			h.contentTypes[r.URL.Path] = r.Header.Get("Content-Type")
			h.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(h.apiServer.Close)

	var err error
	h.lis, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	h.gsrv = grpc.NewServer()
	vodv1.RegisterVodServiceServer(h.gsrv, h.fakeVod)
	go func() { _ = h.gsrv.Serve(h.lis) }()
	t.Cleanup(func() {
		h.gsrv.Stop()
		_ = h.lis.Close()
	})

	cfg := VODPipelineConfig{
		Endpoint:             h.apiServer.URL,
		AccessKey:            "minioadmin",
		SecretKey:            "minioadmin",
		Region:               "us-east-1",
		RawBucket:            "raw-upload",
		VodBucket:            "vod-media",
		WorkDir:              t.TempDir(),
		FFmpegBin:            "ffmpeg",
		FFmpegPreset:         "superfast",
		UseDocker:            false,
		VODGRPCAddr:          h.lis.Addr().String(),
		MinFreeScratchBytes:  1,
		MaxScratchUsageRatio: 0.99,
		HQEnableHEVC:         true,
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	act.guard = NewScratchAdmissionGuard(cfg).
		WithStatFn(func(string) (DiskSpaceStats, error) {
			return DiskSpaceStats{FreeBytes: 5000, TotalBytes: 10000}, nil
		}).
		WithReapFn(func(string, time.Duration, time.Time) (int, error) { return 0, nil })
	runner := &ffmpegRunner{
		cfg: cfg,
		runFn: func(_ context.Context, ffmpegArgs ...string) ([]byte, error) {
			return []byte("Duration: 00:00:05.00, start: 0.000000, bitrate: 2000 kb/s\n  Stream #0:0: Video: h264 (High), yuv420p, 1920x1080\n"), nil
		},
	}
	runner.runInDirFn = func(_ context.Context, workDir string, ffmpegArgs ...string) ([]byte, error) {
		joined := strings.Join(ffmpegArgs, " ")
		quality := ""
		for _, arg := range ffmpegArgs {
			if strings.HasSuffix(arg, "/index.m3u8") {
				quality = strings.TrimSuffix(arg, "/index.m3u8")
			}
		}
		if quality == "" {
			return nil, fmt.Errorf("unable to determine output quality from args: %s", joined)
		}
		if failQuality != "" && quality == failQuality {
			return nil, fmt.Errorf("simulated encode failure for %s", quality)
		}
		if quality == "1080p_hevc" && !strings.Contains(joined, "libx265") {
			return nil, fmt.Errorf("HEVC rung did not use libx265: %s", joined)
		}
		dir := filepath.Join(workDir, filepath.FromSlash(quality))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte("#EXTM3U\n#EXTINF:5.000,\nseg_000.m4s\n"), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "init.mp4"), []byte("init"), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "seg_000.m4s"), []byte("segment"), 0o644); err != nil {
			return nil, err
		}
		return []byte("ok"), nil
	}
	act.runner = runner
	h.activity = act
	return h
}

func (h *heatUpgradeHarness) object(key string) ([]byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, ok := h.objects[key]
	if !ok {
		return nil, false
	}
	copied := append([]byte(nil), data...)
	return copied, true
}

func TestExecuteHeatUpgrade_MergesMasterAndDoesNotBreakReadyVideo(t *testing.T) {
	h := newHeatUpgradeHarness(t, "")
	err := h.activity.ExecuteHeatUpgrade(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_hq",
		RawObjectKey: "raw/guest/vid_hq.mp4",
	})
	if err != nil {
		t.Fatalf("ExecuteHeatUpgrade failed: %v", err)
	}

	for _, key := range []string{
		"/vod-media/vid_hq/1080p/index.m3u8",
		"/vod-media/vid_hq/1080p/init.mp4",
		"/vod-media/vid_hq/1080p/seg_000.m4s",
		"/vod-media/vid_hq/1080p_hevc/index.m3u8",
		"/vod-media/vid_hq/1080p_hevc/init.mp4",
		"/vod-media/vid_hq/1080p_hevc/seg_000.m4s",
	} {
		if data, ok := h.object(key); !ok || len(data) == 0 {
			t.Fatalf("missing or empty uploaded HQ object %s", key)
		}
	}
	if data, ok := h.object("/vod-media/vid_hq/720p/index.m3u8"); !ok || !strings.Contains(string(data), "720p") {
		t.Fatalf("existing 720p variant should be preserved, got %q ok=%v", string(data), ok)
	}
	masterBytes, ok := h.object("/vod-media/vid_hq/master.m3u8")
	if !ok {
		t.Fatalf("updated master.m3u8 missing")
	}
	master := string(masterBytes)
	for _, needle := range []string{
		`NAME="720p"`, "720p/index.m3u8",
		`NAME="480p"`, "480p/index.m3u8",
		`NAME="1080p",CODECS="avc1.640028"`, "1080p/index.m3u8",
		`NAME="1080p_hevc",CODECS="hvc1.1.6.L120.90"`, "1080p_hevc/index.m3u8",
	} {
		if !strings.Contains(master, needle) {
			t.Fatalf("merged master missing %q:\n%s", needle, master)
		}
	}
	if strings.Count(master, "1080p/index.m3u8") != 1 || strings.Count(master, "720p/index.m3u8") != 1 {
		t.Fatalf("master contains duplicate rungs:\n%s", master)
	}
	h.mu.Lock()
	masterContentType := h.contentTypes["/vod-media/vid_hq/master.m3u8"]
	tagRequests := append([]string(nil), h.tagRequests...)
	h.mu.Unlock()
	if masterContentType != "application/vnd.apple.mpegurl" {
		t.Fatalf("master content-type = %q", masterContentType)
	}
	if len(tagRequests) != 1 {
		t.Fatalf("raw tag requests = %v, want 1 transcoded=true tag", tagRequests)
	}

	h.fakeVod.mu.Lock()
	transcode := h.fakeVod.transcode
	audit := h.fakeVod.audit
	h.fakeVod.mu.Unlock()
	if transcode == nil || !transcode.GetSuccess() || transcode.GetVideoId() != "vid_hq" {
		t.Fatalf("unexpected HQ UpdateTranscodeResult callback: %+v", transcode)
	}
	if transcode.GetStage() != "hq" {
		t.Fatalf("HQ callback stage = %q, want hq", transcode.GetStage())
	}
	if transcode.GetHlsManifestPath() != "/vod-media/vid_hq/master.m3u8" {
		t.Fatalf("unexpected HLS manifest path in callback: %q", transcode.GetHlsManifestPath())
	}
	if audit != nil {
		t.Fatalf("stage-2 HQ upgrade must not call ApplyModerationResult: %+v", audit)
	}
	gotQualities := map[string]bool{}
	for _, profile := range transcode.GetProfiles() {
		gotQualities[profile.GetQuality()] = true
	}
	if !gotQualities["1080p"] || !gotQualities["1080p_hevc"] || len(transcode.GetProfiles()) != 2 {
		t.Fatalf("unexpected HQ callback profiles: %+v", transcode.GetProfiles())
	}
}

func TestExecuteHeatUpgrade_HEVCFailureDegradesGracefully(t *testing.T) {
	h := newHeatUpgradeHarness(t, "1080p_hevc")
	err := h.activity.ExecuteHeatUpgrade(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_hq",
		RawObjectKey: "raw/guest/vid_hq.mp4",
	})
	if err != nil {
		t.Fatalf("HEVC failure must not fail stage-2 when H.264 1080p succeeds: %v", err)
	}
	if _, ok := h.object("/vod-media/vid_hq/1080p/index.m3u8"); !ok {
		t.Fatalf("1080p H.264 rung should still be uploaded")
	}
	if _, ok := h.object("/vod-media/vid_hq/1080p_hevc/index.m3u8"); ok {
		t.Fatalf("failed HEVC rung should be skipped")
	}
	masterBytes, _ := h.object("/vod-media/vid_hq/master.m3u8")
	master := string(masterBytes)
	if !strings.Contains(master, `NAME="1080p"`) {
		t.Fatalf("master missing H.264 1080p after HEVC fallback:\n%s", master)
	}
	if strings.Contains(master, "1080p_hevc") {
		t.Fatalf("master should not reference failed HEVC rung:\n%s", master)
	}
	h.fakeVod.mu.Lock()
	transcode := h.fakeVod.transcode
	h.fakeVod.mu.Unlock()
	if transcode == nil || !transcode.GetSuccess() || len(transcode.GetProfiles()) != 1 ||
		transcode.GetProfiles()[0].GetQuality() != "1080p" {
		t.Fatalf("unexpected fallback callback profiles: %+v", transcode)
	}
}

func TestExecuteHeatUpgrade_FailureNeverReportsVideoFailed(t *testing.T) {
	h := newHeatUpgradeHarness(t, "1080p")
	err := h.activity.ExecuteHeatUpgrade(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_hq",
		RawObjectKey: "raw/guest/vid_hq.mp4",
	})
	if err == nil {
		t.Fatalf("expected error when H.264 1080p encode fails")
	}
	h.fakeVod.mu.Lock()
	transcode := h.fakeVod.transcode
	audit := h.fakeVod.audit
	h.fakeVod.mu.Unlock()
	if transcode != nil {
		t.Fatalf("stage-2 failure must not call UpdateTranscodeResult with Success=false: %+v", transcode)
	}
	if audit != nil {
		t.Fatalf("stage-2 failure must not call ApplyModerationResult: %+v", audit)
	}
	masterBytes, _ := h.object("/vod-media/vid_hq/master.m3u8")
	if !strings.Contains(string(masterBytes), "720p/index.m3u8") || strings.Contains(string(masterBytes), "1080p") {
		t.Fatalf("existing READY master playlist must stay intact on failure:\n%s", string(masterBytes))
	}
}

func TestExecuteHeatUpgrade_RawObjectMissingIsNonRetryable(t *testing.T) {
	h := newHeatUpgradeHarness(t, "")
	h.mu.Lock()
	delete(h.objects, "/raw-upload/raw/guest/vid_hq.mp4")
	h.mu.Unlock()

	err := h.activity.ExecuteHeatUpgrade(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_hq",
		RawObjectKey: "raw/guest/vid_hq.mp4",
	})
	if err == nil {
		t.Fatalf("expected error when raw object expired")
	}
	if !errors.Is(err, ErrMinioObjectNotFound) {
		t.Fatalf("error must wrap ErrMinioObjectNotFound: %v", err)
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		t.Fatalf("error = %T, want *temporal.ApplicationError", err)
	}
	if appErr.Type() != biz.NonRetryableTranscodeErrorType || !appErr.NonRetryable() {
		t.Fatalf("raw-missing error must be non-retryable type %q, got type=%q nonRetryable=%v",
			biz.NonRetryableTranscodeErrorType, appErr.Type(), appErr.NonRetryable())
	}
	if !strings.Contains(strings.ToLower(err.Error()), biz.RawObjectNotFoundMarker) {
		t.Fatalf("raw-missing error must include marker %q: %v", biz.RawObjectNotFoundMarker, err)
	}
	h.fakeVod.mu.Lock()
	transcode := h.fakeVod.transcode
	release := h.fakeVod.release
	h.fakeVod.mu.Unlock()
	if transcode != nil {
		t.Fatalf("heat upgrade activity failure must not mark READY video FAILED: %+v", transcode)
	}
	if release != nil {
		t.Fatalf("heat upgrade activity must not call ReleaseHQUpgrade directly: %+v", release)
	}
}

func TestExecute_RawObjectMissingIsNonRetryable(t *testing.T) {
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer s3Server.Close()

	cfg := VODPipelineConfig{
		Endpoint:    s3Server.URL,
		AccessKey:   "minioadmin",
		SecretKey:   "minioadmin",
		Region:      "us-east-1",
		RawBucket:   "raw-upload",
		VodBucket:   "vod-media",
		WorkDir:     t.TempDir(),
		UseDocker:   false,
		VODGRPCAddr: "127.0.0.1:1",
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	act.guard = enoughScratchGuard(cfg)
	err := act.Execute(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_missing_raw",
		RawObjectKey: "raw/guest/missing.mp4",
	})
	if err == nil {
		t.Fatalf("expected error for missing raw object")
	}
	if !errors.Is(err, ErrMinioObjectNotFound) {
		t.Fatalf("error must wrap ErrMinioObjectNotFound: %v", err)
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		t.Fatalf("error = %T, want *temporal.ApplicationError", err)
	}
	if appErr.Type() != biz.NonRetryableTranscodeErrorType || !appErr.NonRetryable() {
		t.Fatalf("missing raw object must be non-retryable, got type=%q nonRetryable=%v",
			appErr.Type(), appErr.NonRetryable())
	}
}

func TestReportSuccess_Fast1080PreservesRawObject(t *testing.T) {
	tagRequests := make(chan string, 2)
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case tagRequests <- r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer s3Server.Close()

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

	cfg := VODPipelineConfig{
		Endpoint:    s3Server.URL,
		AccessKey:   "minioadmin",
		SecretKey:   "minioadmin",
		Region:      "us-east-1",
		RawBucket:   "raw-upload",
		VodBucket:   "vod-media",
		VODGRPCAddr: lis.Addr().String(),
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	err = act.reportSuccess(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_fast_1080",
		RawObjectKey: "raw/guest/vid_fast_1080.mp4",
		Tier:         "fast",
	}, &vodPipelineResult{
		DurationMs: 1000,
		Width:      1920,
		Height:     1080,
		Codec:      "h264",
		Rungs: []abrRung{
			{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
			{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
		},
	})
	if err != nil {
		t.Fatalf("reportSuccess failed: %v", err)
	}
	select {
	case req := <-tagRequests:
		t.Fatalf("fast stage-1 1080p source must keep raw object for stage-2, but tagged: %s", req)
	case <-time.After(80 * time.Millisecond):
	}

	// Fast publish of a <=720p source can be tagged immediately.
	err = act.reportSuccess(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_fast_720",
		RawObjectKey: "raw/guest/vid_fast_720.mp4",
		Tier:         "fast",
	}, &vodPipelineResult{
		DurationMs: 1000,
		Width:      1280,
		Height:     720,
		Codec:      "h264",
		Rungs:      []abrRung{{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}},
	})
	if err != nil {
		t.Fatalf("reportSuccess 720p failed: %v", err)
	}
	select {
	case req := <-tagRequests:
		if !strings.Contains(req, "tagging=") {
			t.Fatalf("unexpected tag request: %s", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("expected raw tagging for fast <=720p publish")
	}
}

func TestLoadVODPipelineConfigFromEnv_HQEnableHEVC(t *testing.T) {
	t.Setenv("VOD_FFMPEG_MODE", "host")
	t.Setenv("VOD_FFMPEG_DOCKER_CONTAINER", "")
	t.Setenv("VOD_HQ_ENABLE_HEVC", "")
	if cfg := LoadVODPipelineConfigFromEnv(); !cfg.HQEnableHEVC {
		t.Fatalf("HQEnableHEVC default = false, want true")
	}
	t.Setenv("VOD_HQ_ENABLE_HEVC", "false")
	if cfg := LoadVODPipelineConfigFromEnv(); cfg.HQEnableHEVC {
		t.Fatalf("HQEnableHEVC = true for VOD_HQ_ENABLE_HEVC=false")
	}
	t.Setenv("VOD_HQ_ENABLE_HEVC", "not-a-bool")
	if cfg := LoadVODPipelineConfigFromEnv(); !cfg.HQEnableHEVC {
		t.Fatalf("invalid VOD_HQ_ENABLE_HEVC should fall back to true")
	}
}
