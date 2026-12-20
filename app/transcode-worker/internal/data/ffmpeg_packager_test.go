package data

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
)

func TestBuildTranscodeArgsWithOptions_NVENC(t *testing.T) {
	h264Spec := biz.ProfileSpec{
		Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500,
		Codec: commonv1.VideoCodec_VIDEO_CODEC_H264,
	}
	h264Args := BuildTranscodeArgsWithOptions("in.mp4", "out.mp4", h264Spec, "seed42", true)
	if !slices.Contains(h264Args, "h264_nvenc") {
		t.Fatalf("expected h264_nvenc in args: %v", h264Args)
	}
	if slices.Contains(h264Args, "libx264") {
		t.Fatalf("software encoder must not be used when NVENC is enabled: %v", h264Args)
	}
	if idx := slices.Index(h264Args, "-preset"); idx < 0 || idx+1 >= len(h264Args) || h264Args[idx+1] != "p4" {
		t.Fatalf("expected -preset p4 in NVENC args: %v", h264Args)
	}

	hevcSpec := biz.ProfileSpec{
		Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3200,
		Codec: commonv1.VideoCodec_VIDEO_CODEC_H265,
	}
	hevcArgs := BuildTranscodeArgsWithOptions("in.mp4", "out.mp4", hevcSpec, "", true)
	if !slices.Contains(hevcArgs, "hevc_nvenc") {
		t.Fatalf("expected hevc_nvenc in args: %v", hevcArgs)
	}
	if slices.Contains(hevcArgs, "libx265") {
		t.Fatalf("software HEVC encoder must not be used when NVENC is enabled: %v", hevcArgs)
	}
	if idx := slices.Index(hevcArgs, "-preset"); idx < 0 || idx+1 >= len(hevcArgs) || hevcArgs[idx+1] != "p4" {
		t.Fatalf("expected -preset p4 in HEVC NVENC args: %v", hevcArgs)
	}
}

func TestBuildTranscodeArgs_SoftwareDefaultBackwardCompatible(t *testing.T) {
	spec := biz.ProfileSpec{
		Quality: "360p", Width: 640, Height: 360, BitrateKbps: 800,
		Codec: commonv1.VideoCodec_VIDEO_CODEC_H264,
	}
	args := BuildTranscodeArgs("in.mp4", "out.mp4", spec, "")
	if !slices.Contains(args, "libx264") {
		t.Fatalf("expected libx264 by default: %v", args)
	}
	if slices.Contains(args, "h264_nvenc") || slices.Contains(args, "-preset") {
		t.Fatalf("NVENC options must not appear by default: %v", args)
	}

	spec.UseNVENC = true
	args = BuildTranscodeArgs("in.mp4", "out.mp4", spec, "")
	if !slices.Contains(args, "h264_nvenc") {
		t.Fatalf("expected spec.UseNVENC to select h264_nvenc: %v", args)
	}
}

func TestExecMediaRunner_NVENCFallsBackToSoftware(t *testing.T) {
	spec := biz.ProfileSpec{
		Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500,
		Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, UseNVENC: true,
	}
	var calls [][]string
	runner := &ExecMediaRunner{
		FFmpegBin: "ffmpeg",
		runCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name != "ffmpeg" {
				t.Fatalf("unexpected binary: %s", name)
			}
			calls = append(calls, append([]string(nil), args...))
			if len(calls) == 1 {
				return []byte("No NVENC capable devices found"), errors.New("exit status 1")
			}
			return nil, nil
		},
	}
	if err := runner.TranscodeProfile(context.Background(), "in.mp4", "out.mp4", spec, ""); err != nil {
		t.Fatalf("expected software fallback to succeed, got: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected NVENC attempt plus software fallback, got %d calls", len(calls))
	}
	if !slices.Contains(calls[0], "h264_nvenc") {
		t.Fatalf("first attempt must use h264_nvenc: %v", calls[0])
	}
	if !slices.Contains(calls[1], "libx264") || slices.Contains(calls[1], "h264_nvenc") {
		t.Fatalf("fallback attempt must use libx264: %v", calls[1])
	}
}

