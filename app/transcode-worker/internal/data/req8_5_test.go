package data

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBuildEncodingArgs_NVENCOptsAndSoftwareThreads(t *testing.T) {
	meta := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
	h264Rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	hevcRung := abrRung{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265"}

	nvencOpts := encodeRuntimeOpts{Preset: "superfast", UseNVENC: true, Threads: 4}
	h264NVENC := strings.Join(buildRungCMAFArgsWithOpts("input.mp4", h264Rung, meta, nvencOpts, "seed"), " ")
	for _, needle := range []string{
		"-c:v h264_nvenc", "-preset p4", "-rc vbr", "-no-scenecut 1", "-forced-idr 1",
		"-b:v 2500k", "-maxrate 2875k", "-bufsize 5000k",
		"-g 48", "-keyint_min 48", "-force_key_frames expr:gte(t,n_forced*6)",
		"-pix_fmt yuv420p", "-color_primaries bt709", "-color_trc bt709", "-colorspace bt709",
		"-avoid_negative_ts make_zero", "-c:a aac", "-b:a 128k", "-ar 48000", "-ac 2",
		"drawtext=",
	} {
		if !strings.Contains(h264NVENC, needle) {
			t.Fatalf("NVENC H.264 args missing %q: %s", needle, h264NVENC)
		}
	}
	for _, forbidden := range []string{"libx264", "-x264-params", "-threads", "h264_nvenc -preset superfast"} {
		if strings.Contains(h264NVENC, forbidden) {
			t.Fatalf("NVENC H.264 args must not contain %q: %s", forbidden, h264NVENC)
		}
	}

	hevcNVENC := strings.Join(buildRungCMAFArgsWithOpts("input.mp4", hevcRung, meta, nvencOpts, ""), " ")
	for _, needle := range []string{
		"-c:v hevc_nvenc", "-preset p4", "-rc vbr", "-no-scenecut 1", "-forced-idr 1",
		"-tag:v hvc1", "-b:v 3500k", "-force_key_frames expr:gte(t,n_forced*6)",
		"-pix_fmt yuv420p", "-color_primaries bt709", "-avoid_negative_ts make_zero",
	} {
		if !strings.Contains(hevcNVENC, needle) {
			t.Fatalf("NVENC HEVC args missing %q: %s", needle, hevcNVENC)
		}
	}
	for _, forbidden := range []string{"libx265", "-x265-params", "-threads", "-x264-params"} {
		if strings.Contains(hevcNVENC, forbidden) {
			t.Fatalf("NVENC HEVC args must not contain %q: %s", forbidden, hevcNVENC)
		}
	}

	motRungs := []abrRung{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	motNVENC := strings.Join(buildMOTCMAFArgsWithOpts("input.mp4", motRungs, nvencOpts, ""), " ")
	if got := strings.Count(motNVENC, "-c:v h264_nvenc"); got != 2 {
		t.Fatalf("MOT NVENC args should use h264_nvenc on both outputs, got %d: %s", got, motNVENC)
	}
	if got := strings.Count(motNVENC, "-forced-idr 1"); got != 2 {
		t.Fatalf("MOT NVENC args should set forced-idr on both outputs, got %d: %s", got, motNVENC)
	}
	if strings.Contains(motNVENC, "-x264-params") || strings.Contains(motNVENC, "-threads") {
		t.Fatalf("MOT NVENC args must not include libx264 params or -threads: %s", motNVENC)
	}

	mp4NVENC := strings.Join(buildRungMP4ArgsWithOpts("input.mp4", "out.mp4", h264Rung, nvencOpts, ""), " ")
	for _, needle := range []string{"-c:v h264_nvenc", "-preset p4", "-forced-idr 1", "out.mp4"} {
		if !strings.Contains(mp4NVENC, needle) {
			t.Fatalf("intermediate MP4 NVENC args missing %q: %s", needle, mp4NVENC)
		}
	}
	if strings.Contains(mp4NVENC, "-x264-params") || strings.Contains(mp4NVENC, "libx264") {
		t.Fatalf("intermediate MP4 NVENC args must not include libx264 options: %s", mp4NVENC)
	}

	swOpts := encodeRuntimeOpts{Preset: "faster", UseNVENC: false, Threads: 3}
	h264SW := strings.Join(buildRungCMAFArgsWithOpts("input.mp4", h264Rung, meta, swOpts, ""), " ")
	for _, needle := range []string{
		"-c:v libx264", "-preset faster", "-flags +cgop", "-x264-params open-gop=0",
		"-threads 3", "-g 48", "-keyint_min 48", "-sc_threshold 0",
		"-force_key_frames expr:gte(t,n_forced*6)",
	} {
		if !strings.Contains(h264SW, needle) {
			t.Fatalf("software H.264 args missing %q: %s", needle, h264SW)
		}
	}
	if strings.Contains(h264SW, "nvenc") {
		t.Fatalf("software H.264 args must not use NVENC: %s", h264SW)
	}

	hevcSW := strings.Join(buildRungCMAFArgsWithOpts("input.mp4", hevcRung, meta, swOpts, ""), " ")
	for _, needle := range []string{
		"-c:v libx265", "-preset faster", "-tag:v hvc1", "-flags +cgop",
		"-x265-params open-gop=0", "-threads 3",
	} {
		if !strings.Contains(hevcSW, needle) {
			t.Fatalf("software HEVC args missing %q: %s", needle, hevcSW)
		}
	}

	motSW := strings.Join(buildMOTCMAFArgsWithOpts("input.mp4", motRungs, swOpts, ""), " ")
	if got := strings.Count(motSW, "-threads 3"); got != 2 {
		t.Fatalf("MOT software args should limit threads on both outputs, got %d: %s", got, motSW)
	}

	// Legacy wrapper calls without opts stay software-only without -threads.
	legacy := strings.Join(buildRungCMAFArgs("input.mp4", h264Rung, meta, "superfast"), " ")
	if strings.Contains(legacy, "-threads") || strings.Contains(legacy, "nvenc") {
		t.Fatalf("legacy wrapper must stay software-only without thread flag: %s", legacy)
	}
}

func TestLoadVODPipelineConfigFromEnv_ThreadsAndUploadConcurrency(t *testing.T) {
	t.Setenv("VOD_FFMPEG_MODE", "host")
	t.Setenv("VOD_FFMPEG_THREADS", "")
	t.Setenv("VOD_UPLOAD_CONCURRENCY", "")

	cfg := LoadVODPipelineConfigFromEnv()
	if cfg.FFmpegThreads != autoFFmpegThreads() {
		t.Fatalf("FFmpegThreads = %d, want auto %d", cfg.FFmpegThreads, autoFFmpegThreads())
	}
	if cfg.FFmpegThreads < 2 || cfg.FFmpegThreads > 4 {
		t.Fatalf("auto FFmpegThreads out of [2,4]: %d", cfg.FFmpegThreads)
	}
	if cfg.UploadConcurrency != defaultUploadConcurrency {
		t.Fatalf("UploadConcurrency = %d, want %d", cfg.UploadConcurrency, defaultUploadConcurrency)
	}

	t.Setenv("VOD_FFMPEG_THREADS", "3")
	t.Setenv("VOD_UPLOAD_CONCURRENCY", "5")
	cfg = LoadVODPipelineConfigFromEnv()
	if cfg.FFmpegThreads != 3 {
		t.Fatalf("explicit FFmpegThreads = %d, want 3", cfg.FFmpegThreads)
	}
	if cfg.UploadConcurrency != 5 {
		t.Fatalf("explicit UploadConcurrency = %d, want 5", cfg.UploadConcurrency)
	}

	t.Setenv("VOD_FFMPEG_THREADS", "-2")
	t.Setenv("VOD_UPLOAD_CONCURRENCY", "0")
	cfg = LoadVODPipelineConfigFromEnv()
	if cfg.FFmpegThreads != autoFFmpegThreads() {
		t.Fatalf("invalid FFmpegThreads should fall back to auto, got %d", cfg.FFmpegThreads)
	}
	if cfg.UploadConcurrency != defaultUploadConcurrency {
		t.Fatalf("invalid UploadConcurrency should fall back to default, got %d", cfg.UploadConcurrency)
	}
}

func TestEncodeABRRung_NVENCFailureFallsBackToCPUWithThreads(t *testing.T) {
	meta := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
	rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	cmafDir := t.TempDir()
	var (
		mu    sync.Mutex
		calls []string
	)
	runner := &ffmpegRunner{cfg: VODPipelineConfig{FFmpegBin: "ffmpeg", FFmpegPreset: "superfast", FFmpegThreads: 4}}
	runner.runInDirFn = func(_ context.Context, workDir string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		mu.Lock()
		calls = append(calls, joined)
		mu.Unlock()
		if strings.Contains(joined, "h264_nvenc") {
			rungDir := filepath.Join(workDir, "720p")
			_ = os.MkdirAll(rungDir, 0o755)
			_ = os.WriteFile(filepath.Join(rungDir, "partial.m4s"), []byte("partial"), 0o644)
			return []byte("No NVENC capable devices found"), errors.New("exit status 1")
		}
		return []byte("ok"), nil
	}
	opts := encodeRuntimeOpts{Preset: "superfast", UseNVENC: true, Threads: 4}
	if err := encodeABRRungWithOpts(context.Background(), runner, cmafDir, "input.mp4", meta, &rung, opts, "seed"); err != nil {
		t.Fatalf("NVENC failure should fall back to CPU: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected NVENC attempt + CPU fallback, got %d: %v", len(calls), calls)
	}
	if !strings.Contains(calls[0], "h264_nvenc") {
		t.Fatalf("first call must attempt NVENC: %s", calls[0])
	}
	if !strings.Contains(calls[1], "-c:v libx264") || !strings.Contains(calls[1], "-threads 4") ||
		strings.Contains(calls[1], "nvenc") {
		t.Fatalf("fallback call must use CPU libx264 with -threads 4: %s", calls[1])
	}
	if _, err := os.Stat(filepath.Join(cmafDir, "720p", "partial.m4s")); !os.IsNotExist(err) {
		t.Fatalf("partial NVENC output should have been cleaned before fallback, stat err=%v", err)
	}
}

func TestEncodeABRRung_NVENCAndCPUFallbackBothFail(t *testing.T) {
	meta := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
	rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	runner := &ffmpegRunner{runInDirFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "h264_nvenc") {
			return []byte("NVENC unavailable"), errors.New("exit status 1")
		}
		return []byte("CPU encoder also failed"), errors.New("exit status 2")
	}}
	err := encodeABRRungWithOpts(context.Background(), runner, t.TempDir(), "input.mp4", meta, &rung,
		encodeRuntimeOpts{Preset: "superfast", UseNVENC: true, Threads: 2}, "seed")
	if err == nil {
		t.Fatalf("expected error when both NVENC and CPU fallback fail")
	}
	if !strings.Contains(err.Error(), "NVENC") || !strings.Contains(err.Error(), "CPU software fallback") {
		t.Fatalf("unexpected combined failure error: %v", err)
	}
}

