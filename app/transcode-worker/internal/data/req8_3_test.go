package data

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
)

func TestBuildRungCMAFArgs_AlignedEncodingAndWatermark(t *testing.T) {
	meta := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
	seed := "seed-req83-args"
	rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	args := buildRungCMAFArgs("input.mp4", rung, meta, "superfast", seed)
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"-c:v libx264", "-preset superfast",
		"-flags +cgop", "-x264-params open-gop=0",
		"-pix_fmt yuv420p",
		"-color_primaries bt709", "-color_trc bt709", "-colorspace bt709",
		"-avoid_negative_ts make_zero",
		"-g 48 -keyint_min 48 -sc_threshold 0 -force_key_frames expr:gte(t,n_forced*6)",
		"-c:a aac -b:a 128k -ar 48000 -ac 2",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("aligned rung args missing %q: %s", needle, joined)
		}
	}
	tag := biz.EncodeForensicTag(seed, biz.DefaultForensicBatchID)
	if !strings.Contains(joined, "-metadata comment=wm:"+tag) {
		t.Fatalf("rung args missing watermark metadata for tag %s: %s", tag, joined)
	}
	if !strings.Contains(joined, "drawtext=") || !strings.Contains(joined, "text='"+tag+"'") {
		t.Fatalf("rung args missing blind watermark filter for tag %s: %s", tag, joined)
	}
	vfIndex := -1
	for i, arg := range args {
		if arg == "-vf" && i+1 < len(args) {
			vfIndex = i
			break
		}
	}
	if vfIndex < 0 || !strings.HasPrefix(args[vfIndex+1], "scale=-2:720,drawtext=") {
		t.Fatalf("watermark filter must be appended after scale chain, got args=%v", args)
	}
	verifiedSeed, verifiedBatch, ok := biz.VerifyForensicTag(tag)
	if !ok || verifiedSeed != seed || verifiedBatch != biz.DefaultForensicBatchID {
		t.Fatalf("forensic tag verify failed: ok=%v seed=%q batch=%q", ok, verifiedSeed, verifiedBatch)
	}

	hevcArgs := strings.Join(buildRungCMAFArgs("input.mp4", abrRung{
		Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265",
	}, meta, "superfast", seed), " ")
	for _, needle := range []string{
		"-c:v libx265", "-preset superfast", "-tag:v hvc1",
		"-flags +cgop", "-x265-params open-gop=0",
		"-color_primaries bt709", "-color_trc bt709", "-colorspace bt709",
		"-avoid_negative_ts make_zero",
	} {
		if !strings.Contains(hevcArgs, needle) {
			t.Fatalf("aligned HEVC args missing %q: %s", needle, hevcArgs)
		}
	}

	motRungs := []abrRung{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	motArgs := buildMOTCMAFArgs("input.mp4", motRungs, "superfast", seed)
	motJoined := strings.Join(motArgs, " ")
	for _, needle := range []string{
		"-filter_complex [0:v]split=2[v0][v1];[v0]scale=-2:720,drawtext=",
		";[v1]scale=-2:480,drawtext=",
		"-flags +cgop", "-x264-params open-gop=0",
		"-color_primaries bt709", "-color_trc bt709", "-colorspace bt709",
		"-avoid_negative_ts make_zero",
		"-c:a aac -b:a 128k -ar 48000 -ac 2",
	} {
		if !strings.Contains(motJoined, needle) {
			t.Fatalf("MOT args missing %q: %s", needle, motJoined)
		}
	}
	if strings.Count(motJoined, "-metadata comment=wm:"+tag) != 2 {
		t.Fatalf("expected watermark metadata on both MOT outputs: %s", motJoined)
	}
	if strings.Count(motJoined, "-x264-params open-gop=0") != 2 {
		t.Fatalf("expected closed GOP params on both MOT outputs: %s", motJoined)
	}
	if strings.Count(motJoined, "text='"+tag+"'") != 4 {
		t.Fatalf("expected blind watermark filter on both MOT outputs: %s", motJoined)
	}

	mp4Args := strings.Join(buildRungMP4Args("input.mp4", "out.mp4", rung, "superfast", seed), " ")
	for _, needle := range []string{
		"-vf scale=-2:720,drawtext=", "-metadata comment=wm:" + tag,
		"-flags +cgop", "-color_primaries bt709", "-avoid_negative_ts make_zero",
		"-c:a aac -b:a 128k -ar 48000 -ac 2", "-movflags +faststart out.mp4",
	} {
		if !strings.Contains(mp4Args, needle) {
			t.Fatalf("intermediate MP4 args missing %q: %s", needle, mp4Args)
		}
	}
}

