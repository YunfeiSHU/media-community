package data

import (
	"context"
	"errors"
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