func TestEncodeMOTRungs_NVENCFailureFallsBackToCPUSoftware(t *testing.T) {
	cmafDir := t.TempDir()
	rungs := []abrRung{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	meta := probeMetadata{Width: 1280, Height: 720, Codec: "h264"}
	var (
		mu    sync.Mutex
		calls []string
	)
	runner := &ffmpegRunner{cfg: VODPipelineConfig{FFmpegBin: "ffmpeg", FFmpegPreset: "superfast"}}
	runner.runInDirFn = func(_ context.Context, workDir string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		mu.Lock()
		calls = append(calls, joined)
		mu.Unlock()
		if strings.Contains(joined, "-filter_complex") && strings.Contains(joined, "h264_nvenc") {
			for _, quality := range []string{"720p", "480p"} {
				dir := filepath.Join(workDir, quality)
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "partial.m4s"), []byte("partial"), 0o644)
			}
			return []byte("OpenEncodeSessionEx failed"), errors.New("exit status 1")
		}
		return []byte("ok"), nil
	}
	opts := encodeRuntimeOpts{Preset: "superfast", UseNVENC: true, Threads: 2}
	if err := encodeMOTRungsWithOpts(context.Background(), runner, cmafDir, "input.mp4", meta, rungs, opts, "seed"); err != nil {
		t.Fatalf("NVENC MOT failure should fall back to CPU MOT: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected NVENC MOT attempt + CPU MOT fallback, got %d: %v", len(calls), calls)
	}
	if !strings.Contains(calls[0], "h264_nvenc") {
		t.Fatalf("first call must attempt NVENC MOT: %s", calls[0])
	}
	if !strings.Contains(calls[1], "-c:v libx264") || !strings.Contains(calls[1], "-threads 2") ||
		strings.Contains(calls[1], "nvenc") {
		t.Fatalf("second call must use CPU MOT with -threads 2: %s", calls[1])
	}
	for _, quality := range []string{"720p", "480p"} {
		if _, err := os.Stat(filepath.Join(cmafDir, quality, "partial.m4s")); !os.IsNotExist(err) {
			t.Fatalf("partial MOT output in %s should have been cleaned, stat err=%v", quality, err)
		}
	}
}