func writeFakePlaylist(t *testing.T, root, quality string, durations []float64) {
	t.Helper()
	dir := filepath.Join(root, quality)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", quality, err)
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n")
	for i, duration := range durations {
		b.WriteString("#EXTINF:")
		b.WriteString(strconv.FormatFloat(duration, 'f', 3, 64))
		b.WriteString(",\n")
		segment := strconv.Itoa(i)
		for len(segment) < 3 {
			segment = "0" + segment
		}
		b.WriteString("seg_" + segment + ".m4s\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write playlist %s: %v", quality, err)
	}
}

func TestValidateABRRenditionAlignment(t *testing.T) {
	rungs := []abrRung{
		{Quality: "1080p"},
		{Quality: "720p"},
		{Quality: "480p"},
	}

	t.Run("aligned playlists pass", func(t *testing.T) {
		dir := t.TempDir()
		writeFakePlaylist(t, dir, "1080p", []float64{6, 6, 3.5})
		writeFakePlaylist(t, dir, "720p", []float64{6.02, 5.98, 3.5})
		writeFakePlaylist(t, dir, "480p", []float64{6, 6, 3.5})
		if err := ValidateABRRenditionAlignment(dir, rungs); err != nil {
			t.Fatalf("aligned playlists rejected: %v", err)
		}
	})

	t.Run("segment count mismatch is rejected", func(t *testing.T) {
		dir := t.TempDir()
		writeFakePlaylist(t, dir, "1080p", []float64{6, 6, 3.5})
		writeFakePlaylist(t, dir, "720p", []float64{6, 6})
		writeFakePlaylist(t, dir, "480p", []float64{6, 6, 3.5})
		err := ValidateABRRenditionAlignment(dir, rungs)
		if err == nil || !strings.Contains(err.Error(), "segments") {
			t.Fatalf("expected segment count mismatch error, got %v", err)
		}
	})

	t.Run("segment duration drift is rejected", func(t *testing.T) {
		dir := t.TempDir()
		writeFakePlaylist(t, dir, "1080p", []float64{6, 6, 3.5})
		writeFakePlaylist(t, dir, "720p", []float64{8.5, 6, 3.5})
		writeFakePlaylist(t, dir, "480p", []float64{6, 6, 3.5})
		err := ValidateABRRenditionAlignment(dir, rungs)
		if err == nil || !strings.Contains(err.Error(), "segment 0") {
			t.Fatalf("expected segment drift error, got %v", err)
		}
	})

	t.Run("cumulative total duration drift is rejected", func(t *testing.T) {
		dir := t.TempDir()
		writeFakePlaylist(t, dir, "1080p", []float64{6, 6, 6, 6})
		writeFakePlaylist(t, dir, "720p", []float64{6.4, 6.4, 6.4, 6.4})
		writeFakePlaylist(t, dir, "480p", []float64{6, 6, 6, 6})
		err := ValidateABRRenditionAlignment(dir, rungs)
		if err == nil || !strings.Contains(err.Error(), "total duration") {
			t.Fatalf("expected total duration drift error, got %v", err)
		}
	})
}

