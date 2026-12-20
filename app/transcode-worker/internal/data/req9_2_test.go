package data

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
)

func TestComputeGOPFrames(t *testing.T) {
	tests := []struct {
		name      string
		frameRate float64
		gopSec    float64
		want      int
	}{
		{name: "24fps", frameRate: 24, gopSec: 2, want: 48},
		{name: "25fps", frameRate: 25, gopSec: 2, want: 50},
		{name: "29.97fps", frameRate: 29.97, gopSec: 2, want: 60},
		{name: "30fps", frameRate: 30, gopSec: 2, want: 60},
		{name: "50fps", frameRate: 50, gopSec: 2, want: 100},
		{name: "59.94fps", frameRate: 59.94, gopSec: 2, want: 120},
		{name: "60fps", frameRate: 60, gopSec: 2, want: 120},
		{name: "zero fps falls back to 24", frameRate: 0, gopSec: 2, want: 48},
		{name: "negative fps falls back to 24", frameRate: -30, gopSec: 2, want: 48},
		{name: "NaN fps falls back to 24", frameRate: math.NaN(), gopSec: 2, want: 48},
		{name: "Inf fps falls back to 24", frameRate: math.Inf(1), gopSec: 2, want: 48},
		{name: "zero gopSec falls back to 2", frameRate: 30, gopSec: 0, want: 60},
		{name: "negative gopSec falls back to 2", frameRate: 24, gopSec: -1, want: 48},
		{name: "NaN gopSec falls back to 2", frameRate: 25, gopSec: math.NaN(), want: 50},
		{name: "clamp low", frameRate: 1, gopSec: 2, want: 24},
		{name: "clamp high", frameRate: 240, gopSec: 2, want: 240},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeGOPFrames(tc.frameRate, tc.gopSec); got != tc.want {
				t.Fatalf("computeGOPFrames(%v, %v) = %d, want %d", tc.frameRate, tc.gopSec, got, tc.want)
			}
		})
	}
}

func TestEncodeRuntimeOpts_DynamicGOPAndVideoOnly(t *testing.T) {
	rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	hevcRung := abrRung{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265"}

	legacy := strings.Join(buildRungMP4ArgsWithOpts("input.mp4", "out.mp4", rung, encodeRuntimeOpts{Preset: "superfast"}, ""), " ")
	if !strings.Contains(legacy, "-g 48 -keyint_min 48") {
		t.Fatalf("default GOPFrames must remain 48 for backward compatibility: %s", legacy)
	}
	if !strings.Contains(legacy, "-map 0:v:0 -map 0:a:0?") || !strings.Contains(legacy, "-c:a aac") {
		t.Fatalf("legacy non-VideoOnly args must keep audio mapping/encoding: %s", legacy)
	}

	sw60 := strings.Join(buildRungMP4ArgsWithOpts("input.mp4", "out.mp4", rung, encodeRuntimeOpts{
		Preset: "superfast", GOPFrames: 60,
	}, ""), " ")
	if !strings.Contains(sw60, "-g 60 -keyint_min 60") || strings.Contains(sw60, "-g 48") {
		t.Fatalf("software dynamic GOPFrames=60 not applied: %s", sw60)
	}

	nvenc120 := strings.Join(buildRungMP4ArgsWithOpts("input.mp4", "out.mp4", hevcRung, encodeRuntimeOpts{
		Preset: "superfast", UseNVENC: true, GOPFrames: 120,
	}, ""), " ")
	if !strings.Contains(nvenc120, "-g 120 -keyint_min 120") || strings.Contains(nvenc120, "-g 48") {
		t.Fatalf("NVENC dynamic GOPFrames=120 not applied: %s", nvenc120)
	}

	videoOnly := buildRungMP4ArgsWithOpts("input.mp4", "out.mp4", rung, encodeRuntimeOpts{
		Preset: "superfast", VideoOnly: true,
	}, "")
	joinedVideoOnly := strings.Join(videoOnly, " ")
	if !strings.Contains(joinedVideoOnly, "-map 0:v:0") || !strings.Contains(joinedVideoOnly, "-an") {
		t.Fatalf("VideoOnly args must map video only and add -an: %s", joinedVideoOnly)
	}
	for _, forbidden := range []string{"-map 0:a:0?", "-c:a", "-b:a", "-ar", "-ac"} {
		if strings.Contains(joinedVideoOnly, forbidden) {
			t.Fatalf("VideoOnly args must not contain %q: %s", forbidden, joinedVideoOnly)
		}
	}

	motRungs := []abrRung{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	mot50 := strings.Join(buildMOTCMAFArgsWithOpts("input.mp4", motRungs, encodeRuntimeOpts{
		Preset: "superfast", GOPFrames: 50,
	}, ""), " ")
	if strings.Count(mot50, "-g 50 -keyint_min 50") != 2 || strings.Contains(mot50, "-g 48") {
		t.Fatalf("MOT dynamic GOPFrames=50 must apply to both rungs: %s", mot50)
	}
}

func TestBuildAudioMP4ArgsAndEncodeShakaAudioMP4(t *testing.T) {
	args := buildAudioMP4Args("input.mp4", "audio.mp4")
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"-vn -map 0:a:0?",
		"-c:a aac -b:a 128k -ar 48000 -ac 2",
		"-avoid_negative_ts make_zero",
		"-movflags +faststart audio.mp4",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("audio MP4 args missing %q: %s", needle, joined)
		}
	}
	if strings.Contains(joined, "-map 0:v:0") || strings.Contains(joined, "libx264") {
		t.Fatalf("audio MP4 args must not encode video: %s", joined)
	}

	encodeDir := t.TempDir()
	outPath := filepath.Join(encodeDir, "audio.mp4")
	var captured string
	runner := &ffmpegRunner{runInDirFn: func(_ context.Context, _ string, ffmpegArgs ...string) ([]byte, error) {
		captured = strings.Join(ffmpegArgs, " ")
		return []byte("ok"), os.WriteFile(outPath, []byte("aac"), 0o644)
	}}
	if err := encodeShakaAudioMP4(context.Background(), runner, VODPipelineConfig{}, encodeDir, outPath, "input.mp4"); err != nil {
		t.Fatalf("encodeShakaAudioMP4 failed: %v", err)
	}
	if !strings.Contains(captured, "-c:a aac") || !strings.Contains(captured, outPath) {
		t.Fatalf("encodeShakaAudioMP4 invoked wrong args: %s", captured)
	}
}