func TestEncodeShakaIntermediateMP4_NVENCFailureFallsBackToCPU(t *testing.T) {
	encodeDir := t.TempDir()
	outPath := filepath.Join(encodeDir, "720p.mp4")
	rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	var (
		mu    sync.Mutex
		calls []string
	)
	runner := &ffmpegRunner{cfg: VODPipelineConfig{FFmpegBin: "ffmpeg"}}
	runner.runInDirFn = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		mu.Lock()
		calls = append(calls, joined)
		mu.Unlock()
		if strings.Contains(joined, "h264_nvenc") {
			_ = os.WriteFile(outPath, []byte("partial-nvenc"), 0o644)
			return []byte("NVENC driver error"), errors.New("exit status 1")
		}
		return []byte("ok"), os.WriteFile(outPath, []byte("cpu-output"), 0o644)
	}
	opts := encodeRuntimeOpts{Preset: "superfast", UseNVENC: true, Threads: 3}
	if err := encodeShakaIntermediateMP4(context.Background(), runner, VODPipelineConfig{}, encodeDir, outPath, "input.mp4", rung, opts, "seed"); err != nil {
		t.Fatalf("NVENC intermediate MP4 failure should fall back to CPU: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected NVENC attempt + CPU fallback, got %d: %v", len(calls), calls)
	}
	if !strings.Contains(calls[1], "-c:v libx264") || !strings.Contains(calls[1], "-threads 3") {
		t.Fatalf("fallback call must use CPU libx264 with -threads 3: %s", calls[1])
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read fallback output: %v", err)
	}
	if string(data) != "cpu-output" {
		t.Fatalf("partial NVENC output should have been removed before fallback, got %q", string(data))
	}
}