func TestParseFFprobeJSON_ValidAndDegraded(t *testing.T) {
	valid := []byte(`{
		"format": {"duration": "83.45"},
		"streams": [
			{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"avg_frame_rate":"25/1"},
			{"codec_type":"audio","codec_name":"aac"}
		]
	}`)
	meta, err := ParseFFprobeJSON(valid)
	if err != nil {
		t.Fatalf("ParseFFprobeJSON(valid) failed: %v", err)
	}
	if meta.DurationMs != 83450 || meta.Width != 1920 || meta.Height != 1080 ||
		meta.Codec != "h264" || !meta.HasAudio || meta.FrameRate != 25 || meta.ProbeDegraded {
		t.Fatalf("unexpected valid ffprobe metadata: %+v", meta)
	}

	missingDuration := []byte(`{"format":{},"streams":[{"codec_type":"video","codec_name":"h264","width":1280,"height":720}]}`)
	degraded, err := ParseFFprobeJSON(missingDuration)
	if err != nil {
		t.Fatalf("ParseFFprobeJSON(missing duration) returned error: %v", err)
	}
	if !degraded.ProbeDegraded || degraded.DurationMs != 0 || degraded.Width != 1280 || degraded.Height != 720 {
		t.Fatalf("missing duration should mark ProbeDegraded without fabricating duration: %+v", degraded)
	}

	missingResolution := []byte(`{"format":{"duration":"10.0"},"streams":[{"codec_type":"video","codec_name":"hevc"}]}`)
	noRes, err := ParseFFprobeJSON(missingResolution)
	if err != nil {
		t.Fatalf("ParseFFprobeJSON(missing resolution) returned error: %v", err)
	}
	if !noRes.ProbeDegraded || noRes.DurationMs != 10000 {
		t.Fatalf("missing resolution should mark ProbeDegraded: %+v", noRes)
	}

	invalid, err := ParseFFprobeJSON([]byte("{not json"))
	if err == nil || !invalid.ProbeDegraded {
		t.Fatalf("invalid JSON should return error and ProbeDegraded=true: meta=%+v err=%v", invalid, err)
	}

	stderrMeta := parseProbeMetadata("  Stream #0:0: Video: h264, yuv420p, 1280x720, 25 fps")
	if !stderrMeta.ProbeDegraded || stderrMeta.DurationMs != 0 || stderrMeta.Width != 1280 {
		t.Fatalf("stderr metadata without duration should be degraded: %+v", stderrMeta)
	}
}

func TestProbeProductionMedia_FallbackMarksDegradedWithoutFakeDuration(t *testing.T) {
	runner := &ffmpegRunner{runFn: func(_ context.Context, _ ...string) ([]byte, error) {
		return []byte("  Stream #0:0: Video: h264, yuv420p, 1280x720, 24 fps\n"), nil
	}}
	meta, err := probeProductionMedia(context.Background(), VODPipelineConfig{
		FFprobeBin: "ffprobe-not-installed-req83",
	}, runner, "input.mp4")
	if err != nil {
		t.Fatalf("probeProductionMedia fallback failed: %v", err)
	}
	if !meta.ProbeDegraded {
		t.Fatalf("fallback without duration must set ProbeDegraded: %+v", meta)
	}
	if meta.DurationMs != 0 || meta.Width != 1280 || meta.Height != 720 {
		t.Fatalf("fallback must not fabricate duration: %+v", meta)
	}

	runnerNoVideo := &ffmpegRunner{runFn: func(_ context.Context, _ ...string) ([]byte, error) {
		return []byte("input #0: audio only\n"), nil
	}}
	if _, err := probeProductionMedia(context.Background(), VODPipelineConfig{
		FFprobeBin: "ffprobe-not-installed-req83",
	}, runnerNoVideo, "input.mp4"); err == nil {
		t.Fatalf("expected error when neither ffprobe nor stderr has resolution")
	}
}