func TestBuildPackagerArgsSeparated_StaticMPDAndSingleAudio(t *testing.T) {
	legacy, _, _ := BuildPackagerArgsWithClearKey(
		[]string{"720p.mp4"}, t.TempDir(), false, "", "", false,
	)
	if !slices.Contains(legacy, "--generate_static_live_mpd") {
		t.Fatalf("BuildPackagerArgsWithClearKey must request static VOD MPD: %v", legacy)
	}

	outDir := t.TempDir()
	videos := []string{"1080p.mp4", "720p.mp4", "480p.mp4"}
	args, dashPath, hlsPath := BuildPackagerArgsSeparated(
		videos, "audio.mp4", outDir, false, "", "", false,
	)
	joined := strings.Join(args, " ")
	if strings.Count(joined, "stream=video") != len(videos) {
		t.Fatalf("expected %d video streams, got: %s", len(videos), joined)
	}
	if strings.Count(joined, "stream=audio") != 1 || !strings.Contains(joined, "in=audio.mp4,stream=audio") {
		t.Fatalf("expected exactly one audio stream from audio.mp4: %s", joined)
	}
	if !strings.Contains(joined, "--generate_static_live_mpd") {
		t.Fatalf("separated packager args must request static VOD MPD: %s", joined)
	}
	if !strings.Contains(joined, "--segment_duration 6") {
		t.Fatalf("separated packager args missing 6s segment duration: %s", joined)
	}
	if strings.Contains(joined, "--enable_raw_key_encryption") {
		t.Fatalf("non-DRM separated args must not encrypt: %s", joined)
	}
	if !strings.HasSuffix(dashPath, "manifest.mpd") || !strings.HasSuffix(hlsPath, "master.m3u8") {
		t.Fatalf("unexpected manifest paths: dash=%q hls=%q", dashPath, hlsPath)
	}

	noAudioArgs, _, _ := BuildPackagerArgsSeparated(
		[]string{"720p.mp4", "480p.mp4"}, "", t.TempDir(), false, "", "", false,
	)
	joinedNoAudio := strings.Join(noAudioArgs, " ")
	if strings.Count(joinedNoAudio, "stream=video") != 2 {
		t.Fatalf("expected 2 video streams without audio: %s", joinedNoAudio)
	}
	if strings.Contains(joinedNoAudio, "stream=audio") {
		t.Fatalf("no-audio source must produce zero audio streams: %s", joinedNoAudio)
	}
}

