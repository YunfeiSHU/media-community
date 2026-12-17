package biz_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/app/transcode-worker/internal/data"
)

type stubRunner struct {
	probeErr error
	delay    time.Duration
}

func (s *stubRunner) Probe(_ context.Context, _ string) (biz.ProbeInfo, error) {
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	if s.probeErr != nil {
		return biz.ProbeInfo{}, s.probeErr
	}
	return biz.ProbeInfo{DurationMs: 12000, Width: 1920, Height: 1080, VideoCodec: "h264", HasAudio: true}, nil
}

func (s *stubRunner) TranscodeProfile(_ context.Context, _, _ string, _ biz.ProfileSpec, _ string) error {
	return nil
}

func (s *stubRunner) ExtractCoverAndSprite(_ context.Context, _, _, _ string) error {
	return nil
}

func (s *stubRunner) PackageCMAF(_ context.Context, _ []string, outDir string, _ bool, _, _ string) (string, string, error) {
	return filepath.Join(outDir, "cmaf", "manifest.mpd"), filepath.Join(outDir, "cmaf", "master.m3u8"), nil
}

type stubDRMKeyProvider struct {
	keyIDHex      string
	contentKeyHex string
	err           error
	calls         int32
}

func (s *stubDRMKeyProvider) GetContentKey(_ context.Context, _ string) (string, string, error) {
	atomic.AddInt32(&s.calls, 1)
	if s.err != nil {
		return "", "", s.err
	}
	return s.keyIDHex, s.contentKeyHex, nil
}

type keyRecordingRunner struct {
	packageCalls  int
	enableDRM     bool
	keyIDHex      string
	contentKeyHex string
}

func (r *keyRecordingRunner) Probe(_ context.Context, _ string) (biz.ProbeInfo, error) {
	return biz.ProbeInfo{DurationMs: 2000, Width: 320, Height: 180, VideoCodec: "h264", HasAudio: true}, nil
}

func (r *keyRecordingRunner) TranscodeProfile(_ context.Context, _, _ string, _ biz.ProfileSpec, _ string) error {
	return nil
}

func (r *keyRecordingRunner) ExtractCoverAndSprite(_ context.Context, _, _, _ string) error {
	return nil
}

func (r *keyRecordingRunner) PackageCMAF(_ context.Context, _ []string, outDir string, enableDRM bool, keyIDHex, contentKeyHex string) (string, string, error) {
	r.packageCalls++
	r.enableDRM = enableDRM
	r.keyIDHex = keyIDHex
	r.contentKeyHex = contentKeyHex
	return filepath.Join(outDir, "cmaf", "manifest.mpd"), filepath.Join(outDir, "cmaf", "master.m3u8"), nil
}

func TestPipelineUsecase_SuccessAndFailureCallback(t *testing.T) {
	rep := &data.MemoryResultReporter{}
	uc := biz.NewPipelineUsecase(&stubRunner{}, rep)

	err := uc.Process(context.Background(), biz.TranscodeTask{
		VideoID:   "vid-1",
		InputPath: "/tmp/in.mp4",
		OutputDir: t.TempDir(),
	}, nil)
	if err != nil {
		t.Fatalf("Process failed: %v", err)
	}
	if len(rep.Results) != 1 || !rep.Results[0].GetSuccess() || len(rep.Results[0].GetProfiles()) != 3 {
		t.Fatalf("unexpected transcode callback: %+v", rep.Results)
	}

	failRep := &data.MemoryResultReporter{}
	failUC := biz.NewPipelineUsecase(&stubRunner{probeErr: errors.New("corrupted moov atom")}, failRep)
	if err := failUC.Process(context.Background(), biz.TranscodeTask{
		VideoID:   "vid-2",
		InputPath: "/tmp/bad.mp4",
		OutputDir: t.TempDir(),
	}, nil); err == nil {
		t.Fatalf("expected error on probe failure")
	}
	if len(failRep.Results) != 1 || failRep.Results[0].GetSuccess() {
		t.Fatalf("expected failure callback to media-vod")
	}
}

func TestWorkerServer_GracefulStopWaitsForInFlightTask(t *testing.T) {
	rep := &data.MemoryResultReporter{}
	uc := biz.NewPipelineUsecase(&stubRunner{delay: 120 * time.Millisecond}, rep)
	srv := biz.NewWorkerServer(uc, 8)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Start(ctx) }()

	if err := srv.Submit(biz.TranscodeTask{
		VideoID:   "vid-graceful",
		InputPath: "/tmp/in.mp4",
		OutputDir: t.TempDir(),
	}); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	time.Sleep(30 * time.Millisecond)

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := srv.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].GetVideoId() != "vid-graceful" {
		t.Fatalf("Stop did not wait for in-flight task completion: %+v", rep.Results)
	}
	if err := srv.Submit(biz.TranscodeTask{VideoID: "vid-after"}); err == nil {
		t.Fatalf("Submit after Stop must fail")
	}
}