func TestBuildProductionPackagerArgs_CBCSAndDerivedKeys(t *testing.T) {
	args, dashPath, hlsPath, err := BuildProductionPackagerArgs(
		[]string{"720p.mp4", "480p.mp4"}, t.TempDir(), true, "vid_drm_req83", "", "",
	)
	if err != nil {
		t.Fatalf("BuildProductionPackagerArgs failed: %v", err)
	}
	if !strings.HasSuffix(dashPath, "manifest.mpd") || !strings.HasSuffix(hlsPath, "master.m3u8") {
		t.Fatalf("unexpected manifest paths: dash=%q hls=%q", dashPath, hlsPath)
	}
	keyID := sha256.Sum256([]byte("drm-key-id:vid_drm_req83"))
	contentKey := sha256.Sum256([]byte("drm-content-key:vid_drm_req83"))
	keyIDHex := hex.EncodeToString(keyID[:16])
	contentKeyHex := hex.EncodeToString(contentKey[:16])
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"--enable_raw_key_encryption",
		"--protection_scheme cbcs",
		"--clear_lead 0",
		"--hls_key_uri skd://" + keyIDHex,
		"--keys label=:key_id=" + keyIDHex + ":key=" + contentKeyHex,
		"--protection_systems Widevine,FairPlay",
		"--mpd_output " + dashPath,
		"--hls_master_playlist_output " + hlsPath,
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("DRM packager args missing %q: %s", needle, joined)
		}
	}
	if _, _, _, err := BuildProductionPackagerArgs([]string{"a.mp4"}, t.TempDir(), true, "vid", "abcd", "00112233445566778899aabbccddeeff"); err == nil {
		t.Fatalf("expected invalid DRM key validation error")
	}

	nonDRMArgs, _, _, err := BuildProductionPackagerArgs([]string{"a.mp4"}, t.TempDir(), false, "vid", "", "")
	if err != nil {
		t.Fatalf("non-DRM BuildProductionPackagerArgs failed: %v", err)
	}
	if joinedNonDRM := strings.Join(nonDRMArgs, " "); strings.Contains(joinedNonDRM, "--enable_raw_key_encryption") {
		t.Fatalf("non-DRM args must not enable encryption: %s", joinedNonDRM)
	}
}

type pipelineTestS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	server  *httptest.Server
}

func newPipelineTestS3(t *testing.T, rawKey string, rawBytes []byte) *pipelineTestS3 {
	t.Helper()
	h := &pipelineTestS3{objects: map[string][]byte{"/raw-upload/" + rawKey: rawBytes}}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			h.mu.Lock()
			if !strings.Contains(r.URL.RawQuery, "tagging=") {
				h.objects[r.URL.Path] = body
			}
			h.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(h.server.Close)
	return h
}

func (h *pipelineTestS3) object(key string) ([]byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, ok := h.objects[key]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), data...), true
}

func (h *pipelineTestS3) keys() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.objects))
	for k := range h.objects {
		keys = append(keys, k)
	}
	return keys
}

func runPipelineHarness(t *testing.T, videoID string, enableDRM bool, packagerLookup func(string) (string, error), packagerRun func(context.Context, string, ...string) ([]byte, error)) (*VodTranscodeActivity, *pipelineTestS3, *[]string, *[]string) {
	t.Helper()
	rawKey := "raw/guest/" + videoID + ".mp4"
	s3 := newPipelineTestS3(t, rawKey, []byte("raw-source-bytes"))
	cfg := VODPipelineConfig{
		Endpoint:             s3.server.URL,
		AccessKey:            "minioadmin",
		SecretKey:            "minioadmin",
		Region:               "us-east-1",
		RawBucket:            "raw-upload",
		VodBucket:            "vod-media",
		WorkDir:              t.TempDir(),
		FFmpegBin:            "ffmpeg",
		FFprobeBin:           "ffprobe-not-installed-req83",
		PackagerBin:          "fake-packager",
		FFmpegPreset:         "superfast",
		UseDocker:            false,
		VODGRPCAddr:          "127.0.0.1:1",
		MinFreeScratchBytes:  1,
		MaxScratchUsageRatio: 0.99,
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	act.guard = enoughScratchGuard(cfg)
	act.packagerLookPath = packagerLookup
	act.packagerRunFn = packagerRun
	var ffmpegInDirCalls []string
	var packagerCalls []string
	mux := &sync.Mutex{}
	runner := &ffmpegRunner{cfg: cfg}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) > 0 {
			last := args[len(args)-1]
			if strings.HasSuffix(last, ".jpg") {
				if err := os.MkdirAll(filepath.Dir(last), 0o755); err == nil {
					_ = os.WriteFile(last, []byte("jpg"), 0o644)
				}
				return []byte("ok"), nil
			}
		}
		return []byte("Duration: 00:00:05.00, start: 0.000000, bitrate: 2000 kb/s\n  Stream #0:0: Video: h264 (High), yuv420p, 1280x720, 24 fps\n"), nil
	}
	runner.runInDirFn = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		mux.Lock()
		ffmpegInDirCalls = append(ffmpegInDirCalls, strings.Join(args, " "))
		mux.Unlock()
		if len(args) == 0 {
			return nil, errors.New("empty ffmpeg args")
		}
		last := args[len(args)-1]
		if strings.HasSuffix(last, ".mp4") {
			if err := os.MkdirAll(filepath.Dir(last), 0o755); err != nil {
				return nil, err
			}
			return []byte("ok"), os.WriteFile(last, []byte("mp4"), 0o644)
		}
		if strings.HasSuffix(last, "/index.m3u8") {
			qualityDir := strings.TrimSuffix(last, "/index.m3u8")
			if err := os.MkdirAll(qualityDir, 0o755); err != nil {
				return nil, err
			}
			_ = os.WriteFile(filepath.Join(qualityDir, "index.m3u8"), []byte("#EXTM3U\n#EXTINF:5.000,\nseg_000.m4s\n"), 0o644)
			_ = os.WriteFile(filepath.Join(qualityDir, "init.mp4"), []byte("init"), 0o644)
			_ = os.WriteFile(filepath.Join(qualityDir, "seg_000.m4s"), []byte("seg"), 0o644)
			return []byte("ok"), nil
		}
		return []byte("ok"), nil
	}
	act.runner = runner
	return act, s3, &ffmpegInDirCalls, &packagerCalls
}