func TestBuildProductionPackagerArgsSeparated_DRMAndStaticMPD(t *testing.T) {
	const videoID = "vid_req92_sep"
	outDir := t.TempDir()
	args, dashPath, hlsPath, err := BuildProductionPackagerArgsSeparated(
		[]string{"1080p.mp4", "720p.mp4"}, "audio.mp4", outDir,
		true, videoID, "", "", true,
	)
	if err != nil {
		t.Fatalf("BuildProductionPackagerArgsSeparated failed: %v", err)
	}
	keyIDHex, contentKeyHex := DeriveProductionDRMKeys(videoID)
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"--generate_static_live_mpd",
		"--enable_raw_key_encryption",
		"--protection_scheme cbcs",
		"--clear_lead 0",
		"--hls_key_uri skd://" + keyIDHex,
		"--keys label=:key_id=" + keyIDHex + ":key=" + contentKeyHex,
		"--protection_systems Widevine,FairPlay,Common",
		"--mpd_output " + dashPath,
		"--hls_master_playlist_output " + hlsPath,
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("production separated DRM args missing %q: %s", needle, joined)
		}
	}
	if strings.Count(joined, "stream=video") != 2 || strings.Count(joined, "stream=audio") != 1 {
		t.Fatalf("expected 2 video + 1 audio streams: %s", joined)
	}

	noClearArgs, _, _, err := BuildProductionPackagerArgsSeparated(
		[]string{"720p.mp4"}, "", t.TempDir(), true, videoID, "", "", false,
	)
	if err != nil {
		t.Fatalf("BuildProductionPackagerArgsSeparated(no clear key) failed: %v", err)
	}
	joinedNoClear := strings.Join(noClearArgs, " ")
	if strings.Contains(joinedNoClear, "stream=audio") {
		t.Fatalf("empty audioMP4 must produce zero audio streams: %s", joinedNoClear)
	}
	if !strings.Contains(joinedNoClear, "--protection_systems Widevine,FairPlay") ||
		strings.Contains(joinedNoClear, "--protection_systems Widevine,FairPlay,Common") {
		t.Fatalf("ClearKey-disabled args must not include Common: %s", joinedNoClear)
	}

	if _, _, _, err := BuildProductionPackagerArgsSeparated(
		[]string{"720p.mp4"}, "audio.mp4", t.TempDir(), true, videoID,
		"abcd", "00112233445566778899aabbccddeeff", true,
	); err == nil {
		t.Fatalf("expected invalid DRM key validation error")
	}
}

func TestComputeSpritePlan(t *testing.T) {
	tests := []struct {
		name        string
		durationSec float64
		want        int
	}{
		{name: "zero fallback 60s", durationSec: 0, want: 5},
		{name: "negative fallback 60s", durationSec: -12, want: 5},
		{name: "NaN fallback 60s", durationSec: math.NaN(), want: 5},
		{name: "Inf fallback 60s", durationSec: math.Inf(1), want: 5},
		{name: "short 5s", durationSec: 5, want: 1},
		{name: "short 24.9s", durationSec: 24.9, want: 1},
		{name: "25s default 5s", durationSec: 25, want: 5},
		{name: "60s default 5s", durationSec: 60, want: 5},
		{name: "1000s still 5s", durationSec: 1000, want: 5},
		{name: "1001s expands to 6s", durationSec: 1001, want: 6},
		{name: "1500s expands to 8s", durationSec: 1500, want: 8},
		{name: "20000s expands to 100s", durationSec: 20000, want: 100},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeSpritePlan(tc.durationSec); got != tc.want {
				t.Fatalf("computeSpritePlan(%v) = %d, want %d", tc.durationSec, got, tc.want)
			}
		})
	}
}

