package biz_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