func TestRunPipeline_DRMMissingPackagerFailsClosed(t *testing.T) {
	act, _, _, _ := runPipelineHarness(t, "vid_drm_missing_packager", true,
		func(string) (string, error) { return "", errors.New("not found") },
		func(context.Context, string, ...string) ([]byte, error) {
			return nil, errors.New("must not run packager")
		},
	)
	_, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_drm_missing_packager",
		RawObjectKey: "raw/guest/vid_drm_missing_packager.mp4",
		EnableDRM:    true,
	})
	if err == nil {
		t.Fatalf("expected fail-closed error when DRM requested without packager")
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "packager") || !strings.Contains(msg, "drm") || !strings.Contains(msg, "refusing") {
		t.Fatalf("DRM fail-closed error is not explicit: %v", err)
	}
}

func TestRunPipeline_NonDRMShakaProducesRealDualManifest(t *testing.T) {
	var capturedMu sync.Mutex
	var capturedArgs []string
	act, s3, ffmpegCalls, _ := runPipelineHarness(t, "vid_shaka_non_drm", false,
		func(string) (string, error) { return "fake-packager", nil },
		func(_ context.Context, _ string, args ...string) ([]byte, error) {
			capturedMu.Lock()
			capturedArgs = append([]string(nil), args...)
			capturedMu.Unlock()
			var dashPath, hlsPath string
			for i := 0; i < len(args)-1; i++ {
				switch args[i] {
				case "--mpd_output":
					dashPath = args[i+1]
				case "--hls_master_playlist_output":
					hlsPath = args[i+1]
				}
			}
			if dashPath == "" || hlsPath == "" {
				return nil, errors.New("missing manifest output args")
			}
			cmafDir := filepath.Dir(dashPath)
			if err := os.MkdirAll(cmafDir, 0o755); err != nil {
				return nil, err
			}
			for name, content := range map[string]string{
				filepath.Base(dashPath): "<MPD/>",
				filepath.Base(hlsPath):  "#EXTM3U\n",
				"v0_init.mp4":           "init",
				"v0_00001.m4s":          "segment",
				"v0.m3u8":               "#EXTM3U\n",
				"a0_init.mp4":           "ainit",
				"a0_00001.m4s":          "asegment",
			} {
				if err := os.WriteFile(filepath.Join(cmafDir, name), []byte(content), 0o644); err != nil {
					return nil, err
				}
			}
			return []byte("ok"), nil
		},
	)
	result, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_shaka_non_drm",
		RawObjectKey: "raw/guest/vid_shaka_non_drm.mp4",
	})
	if err != nil {
		t.Fatalf("non-DRM Shaka pipeline failed: %v", err)
	}
	if !result.ShakaPackaged {
		t.Fatalf("expected Shaka packaging path")
	}
	if result.DashManifestPath != "/vod-media/vid_shaka_non_drm/cmaf/manifest.mpd" {
		t.Fatalf("DashManifestPath = %q", result.DashManifestPath)
	}
	if result.HlsManifestPath != "/vod-media/vid_shaka_non_drm/cmaf/master.m3u8" {
		t.Fatalf("HlsManifestPath = %q", result.HlsManifestPath)
	}
	if result.WatermarkSeed == "" {
		t.Fatalf("expected watermark seed on result")
	}
	for _, key := range []string{
		"/vod-media/vid_shaka_non_drm/cmaf/manifest.mpd",
		"/vod-media/vid_shaka_non_drm/cmaf/master.m3u8",
		"/vod-media/vid_shaka_non_drm/cmaf/v0_00001.m4s",
		"/vod-media/vid_shaka_non_drm/cover.jpg",
		"/vod-media/vid_shaka_non_drm/sprite.jpg",
	} {
		if data, ok := s3.object(key); !ok || len(data) == 0 {
			t.Fatalf("missing uploaded Shaka output %s; keys=%v", key, s3.keys())
		}
	}
	for _, key := range s3.keys() {
		if strings.Contains(key, "shaka-input") {
			t.Fatalf("intermediate Shaka input should not be uploaded: %s", key)
		}
	}
	capturedMu.Lock()
	joinedPackager := strings.Join(capturedArgs, " ")
	capturedMu.Unlock()
	if !strings.Contains(joinedPackager, "--mpd_output") || !strings.Contains(joinedPackager, "--hls_master_playlist_output") {
		t.Fatalf("packager args missing dual manifest flags: %s", joinedPackager)
	}
	if strings.Contains(joinedPackager, "--enable_raw_key_encryption") {
		t.Fatalf("non-DRM packager args must not encrypt: %s", joinedPackager)
	}
	tag := biz.EncodeForensicTag(result.WatermarkSeed, biz.DefaultForensicBatchID)
	if len(*ffmpegCalls) != 2 {
		t.Fatalf("expected 2 intermediate MP4 encodes, got %d: %v", len(*ffmpegCalls), *ffmpegCalls)
	}
	for _, call := range *ffmpegCalls {
		for _, needle := range []string{"drawtext=", "text='" + tag + "'", "-metadata comment=wm:" + tag, "-flags +cgop", "-x264-params open-gop=0"} {
			if !strings.Contains(call, needle) {
				t.Fatalf("intermediate encode missing %q: %s", needle, call)
			}
		}
	}
	profiles := buildResultProfiles("/vod-media/vid_shaka_non_drm", result)
	if len(profiles) != 2 || profiles[0].GetPlaylistPath() != "/vod-media/vid_shaka_non_drm/cmaf/v0.m3u8" ||
		profiles[1].GetPlaylistPath() != "/vod-media/vid_shaka_non_drm/cmaf/v1.m3u8" {
		t.Fatalf("unexpected Shaka profile paths: %+v", profiles)
	}
}