func TestRenderSpriteVTT_FormatCoordinatesAndMultiPage(t *testing.T) {
	wantShort := "WEBVTT\n" +
		"\n00:00:00.000 --> 00:00:01.000\nsprite_01.jpg#xywh=0,0,160,90\n" +
		"\n00:00:01.000 --> 00:00:02.000\nsprite_01.jpg#xywh=160,0,160,90\n" +
		"\n00:00:02.000 --> 00:00:03.000\nsprite_01.jpg#xywh=320,0,160,90\n"
	if got := RenderSpriteVTT(3, 1, []string{"sprite_01.jpg"}, 5, 5, 160, 90); got != wantShort {
		t.Fatalf("short sprite VTT mismatch:\ngot:\n%s\nwant:\n%s", got, wantShort)
	}

	rowWrap := RenderSpriteVTT(6, 1, []string{"sprite_01.jpg"}, 5, 5, 160, 90)
	if !strings.Contains(rowWrap, "00:00:05.000 --> 00:00:06.000\nsprite_01.jpg#xywh=0,90,160,90") {
		t.Fatalf("expected second row coordinates y=90:\n%s", rowWrap)
	}

	multiPage := RenderSpriteVTT(130, 5, []string{"sprite_01.jpg", "sprite_02.jpg"}, 5, 5, 160, 90)
	if strings.Count(multiPage, "#xywh=") != 26 {
		t.Fatalf("expected 26 cues for 130s/5s, got %d:\n%s", strings.Count(multiPage, "#xywh="), multiPage)
	}
	if !strings.Contains(multiPage, "00:02:00.000 --> 00:02:05.000\nsprite_01.jpg#xywh=640,360,160,90") {
		t.Fatalf("expected last tile of page 1 at x=640 y=360:\n%s", multiPage)
	}
	if !strings.Contains(multiPage, "00:02:05.000 --> 00:02:10.000\nsprite_02.jpg#xywh=0,0,160,90") {
		t.Fatalf("expected page switch to sprite_02 at 125s:\n%s", multiPage)
	}

	if got := formatVTTTimestamp(3665); got != "01:01:05.000" {
		t.Fatalf("formatVTTTimestamp(3665) = %q, want 01:01:05.000", got)
	}
}

func TestDetectObjectContentType_VTT(t *testing.T) {
	if got := detectObjectContentType("sprites.vtt"); got != "text/vtt; charset=utf-8" {
		t.Fatalf("detectObjectContentType(sprites.vtt) = %q", got)
	}
}

func TestExecuteThumbnails_UploadsCoverMultiSpritesAndVTT(t *testing.T) {
	const videoID = "vid_req92_thumbs"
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
		FFprobeBin:           "ffprobe-not-installed-req92",
		PackagerBin:          "fake-packager",
		FFmpegPreset:         "superfast",
		UseDocker:            false,
		VODGRPCAddr:          "127.0.0.1:1",
		MinFreeScratchBytes:  1,
		MaxScratchUsageRatio: 0.99,
		UploadConcurrency:    2,
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	act.guard = enoughScratchGuard(cfg)
	var ffmpegCalls []string
	runner := &ffmpegRunner{cfg: cfg}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		ffmpegCalls = append(ffmpegCalls, strings.Join(args, " "))
		if len(args) > 0 {
			last := args[len(args)-1]
			if strings.HasSuffix(strings.ToLower(last), ".jpg") {
				dir := filepath.Dir(last)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, err
				}
				if strings.Contains(last, "%02d") {
					if err := os.WriteFile(filepath.Join(dir, "sprite_01.jpg"), []byte("sprite-one"), 0o644); err != nil {
						return nil, err
					}
					if err := os.WriteFile(filepath.Join(dir, "sprite_02.jpg"), []byte("sprite-two"), 0o644); err != nil {
						return nil, err
					}
					return []byte("ok"), nil
				}
				return []byte("ok"), os.WriteFile(last, []byte("cover"), 0o644)
			}
		}
		return []byte("Duration: 00:00:30.00, start: 0.000000, bitrate: 2000 kb/s\n  Stream #0:0: Video: h264, yuv420p, 1280x720, 24 fps\n"), nil
	}
	act.runner = runner

	out, err := act.ExecuteThumbnails(context.Background(), biz.VodTranscodeInput{
		VideoID:      videoID,
		RawObjectKey: rawKey,
	})
	if err != nil {
		t.Fatalf("ExecuteThumbnails failed: %v", err)
	}
	if out.CoverPath != "/vod-media/"+videoID+"/cover.jpg" ||
		out.SpritePath != "/vod-media/"+videoID+"/sprites.vtt" ||
		out.SpriteCount != 2 {
		t.Fatalf("unexpected thumbnail output: %+v", out)
	}
	for _, key := range []string{
		"/vod-media/" + videoID + "/cover.jpg",
		"/vod-media/" + videoID + "/sprite_01.jpg",
		"/vod-media/" + videoID + "/sprite_02.jpg",
		"/vod-media/" + videoID + "/sprites.vtt",
	} {
		if data, ok := s3.object(key); !ok || len(data) == 0 {
			t.Fatalf("missing uploaded thumbnail object %s; keys=%v", key, s3.keys())
		}
	}
	vtt, _ := s3.object("/vod-media/" + videoID + "/sprites.vtt")
	if !strings.HasPrefix(string(vtt), "WEBVTT\n") ||
		!strings.Contains(string(vtt), "00:00:00.000 --> 00:00:05.000\nsprite_01.jpg#xywh=0,0,160,90") ||
		strings.Count(string(vtt), "#xywh=") != 6 {
		t.Fatalf("unexpected uploaded sprites.vtt:\n%s", string(vtt))
	}
	joinedCalls := strings.Join(ffmpegCalls, "\n")
	for _, needle := range []string{"cover.jpg", "fps=1/5,scale=160:90,tile=5x5", "sprite_%02d.jpg"} {
		if !strings.Contains(joinedCalls, needle) {
			t.Fatalf("ffmpeg calls missing %q:\n%s", needle, joinedCalls)
		}
	}
}