func TestExecMediaRunner_NVENCErrorWhenFallbackAlsoFails(t *testing.T) {
	spec := biz.ProfileSpec{
		Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500,
		Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, UseNVENC: true,
	}
	runner := &ExecMediaRunner{
		FFmpegBin: "ffmpeg",
		runCommand: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte("simulated encoder failure"), errors.New("exit status 1")
		},
	}
	err := runner.TranscodeProfile(context.Background(), "in.mp4", "out.mp4", spec, "")
	if err == nil {
		t.Fatalf("expected error when both NVENC and software fallback fail")
	}
	if !strings.Contains(err.Error(), "NVENC") || !strings.Contains(err.Error(), "software fallback") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestBuildPackagerArgs_SegmentDurationAlignedWith6sKeyframes(t *testing.T) {
	args, dashPath, hlsPath := BuildPackagerArgs(
		[]string{"720p.mp4", "480p.mp4"}, t.TempDir(), false, "", "",
	)
	idx := slices.Index(args, "--segment_duration")
	if idx < 0 || idx+1 >= len(args) {
		t.Fatalf("expected --segment_duration in packager args: %v", args)
	}
	if args[idx+1] != "6" {
		t.Fatalf("--segment_duration = %q, want 6 aligned with -force_key_frames expr:gte(t,n_forced*6)", args[idx+1])
	}
	if !strings.HasSuffix(dashPath, "manifest.mpd") || !strings.HasSuffix(hlsPath, "master.m3u8") {
		t.Fatalf("unexpected manifest paths: dash=%q hls=%q", dashPath, hlsPath)
	}
}

func TestBuildProductionPackagerArgs_ClearKeyProtectionSystemsToggle(t *testing.T) {
	const videoID = "vid_clearkey_toggle"
	outDir := t.TempDir()

	clearArgs, _, _, err := BuildProductionPackagerArgsWithClearKey(
		[]string{"720p.mp4"}, outDir, true, videoID, "", "", true,
	)
	if err != nil {
		t.Fatalf("BuildProductionPackagerArgsWithClearKey(clear=true) failed: %v", err)
	}
	joinedClear := strings.Join(clearArgs, " ")
	if !strings.Contains(joinedClear, "--protection_systems Widevine,FairPlay,Common") {
		t.Fatalf("ClearKey-enabled args must include Common protection system: %s", joinedClear)
	}

	noClearArgs, _, _, err := BuildProductionPackagerArgsWithClearKey(
		[]string{"720p.mp4"}, outDir, true, videoID, "", "", false,
	)
	if err != nil {
		t.Fatalf("BuildProductionPackagerArgsWithClearKey(clear=false) failed: %v", err)
	}
	joinedNoClear := strings.Join(noClearArgs, " ")
	if !strings.Contains(joinedNoClear, "--protection_systems Widevine,FairPlay") ||
		strings.Contains(joinedNoClear, "--protection_systems Widevine,FairPlay,Common") {
		t.Fatalf("ClearKey-disabled args must keep Widevine,FairPlay only: %s", joinedNoClear)
	}

	legacyArgs, _, _, err := BuildProductionPackagerArgs(
		[]string{"720p.mp4"}, outDir, true, videoID, "", "",
	)
	if err != nil {
		t.Fatalf("BuildProductionPackagerArgs failed: %v", err)
	}
	joinedLegacy := strings.Join(legacyArgs, " ")
	if !strings.Contains(joinedLegacy, "--protection_systems Widevine,FairPlay") ||
		strings.Contains(joinedLegacy, "Common") {
		t.Fatalf("legacy BuildProductionPackagerArgs must stay backward compatible: %s", joinedLegacy)
	}

	nonDRMArgs, _, _, err := BuildProductionPackagerArgsWithClearKey(
		[]string{"720p.mp4"}, outDir, false, videoID, "", "", true,
	)
	if err != nil {
		t.Fatalf("BuildProductionPackagerArgsWithClearKey(non-DRM) failed: %v", err)
	}
	if strings.Contains(strings.Join(nonDRMArgs, " "), "--protection_systems") {
		t.Fatalf("non-DRM args must not set protection systems: %v", nonDRMArgs)
	}
}