func TestRunPipeline_DRMShakaUsesCBCS(t *testing.T) {
	var capturedMu sync.Mutex
	var capturedArgs []string
	act, _, _, _ := runPipelineHarness(t, "vid_drm_shaka", true,
		func(string) (string, error) { return "fake-packager", nil },
		func(_ context.Context, _ string, args ...string) ([]byte, error) {
			capturedMu.Lock()
			capturedArgs = append([]string(nil), args...)
			capturedMu.Unlock()
			var dashPath, hlsPath string
			for i := 0; i < len(args)-1; i++ {
				switch args[i] {
				case "--mpd_output":
					dashPath = args[i+1]
				case "--hls_master_playlist_output":
					hlsPath = args[i+1]
				}
			}
			cmafDir := filepath.Dir(dashPath)
			if err := os.MkdirAll(cmafDir, 0o755); err != nil {
				return nil, err
			}
			for name, content := range map[string]string{
				filepath.Base(dashPath): "<MPD/>",
				filepath.Base(hlsPath):  "#EXTM3U\n",
				"v0_init.mp4":           "init",
				"v0_00001.m4s":          "segment",
			} {
				if err := os.WriteFile(filepath.Join(cmafDir, name), []byte(content), 0o644); err != nil {
					return nil, err
				}
			}
			return []byte("ok"), nil
		},
	)
	result, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_drm_shaka",
		RawObjectKey: "raw/guest/vid_drm_shaka.mp4",
		EnableDRM:    true,
	})
	if err != nil {
		t.Fatalf("DRM Shaka pipeline failed: %v", err)
	}
	if result.DashManifestPath != "/vod-media/vid_drm_shaka/cmaf/manifest.mpd" {
		t.Fatalf("DRM DashManifestPath = %q", result.DashManifestPath)
	}
	capturedMu.Lock()
	joined := strings.Join(capturedArgs, " ")
	capturedMu.Unlock()
	keyID := sha256.Sum256([]byte("drm-key-id:vid_drm_shaka"))
	contentKey := sha256.Sum256([]byte("drm-content-key:vid_drm_shaka"))
	keyIDHex := hex.EncodeToString(keyID[:16])
	contentKeyHex := hex.EncodeToString(contentKey[:16])
	for _, needle := range []string{
		"--enable_raw_key_encryption",
		"--protection_scheme cbcs",
		"--keys label=:key_id=" + keyIDHex + ":key=" + contentKeyHex,
		"--protection_systems Widevine,FairPlay",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("DRM pipeline packager args missing %q: %s", needle, joined)
		}
	}
}