func TestRunPipeline_SkipThumbnailsSkipsLocalExtractionAndReportsSpritesVTT(t *testing.T) {
	const videoID = "vid_req92_skip_thumb"
	act, s3, ffmpegCalls, _ := runPipelineHarness(t, videoID, false,
		func(string) (string, error) { return "fake-packager", nil },
		func(_ context.Context, _ string, args ...string) ([]byte, error) {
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
			} {
				if err := os.WriteFile(filepath.Join(cmafDir, name), []byte(content), 0o644); err != nil {
					return nil, err
				}
			}
			return []byte("ok"), nil
		},
	)
	var probeCalls []string
	origRun := act.runner.runFn
	act.runner.runFn = func(ctx context.Context, args ...string) ([]byte, error) {
		probeCalls = append(probeCalls, strings.Join(args, " "))
		return origRun(ctx, args...)
	}
	result, err := act.runPipeline(context.Background(), biz.VodTranscodeInput{
		VideoID:        videoID,
		RawObjectKey:   "raw/guest/" + videoID + ".mp4",
		SkipThumbnails: true,
	})
	if err != nil {
		t.Fatalf("SkipThumbnails pipeline failed: %v", err)
	}
	if result.CoverPath != "/vod-media/"+videoID+"/cover.jpg" ||
		result.SpritePath != "/vod-media/"+videoID+"/sprites.vtt" {
		t.Fatalf("unexpected deterministic thumbnail paths: cover=%q sprite=%q", result.CoverPath, result.SpritePath)
	}
	if !result.ShakaPackaged {
		t.Fatalf("expected shaka packaged result")
	}
	if strings.Contains(strings.Join(probeCalls, "\n"), "cover.jpg") ||
		strings.Contains(strings.Join(probeCalls, "\n"), "sprite.jpg") {
		t.Fatalf("SkipThumbnails must skip local cover/sprite extraction: %v", probeCalls)
	}
	for _, key := range s3.keys() {
		if strings.HasSuffix(key, "/cover.jpg") || strings.HasSuffix(key, "/sprite.jpg") {
			t.Fatalf("SkipThumbnails pipeline must not upload local cover/sprite: %s", key)
		}
	}
	if len(*ffmpegCalls) != 2 {
		t.Fatalf("expected 2 video-only intermediate MP4 encodes, got %d: %v", len(*ffmpegCalls), *ffmpegCalls)
	}
	for _, call := range *ffmpegCalls {
		if !strings.Contains(call, "-an") || strings.Contains(call, "-c:a aac") {
			t.Fatalf("Shaka separated video encode must be video-only: %s", call)
		}
	}
}