func TestBuildArgs_CBCSAndHEVC(t *testing.T) {
	args := data.BuildTranscodeArgs("in.mp4", "out.mp4", biz.ProfileSpec{
		Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3200, Codec: commonv1.VideoCodec_VIDEO_CODEC_H265,
	}, "seed42")
	if !slices.Contains(args, "libx265") {
		t.Fatalf("expected libx265 in args: %v", args)
	}

	pArgs, dash, hls := data.BuildPackagerArgs([]string{"a.mp4"}, t.TempDir(), true, "00112233445566778899aabbccddeeff", "ffeeddccbbaa99887766554433221100")
	if !strings.HasSuffix(dash, "manifest.mpd") || !strings.HasSuffix(hls, "master.m3u8") {
		t.Fatalf("unexpected outputs: dash=%s hls=%s", dash, hls)
	}
	joined := strings.Join(pArgs, " ")
	if !strings.Contains(joined, "--protection_scheme cbcs") || !strings.Contains(joined, "Widevine,FairPlay") {
		t.Fatalf("expected CBCS Widevine+FairPlay flags, got: %s", joined)
	}
	if !strings.Contains(joined, "--clear_lead 0") || !strings.Contains(joined, "skd://00112233445566778899aabbccddeeff") {
		t.Fatalf("expected immediate encryption and FairPlay key URI, got: %s", joined)
	}
}

type nvencRecordingRunner struct {
	stubRunner
	flags []bool
}

func (r *nvencRecordingRunner) TranscodeProfile(_ context.Context, _, _ string, spec biz.ProfileSpec, _ string) error {
	r.flags = append(r.flags, spec.UseNVENC)
	return nil
}

func TestPipelineUsecase_PropagatesUseNVENC(t *testing.T) {
	h264 := []biz.ProfileSpec{{
		Quality: "360p", Width: 640, Height: 360, BitrateKbps: 800,
		Codec: commonv1.VideoCodec_VIDEO_CODEC_H264,
	}}

	t.Run("task level option enables NVENC for all profiles", func(t *testing.T) {
		runner := &nvencRecordingRunner{}
		uc := biz.NewPipelineUsecase(runner, &data.MemoryResultReporter{})
		if err := uc.Process(context.Background(), biz.TranscodeTask{
			VideoID:   "vid-nvenc-task",
			InputPath: "in.mp4",
			OutputDir: t.TempDir(),
			UseNVENC:  true,
		}, h264); err != nil {
			t.Fatalf("Process failed: %v", err)
		}
		if len(runner.flags) != 1 || !runner.flags[0] {
			t.Fatalf("expected task UseNVENC to propagate, got %v", runner.flags)
		}
	})

	t.Run("profile level option is preserved", func(t *testing.T) {
		runner := &nvencRecordingRunner{}
		uc := biz.NewPipelineUsecase(runner, &data.MemoryResultReporter{})
		specs := []biz.ProfileSpec{{
			Quality: "360p", Width: 640, Height: 360, BitrateKbps: 800,
			Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, UseNVENC: true,
		}}
		if err := uc.Process(context.Background(), biz.TranscodeTask{
			VideoID:   "vid-nvenc-profile",
			InputPath: "in.mp4",
			OutputDir: t.TempDir(),
		}, specs); err != nil {
			t.Fatalf("Process failed: %v", err)
		}
		if len(runner.flags) != 1 || !runner.flags[0] {
			t.Fatalf("expected profile UseNVENC to be preserved, got %v", runner.flags)
		}
	})
}