func TestRunPipeline_DRMShakaClearKeyInjectsHLSTags(t *testing.T) {
	var capturedMu sync.Mutex
	var capturedArgs []string
	act, s3, _, _ := runPipelineHarness(t, "vid_drm_clearkey", true,
		func(string) (string, error) { return "fake-packager", nil },
		func(_ context.Context, _ string, args ...string) ([]byte, error) {
			capturedMu.Lock()
			capturedArgs = append([]string(nil), args...)
			capturedMu.Unlock()
			var dashPath, hlsPath string
			for i := 0; i < len(args)-1; i++ {
				switch args[i] {
				case "--mpd_output":
					dashPath = args[i+1]
				case "--hls_master_playlist_output":
					hlsPath = args[i+1]
				}
			}
			cmafDir := filepath.Dir(dashPath)
			if err := os.MkdirAll(cmafDir, 0o755); err != nil {
				return nil, err
			}
			keyIDHex, _ := DeriveProductionDRMKeys("vid_drm_clearkey")
			for name, content := range map[string]string{
				filepath.Base(dashPath): "<MPD/>",
				filepath.Base(hlsPath):  "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2500000\nv0.m3u8\n",
				"v0_init.mp4":           "init",
				"v0_00001.m4s":          "segment",
				"v0.m3u8": "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://" +
					keyIDHex + "\",KEYID=0x" + keyIDHex + ",IV=0x01\n#EXTINF:6.000,\nv0_00001.m4s\n",
				"a0.m3u8": "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://" +
					keyIDHex + "\",KEYID=0x" + keyIDHex + ",IV=0x02\n#EXTINF:6.000,\na0_00001.m4s\n",
			} {
				if err := os.WriteFile(filepath.Join(cmafDir, name), []byte(content), 0o644); err != nil {
					return nil, err
				}
			}
			return []byte("ok"), nil
		},
	)
	act.cfg.EnableClearKey = true
	result, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_drm_clearkey",
		RawObjectKey: "raw/guest/vid_drm_clearkey.mp4",
		EnableDRM:    true,
	})
	if err != nil {
		t.Fatalf("ClearKey DRM pipeline failed: %v", err)
	}
	if !result.ShakaPackaged {
		t.Fatalf("expected Shaka packaging path")
	}

	capturedMu.Lock()
	joinedArgs := strings.Join(capturedArgs, " ")
	capturedMu.Unlock()
	if !strings.Contains(joinedArgs, "--protection_systems Widevine,FairPlay,Common") {
		t.Fatalf("ClearKey pipeline args missing Common protection system: %s", joinedArgs)
	}

	keyIDHex, _ := DeriveProductionDRMKeys("vid_drm_clearkey")
	wantTag := "#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"clearkey://" + keyIDHex +
		"\",KEYID=0x" + keyIDHex + ",KEYFORMAT=\"org.w3.clearkey\",KEYFORMATVERSIONS=\"1\""
	for _, key := range []string{
		"/vod-media/vid_drm_clearkey/cmaf/v0.m3u8",
		"/vod-media/vid_drm_clearkey/cmaf/a0.m3u8",
	} {
		data, ok := s3.object(key)
		if !ok {
			t.Fatalf("missing uploaded playlist %s; keys=%v", key, s3.keys())
		}
		if strings.Count(string(data), wantTag) != 1 {
			t.Fatalf("uploaded playlist %s missing single ClearKey tag: %q", key, string(data))
		}
	}
	master, ok := s3.object("/vod-media/vid_drm_clearkey/cmaf/master.m3u8")
	if !ok {
		t.Fatalf("missing uploaded master.m3u8")
	}
	if strings.Contains(string(master), "org.w3.clearkey") {
		t.Fatalf("master.m3u8 must not receive ClearKey key tags: %q", string(master))
	}
}