func TestInjectClearKeyHLSKeyTags_IdempotentAndSkipsMaster(t *testing.T) {
	cmafDir := t.TempDir()
	keyIDHex, _ := DeriveProductionDRMKeys("vid_inject_req86")
	const masterContent = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2500000\nv0.m3u8\n"
	videoPlaylist := "#EXTM3U\n#EXT-X-VERSION:7\n" +
		"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://" + keyIDHex + "\",IV=0x01,KEYFORMAT=\"identity\"\n" +
		"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"data:text/plain;base64,AAAA\",KEYID=0x" + keyIDHex + ",IV=0x01,KEYFORMAT=\"urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed\"\n" +
		"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://" + keyIDHex + "\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n" +
		"#EXTINF:6.000,\nv0_00001.m4s\n"
	audioPlaylist := "#EXTM3U\r\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://audio\",KEYID=0x" + keyIDHex + ",IV=0x02\r\n#EXTINF:6.000,\r\na0_00001.m4s\r\n"
	const plainPlaylist = "#EXTM3U\n#EXTINF:6.000,\nv1_00001.m4s\n"

	for name, content := range map[string]string{
		"master.m3u8": masterContent,
		"v0.m3u8":     videoPlaylist,
		"a0.m3u8":     audioPlaylist,
		"v1.m3u8":     plainPlaylist,
	} {
		if err := os.WriteFile(filepath.Join(cmafDir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	if err := InjectClearKeyHLSKeyTags(cmafDir, strings.ToUpper(keyIDHex)); err != nil {
		t.Fatalf("InjectClearKeyHLSKeyTags first call failed: %v", err)
	}
	wantTag := "#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"clearkey://" + keyIDHex +
		"\",KEYID=0x" + keyIDHex + ",KEYFORMAT=\"org.w3.clearkey\",KEYFORMATVERSIONS=\"1\""
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(cmafDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(data)
	}
	videoAfter := read("v0.m3u8")
	if strings.Contains(videoAfter, `KEYFORMAT="identity"`) {
		t.Fatalf("KEYFORMAT=\"identity\" must be stripped to prevent hls.js keyLoadError on skd://: %q", videoAfter)
	}
	if strings.Count(videoAfter, wantTag) != 1 {
		t.Fatalf("expected exactly one ClearKey tag in v0.m3u8, got: %q", videoAfter)
	}
	keyLineIdx := strings.Index(videoAfter, "#EXT-X-KEY:METHOD=SAMPLE-AES")
	tagIdx := strings.Index(videoAfter, wantTag)
	if tagIdx <= keyLineIdx {
		t.Fatalf("ClearKey tag must be inserted after the existing #EXT-X-KEY line: %q", videoAfter)
	}
	audioAfter := read("a0.m3u8")
	if strings.Count(audioAfter, wantTag) != 1 || !strings.Contains(audioAfter, wantTag+"\r\n") {
		t.Fatalf("expected one ClearKey tag preserving CRLF in a0.m3u8: %q", audioAfter)
	}
	if gotMaster := read("master.m3u8"); gotMaster != masterContent {
		t.Fatalf("master.m3u8 must not be modified: %q", gotMaster)
	}
	if gotPlain := read("v1.m3u8"); gotPlain != plainPlaylist {
		t.Fatalf("plaintext playlist must not be modified: %q", gotPlain)
	}

	// Re-running the injector must be a no-op (idempotent).
	beforeV := read("v0.m3u8")
	beforeA := read("a0.m3u8")
	if err := InjectClearKeyHLSKeyTags(cmafDir, keyIDHex); err != nil {
		t.Fatalf("InjectClearKeyHLSKeyTags second call failed: %v", err)
	}
	if read("v0.m3u8") != beforeV || read("a0.m3u8") != beforeA {
		t.Fatalf("InjectClearKeyHLSKeyTags must be idempotent on repeated calls")
	}

	if err := InjectClearKeyHLSKeyTags(cmafDir, "not-a-key"); err == nil {
		t.Fatalf("expected invalid key_id error")
	}
	if err := InjectClearKeyHLSKeyTags("", keyIDHex); err == nil {
		t.Fatalf("expected empty cmaf dir error")
	}
}

func TestLoadVODPipelineConfigFromEnv_ClearKeyDefault(t *testing.T) {
	t.Setenv("VOD_DRM_ENABLE_CLEARKEY", "")
	if cfg := LoadVODPipelineConfigFromEnv(); !cfg.EnableClearKey {
		t.Fatalf("VOD_DRM_ENABLE_CLEARKEY must default to true")
	}
	for _, raw := range []string{"false", "0"} {
		t.Setenv("VOD_DRM_ENABLE_CLEARKEY", raw)
		if cfg := LoadVODPipelineConfigFromEnv(); cfg.EnableClearKey {
			t.Fatalf("VOD_DRM_ENABLE_CLEARKEY=%q must disable ClearKey", raw)
		}
	}
	t.Setenv("VOD_DRM_ENABLE_CLEARKEY", "true")
	if cfg := LoadVODPipelineConfigFromEnv(); !cfg.EnableClearKey {
		t.Fatalf("VOD_DRM_ENABLE_CLEARKEY=true must enable ClearKey")
	}
}