func TestPipelineUsecase_DRMKeyProviderResolution(t *testing.T) {
	const (
		keyIDHex      = "00112233445566778899aabbccddeeff"
		contentKeyHex = "ffeeddccbbaa99887766554433221100"
	)
	ctx := context.Background()

	t.Run("auto fetch when enable_drm without explicit keys", func(t *testing.T) {
		runner := &keyRecordingRunner{}
		provider := &stubDRMKeyProvider{keyIDHex: keyIDHex, contentKeyHex: contentKeyHex}
		rep := &data.MemoryResultReporter{}
		uc := biz.NewPipelineUsecase(runner, rep).WithKeyProvider(provider)
		err := uc.Process(ctx, biz.TranscodeTask{
			VideoID:   "vid-drm-auto",
			InputPath: "in.mp4",
			OutputDir: t.TempDir(),
			EnableDRM: true,
		}, nil)
		if err != nil {
			t.Fatalf("Process failed: %v", err)
		}
		if atomic.LoadInt32(&provider.calls) != 1 {
			t.Fatalf("expected key provider called once, got %d", provider.calls)
		}
		if runner.packageCalls != 1 || !runner.enableDRM || runner.keyIDHex != keyIDHex || runner.contentKeyHex != contentKeyHex {
			t.Fatalf("unexpected PackageCMAF args: %+v", runner)
		}
		if len(rep.Results) != 1 || !rep.Results[0].GetSuccess() || !rep.Results[0].GetDrmEnabled() {
			t.Fatalf("unexpected callback: %+v", rep.Results)
		}
	})

	t.Run("explicit keys skip key provider", func(t *testing.T) {
		runner := &keyRecordingRunner{}
		provider := &stubDRMKeyProvider{err: errors.New("must not be called")}
		uc := biz.NewPipelineUsecase(runner, &data.MemoryResultReporter{}).WithKeyProvider(provider)
		err := uc.Process(ctx, biz.TranscodeTask{
			VideoID:       "vid-drm-explicit",
			InputPath:     "in.mp4",
			OutputDir:     t.TempDir(),
			EnableDRM:     true,
			KeyIDHex:      keyIDHex,
			ContentKeyHex: contentKeyHex,
		}, nil)
		if err != nil {
			t.Fatalf("Process failed: %v", err)
		}
		if atomic.LoadInt32(&provider.calls) != 0 {
			t.Fatalf("explicit keys should skip provider, calls=%d", provider.calls)
		}
		if runner.keyIDHex != keyIDHex || runner.contentKeyHex != contentKeyHex {
			t.Fatalf("explicit keys not forwarded: %+v", runner)
		}
	})

	t.Run("missing provider reports failure callback", func(t *testing.T) {
		rep := &data.MemoryResultReporter{}
		uc := biz.NewPipelineUsecase(&keyRecordingRunner{}, rep)
		err := uc.Process(ctx, biz.TranscodeTask{
			VideoID:   "vid-drm-missing",
			InputPath: "in.mp4",
			OutputDir: t.TempDir(),
			EnableDRM: true,
		}, nil)
		if err == nil {
			t.Fatalf("expected error without key provider")
		}
		if len(rep.Results) != 1 || rep.Results[0].GetSuccess() {
			t.Fatalf("expected failure callback, got %+v", rep.Results)
		}
	})

	t.Run("non-16-byte hex key rejected", func(t *testing.T) {
		runner := &keyRecordingRunner{}
		provider := &stubDRMKeyProvider{keyIDHex: "abcd", contentKeyHex: contentKeyHex}
		rep := &data.MemoryResultReporter{}
		uc := biz.NewPipelineUsecase(runner, rep).WithKeyProvider(provider)
		err := uc.Process(ctx, biz.TranscodeTask{
			VideoID:   "vid-drm-short-key",
			InputPath: "in.mp4",
			OutputDir: t.TempDir(),
			EnableDRM: true,
		}, nil)
		if err == nil {
			t.Fatalf("expected invalid key error")
		}
		if runner.packageCalls != 0 {
			t.Fatalf("PackageCMAF must not run with invalid keys")
		}
	})
}

func TestExecMediaRunner_RealFFmpegAndShakaPackagerCMAF(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("packager"); err != nil {
		t.Skip("shaka packager not installed")
	}

	tmp := t.TempDir()
	rawMP4 := filepath.Join(tmp, "source.mp4")
	// Synthesize a 2-second 320x180 test clip with sine audio.
	genCmd := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=1000:duration=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", rawMP4,
	)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("synthesize source clip failed: %v: %s", err, string(out))
	}

	runner := data.NewExecMediaRunner()
	rep := &data.MemoryResultReporter{}
	uc := biz.NewPipelineUsecase(runner, rep)

	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	specs := []biz.ProfileSpec{
		{Quality: "360p", Width: 640, Height: 360, BitrateKbps: 500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
	}
	err := uc.Process(context.Background(), biz.TranscodeTask{
		VideoID:   "vid-real-e2e",
		InputPath: rawMP4,
		OutputDir: outDir,
	}, specs)
	if err != nil {
		t.Fatalf("real transcode + packager pipeline failed: %v", err)
	}

	if len(rep.Results) != 1 || !rep.Results[0].GetSuccess() {
		t.Fatalf("expected successful callback, got %+v", rep.Results)
	}
	res := rep.Results[0]
	for _, p := range []string{res.GetCoverPath(), res.GetSpritePath(), res.GetDashManifestPath(), res.GetHlsManifestPath()} {
		st, err := os.Stat(p)
		if err != nil || st.Size() == 0 {
			t.Fatalf("expected non-empty output file %s, err=%v", p, err)
		}
	}
}