func TestRunPipeline_DRMPackagerFailureFailsClosed(t *testing.T) {
	act, _, _, _ := runPipelineHarness(t, "vid_drm_packager_fail", true,
		func(string) (string, error) { return "fake-packager", nil },
		func(context.Context, string, ...string) ([]byte, error) {
			return []byte("simulated packager failure"), errors.New("exit status 1")
		},
	)
	_, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_drm_packager_fail",
		RawObjectKey: "raw/guest/vid_drm_packager_fail.mp4",
		EnableDRM:    true,
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "fail-closed") {
		t.Fatalf("expected fail-closed packaging error, got %v", err)
	}
}

func TestRunPipeline_RealFFmpegShakaDualManifest(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "ffprobe", "packager"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	tmp := t.TempDir()
	src := filepath.Join(tmp, "source.mp4")
	gen := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=640x480:rate=24",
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
	s3 := newPipelineTestS3(t, "raw/guest/source_shaka.mp4", sourceBytes)
	cfg := VODPipelineConfig{
		Endpoint:             s3.server.URL,
		AccessKey:            "minioadmin",
		SecretKey:            "minioadmin",
		Region:               "us-east-1",
		RawBucket:            "raw-upload",
		VodBucket:            "vod-media",
		WorkDir:              t.TempDir(),
		FFmpegBin:            "ffmpeg",
		FFprobeBin:           "ffprobe",
		PackagerBin:          "packager",
		FFmpegPreset:         "superfast",
		UseDocker:            false,
		VODGRPCAddr:          "127.0.0.1:1",
		MinFreeScratchBytes:  1,
		MaxScratchUsageRatio: 0.99,
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	act.guard = enoughScratchGuard(cfg)
	result, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_real_shaka",
		RawObjectKey: "raw/guest/source_shaka.mp4",
	})
	if err != nil {
		t.Fatalf("real Shaka pipeline failed: %v", err)
	}
	if !result.ShakaPackaged {
		t.Fatalf("expected real Shaka packaging result: %+v", result)
	}
	if result.DashManifestPath != "/vod-media/vid_real_shaka/cmaf/manifest.mpd" ||
		result.HlsManifestPath != "/vod-media/vid_real_shaka/cmaf/master.m3u8" {
		t.Fatalf("unexpected real Shaka manifest paths: dash=%q hls=%q", result.DashManifestPath, result.HlsManifestPath)
	}
	mpd, ok := s3.object("/vod-media/vid_real_shaka/cmaf/manifest.mpd")
	if !ok || !strings.Contains(string(mpd), "<MPD") {
		t.Fatalf("real manifest.mpd missing or invalid: ok=%v content=%q", ok, string(mpd))
	}
	master, ok := s3.object("/vod-media/vid_real_shaka/cmaf/master.m3u8")
	if !ok || !strings.Contains(string(master), "#EXTM3U") || !strings.Contains(string(master), "#EXT-X-STREAM-INF") {
		t.Fatalf("real master.m3u8 missing or invalid: ok=%v content=%q", ok, string(master))
	}
	segments := 0
	for _, key := range s3.keys() {
		if strings.HasPrefix(key, "/vod-media/vid_real_shaka/cmaf/") && strings.HasSuffix(key, ".m4s") {
			segments++
		}
	}
	if segments == 0 {
		t.Fatalf("real Shaka output produced no CMAF .m4s segments: %v", s3.keys())
	}
	if result.ProbeDegraded || result.DurationMs < 1500 || result.Width != 640 || result.Height != 480 {
		t.Fatalf("real ffprobe JSON metadata mismatch: %+v", result)
	}
	if result.WatermarkSeed == "" {
		t.Fatalf("expected deterministic watermark seed")
	}
}