func TestUploadFilesConcurrently_SuccessBoundedAndManifestsLast(t *testing.T) {
	items := []uploadItem{
		{RelKey: "480p/init.mp4", ObjectKey: "vid/480p/init.mp4"},
		{RelKey: "480p/seg_000.m4s", ObjectKey: "vid/480p/seg_000.m4s"},
		{RelKey: "480p/seg_001.m4s", ObjectKey: "vid/480p/seg_001.m4s"},
		{RelKey: "cover.jpg", ObjectKey: "vid/cover.jpg"},
		{RelKey: "master.m3u8", ObjectKey: "vid/master.m3u8"},
		{RelKey: "cmaf/manifest.mpd", ObjectKey: "vid/cmaf/manifest.mpd"},
		{RelKey: "cmaf/v0.m3u8", ObjectKey: "vid/cmaf/v0.m3u8"},
	}
	var (
		mu        sync.Mutex
		active    int
		maxActive int
		uploaded  []string
	)
	uploadFn := func(_ context.Context, item uploadItem) error {
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		time.Sleep(15 * time.Millisecond)
		mu.Lock()
		active--
		uploaded = append(uploaded, item.RelKey)
		mu.Unlock()
		return nil
	}
	if err := uploadFilesConcurrently(context.Background(), items, 3, uploadFn); err != nil {
		t.Fatalf("uploadFilesConcurrently failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(uploaded) != len(items) {
		t.Fatalf("uploaded %d items, want %d", len(uploaded), len(items))
	}
	if maxActive > 3 {
		t.Fatalf("upload concurrency exceeded bound 3: maxActive=%d", maxActive)
	}
	if maxActive < 2 {
		t.Fatalf("expected concurrent uploads to overlap, maxActive=%d", maxActive)
	}
	manifestStart := -1
	for i, relKey := range uploaded {
		if isManifestUploadKey(relKey) {
			manifestStart = i
			break
		}
	}
	if manifestStart < 0 {
		t.Fatalf("no manifest upload observed: %v", uploaded)
	}
	for i, relKey := range uploaded {
		isManifest := isManifestUploadKey(relKey)
		if i < manifestStart && isManifest {
			t.Fatalf("manifest %s uploaded before all data artifacts completed: %v", relKey, uploaded)
		}
		if i >= manifestStart && !isManifest {
			t.Fatalf("data artifact %s uploaded after manifests started: %v", relKey, uploaded)
		}
	}
}

func TestUploadFilesConcurrently_FailureReturnsFirstErrorAndSkipsManifests(t *testing.T) {
	items := []uploadItem{
		{RelKey: "480p/seg_000.m4s", ObjectKey: "vid/480p/seg_000.m4s"},
		{RelKey: "480p/seg_001.m4s", ObjectKey: "vid/480p/seg_001.m4s"},
		{RelKey: "master.m3u8", ObjectKey: "vid/master.m3u8"},
	}
	failErr := errors.New("simulated segment upload failure")
	var (
		mu        sync.Mutex
		attempted []string
	)
	uploadFn := func(_ context.Context, item uploadItem) error {
		mu.Lock()
		attempted = append(attempted, item.RelKey)
		mu.Unlock()
		if item.RelKey == "480p/seg_000.m4s" {
			return failErr
		}
		return nil
	}
	err := uploadFilesConcurrently(context.Background(), items, 1, uploadFn)
	if !errors.Is(err, failErr) {
		t.Fatalf("expected first failure %v, got %v", failErr, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempted) != 1 || attempted[0] != "480p/seg_000.m4s" {
		t.Fatalf("failure should cancel remaining uploads and skip manifests, attempted=%v", attempted)
	}
}

func TestUploadFilesConcurrently_FailureCancelsInFlightContext(t *testing.T) {
	items := []uploadItem{
		{RelKey: "480p/seg_000.m4s", ObjectKey: "vid/480p/seg_000.m4s"},
		{RelKey: "480p/seg_001.m4s", ObjectKey: "vid/480p/seg_001.m4s"},
	}
	failErr := errors.New("simulated segment upload failure")
	blockerStarted := make(chan struct{})
	blockerCanceled := make(chan struct{})
	uploadFn := func(ctx context.Context, item uploadItem) error {
		if item.RelKey == "480p/seg_001.m4s" {
			close(blockerStarted)
			<-ctx.Done()
			close(blockerCanceled)
			return ctx.Err()
		}
		<-blockerStarted
		return failErr
	}
	err := uploadFilesConcurrently(context.Background(), items, 2, uploadFn)
	if !errors.Is(err, failErr) {
		t.Fatalf("expected first failure %v, got %v", failErr, err)
	}
	select {
	case <-blockerCanceled:
	default:
		t.Fatalf("in-flight upload context was not canceled after failure")
	}
}