func TestExecMediaRunner_RealFFmpegAndShakaPackagerCBCS(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("packager"); err != nil {
		t.Skip("shaka packager not installed")
	}

	tmp := t.TempDir()
	rawMP4 := filepath.Join(tmp, "source_cbcs.mp4")
	genCmd := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=880:duration=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", rawMP4,
	)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("synthesize source clip failed: %v: %s", err, string(out))
	}

	runner := data.NewExecMediaRunner()
	provider := &stubDRMKeyProvider{
		keyIDHex:      "00112233445566778899aabbccddeeff",
		contentKeyHex: "ffeeddccbbaa99887766554433221100",
	}
	rep := &data.MemoryResultReporter{}
	uc := biz.NewPipelineUsecase(runner, rep).WithKeyProvider(provider)

	outDir := filepath.Join(tmp, "out_cbcs")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	specs := []biz.ProfileSpec{
		{Quality: "360p", Width: 640, Height: 360, BitrateKbps: 500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
	}
	err := uc.Process(context.Background(), biz.TranscodeTask{
		VideoID:   "vid-real-cbcs",
		InputPath: rawMP4,
		OutputDir: outDir,
		EnableDRM: true,
	}, specs)
	if err != nil {
		t.Fatalf("real CBCS pipeline failed: %v", err)
	}
	if atomic.LoadInt32(&provider.calls) != 1 {
		t.Fatalf("expected key provider called once, got %d", provider.calls)
	}
	if len(rep.Results) != 1 || !rep.Results[0].GetSuccess() || !rep.Results[0].GetDrmEnabled() {
		t.Fatalf("expected successful DRM callback, got %+v", rep.Results)
	}

	res := rep.Results[0]
	dashPath := res.GetDashManifestPath()
	hlsPath := res.GetHlsManifestPath()
	mpdBytes, err := os.ReadFile(dashPath)
	if err != nil {
		t.Fatalf("read MPD failed: %v", err)
	}
	mpd := string(mpdBytes)
	lowerMPD := strings.ToLower(mpd)
	if !strings.Contains(lowerMPD, "contentprotection") {
		t.Fatalf("MPD missing ContentProtection: %s", mpd)
	}
	if !strings.Contains(lowerMPD, "cbcs") && !strings.Contains(lowerMPD, "cenc") {
		t.Fatalf("MPD missing cenc/cbcs protection scheme: %s", mpd)
	}

	cmafDir := filepath.Dir(dashPath)
	entries, err := os.ReadDir(cmafDir)
	if err != nil {
		t.Fatalf("read cmaf dir failed: %v", err)
	}
	var (
		hlsBuilder strings.Builder
		segments   []string
		masterSeen bool
	)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		fullPath := filepath.Join(cmafDir, name)
		switch {
		case strings.HasSuffix(name, ".m3u8"):
			if name == filepath.Base(hlsPath) {
				masterSeen = true
			}
			data, rerr := os.ReadFile(fullPath)
			if rerr != nil {
				t.Fatalf("read playlist %s failed: %v", name, rerr)
			}
			hlsBuilder.Write(data)
			hlsBuilder.WriteByte('\n')
		case strings.HasSuffix(name, ".m4s"):
			st, serr := entry.Info()
			if serr != nil || st.Size() == 0 {
				t.Fatalf("expected non-empty segment %s, err=%v", name, serr)
			}
			segments = append(segments, name)
		}
	}
	if !masterSeen {
		t.Fatalf("expected HLS master playlist %s", hlsPath)
	}
	if len(segments) == 0 {
		t.Fatalf("expected encrypted .m4s segments")
	}
	hls := hlsBuilder.String()
	if !strings.Contains(hls, "#EXT-X-KEY") || !strings.Contains(hls, "SAMPLE-AES") {
		t.Fatalf("HLS playlists missing #EXT-X-KEY/SAMPLE-AES encryption markers: %s", hls)
	}

	segPattern := regexp.MustCompile(`^(.+?)(\d+)\.m4s$`)
	for _, seg := range segments {
		if !strings.Contains(hls, seg) {
			t.Fatalf("HLS playlists do not reference shared segment %s", seg)
		}
		matches := segPattern.FindStringSubmatch(seg)
		if matches == nil {
			t.Fatalf("unexpected segment name %s", seg)
		}
		template := matches[1] + "$Number$.m4s"
		if !strings.Contains(mpd, seg) && !strings.Contains(mpd, template) {
			t.Fatalf("MPD does not reference shared segment %s (template %s)", seg, template)
		}
	}
	// Exactly one encrypted segment set is produced and reused by both DASH and HLS.
	if len(segments) < 2 {
		t.Fatalf("expected multiple CBCS segments for a 2s clip, got %v", segments)
	}
}
