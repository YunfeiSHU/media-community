package data

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
)

func TestBuildRungMP4CUDAArgs(t *testing.T) {
	rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	opts := encodeRuntimeOpts{
		UseNVENC:         true,
		CUDAPipeline:     true,
		GOPFrames:        60,
		VideoOnly:        true,
		WatermarkPNGPath: "watermark.png",
	}
	seed := "seed-cuda-test"
	wantTag := biz.EncodeForensicTag(seed, biz.DefaultForensicBatchID)

	args := buildRungMP4CUDAArgs("input.mp4", "out.mp4", rung, opts, seed)
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"-hwaccel cuda -hwaccel_output_format cuda",
		"-i input.mp4",
		"-i watermark.png",
		"-filter_complex [0:v]scale_cuda=format=yuv420p[src];[1:v]format=yuva420p,hwupload_cuda[wm];[src][wm]overlay_cuda=x=8:y=8:eof_action=repeat[wmed];[wmed]scale_cuda=w=1280:h=720:format=yuv420p:passthrough=0[vout]",
		"-map [vout]",
		"-c:v h264_nvenc -preset p4 -rc vbr -no-scenecut 1 -forced-idr 1",
		"-g 60 -keyint_min 60",
		"-force_key_frames expr:gte(t,n_forced*6)",
		"-b:v 2500k -maxrate 2875k -bufsize 5000k",
		"-bsf:v h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1",
		"-avoid_negative_ts make_zero",
		"-an",
		"-metadata comment=wm:" + wantTag,
		"-movflags +faststart out.mp4",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("CUDA H.264 args missing %q:\n%s", needle, joined)
		}
	}
	for _, forbidden := range []string{"-pix_fmt", "-colorspace", "-color_primaries", "-color_trc", "drawtext"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("CUDA H.264 args must not contain %q:\n%s", forbidden, joined)
		}
	}

	// No watermark PNG: plain map/vf scale_cuda path, metadata tag still emitted.
	noWM := buildRungMP4CUDAArgs("input.mp4", "out.mp4", rung, encodeRuntimeOpts{
		UseNVENC: true, CUDAPipeline: true, GOPFrames: 48, VideoOnly: true,
	}, seed)
	joinedNoWM := strings.Join(noWM, " ")
	for _, needle := range []string{
		"-map 0:v:0 -vf scale_cuda=w=1280:h=720:format=yuv420p",
		"-metadata comment=wm:" + wantTag,
	} {
		if !strings.Contains(joinedNoWM, needle) {
			t.Fatalf("CUDA no-watermark args missing %q:\n%s", needle, joinedNoWM)
		}
	}
	for _, forbidden := range []string{"overlay_cuda", "-filter_complex", "-pix_fmt", "-colorspace", "drawtext"} {
		if strings.Contains(joinedNoWM, forbidden) {
			t.Fatalf("CUDA no-watermark args must not contain %q:\n%s", forbidden, joinedNoWM)
		}
	}
	if strings.Contains(joinedNoWM, "passthrough=0") {
		t.Fatalf("CUDA no-watermark args must keep default scale_cuda passthrough:\n%s", joinedNoWM)
	}

	// Watermarked 1080p H.264 must disable scale_cuda passthrough so the
	// overlay_cuda 32px-aligned 1920x1088 frames are scaled back to 1080.
	hdRung := abrRung{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, Codec: "h264"}
	joinedHD := strings.Join(buildRungMP4CUDAArgs("input.mp4", "out_1080p.mp4", hdRung, opts, seed), " ")
	for _, needle := range []string{
		"[wmed]scale_cuda=w=1920:h=1080:format=yuv420p:passthrough=0[vout]",
		"-c:v h264_nvenc",
	} {
		if !strings.Contains(joinedHD, needle) {
			t.Fatalf("CUDA watermarked 1080p args missing %q:\n%s", needle, joinedHD)
		}
	}
	if !strings.Contains(joined, "w=1280:h=720:format=yuv420p:passthrough=0") {
		t.Fatalf("CUDA watermarked 720p args must disable passthrough:\n%s", joined)
	}

	// HEVC: hevc_nvenc + hvc1 tag + hevc_metadata BT.709 BSF.
	hevcRung := abrRung{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265"}
	hevcArgs := buildRungMP4CUDAArgs("input.mp4", "out_hevc.mp4", hevcRung, opts, seed)
	joinedHEVC := strings.Join(hevcArgs, " ")
	for _, needle := range []string{
		"-c:v hevc_nvenc -preset p4 -rc vbr -no-scenecut 1 -forced-idr 1 -tag:v hvc1",
		"-bsf:v hevc_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1",
		"scale_cuda=w=1920:h=1080:format=yuv420p:passthrough=0[vout]",
	} {
		if !strings.Contains(joinedHEVC, needle) {
			t.Fatalf("CUDA HEVC args missing %q:\n%s", needle, joinedHEVC)
		}
	}
	if strings.Contains(joinedHEVC, "h264_metadata") {
		t.Fatalf("CUDA HEVC args must not use h264_metadata:\n%s", joinedHEVC)
	}
	for _, forbidden := range []string{"-pix_fmt", "-colorspace", "-color_primaries", "-color_trc", "drawtext"} {
		if strings.Contains(joinedHEVC, forbidden) {
			t.Fatalf("CUDA HEVC args must not contain %q:\n%s", forbidden, joinedHEVC)
		}
	}

	// Height-only rung uses w=-2:h=<H>; rung without dimensions only converts format.
	heightOnly := abrRung{Quality: "720p", Width: 0, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	joinedHeightOnly := strings.Join(buildRungMP4CUDAArgs("input.mp4", "out.mp4", heightOnly, encodeRuntimeOpts{
		UseNVENC: true, CUDAPipeline: true, VideoOnly: true,
	}, ""), " ")
	if !strings.Contains(joinedHeightOnly, "-vf scale_cuda=w=-2:h=720:format=yuv420p") {
		t.Fatalf("height-only CUDA args must use w=-2:h=720:\n%s", joinedHeightOnly)
	}

	// Watermarked height-only rung also disables passthrough on trailing scale.
	joinedHeightOnlyWM := strings.Join(buildRungMP4CUDAArgs("input.mp4", "out.mp4", heightOnly, opts, seed), " ")
	if !strings.Contains(joinedHeightOnlyWM, "[wmed]scale_cuda=w=-2:h=720:format=yuv420p:passthrough=0[vout]") {
		t.Fatalf("watermarked height-only CUDA args must disable passthrough:\n%s", joinedHeightOnlyWM)
	}

	noDims := abrRung{Quality: "src", BitrateKbps: 1200, Codec: "h264"}
	joinedNoDims := strings.Join(buildRungMP4CUDAArgs("input.mp4", "out.mp4", noDims, encodeRuntimeOpts{
		UseNVENC: true, CUDAPipeline: true, VideoOnly: true,
	}, ""), " ")
	if !strings.Contains(joinedNoDims, "-vf scale_cuda=format=yuv420p") {
		t.Fatalf("dimensionless CUDA args must only convert format:\n%s", joinedNoDims)
	}
	if strings.Contains(joinedNoDims, "scale_cuda=w=") {
		t.Fatalf("dimensionless CUDA args must not scale:\n%s", joinedNoDims)
	}
}

func TestEncodeShakaIntermediateMP4_ThreeLevelFallback(t *testing.T) {
	rung := abrRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	opts := encodeRuntimeOpts{
		UseNVENC:         true,
		CUDAPipeline:     true,
		Threads:          4,
		GOPFrames:        60,
		VideoOnly:        true,
		WatermarkPNGPath: "watermark.png",
	}

	t.Run("cuda fails then half-GPU NVENC succeeds", func(t *testing.T) {
		encodeDir := t.TempDir()
		outPath := filepath.Join(encodeDir, "720p.mp4")
		var calls []string
		runner := &ffmpegRunner{runInDirFn: func(_ context.Context, _ string, ffmpegArgs ...string) ([]byte, error) {
			if len(calls) > 0 {
				if _, err := os.Stat(outPath); err == nil {
					t.Fatalf("residual output was not cleaned before attempt %d", len(calls)+1)
				}
			}
			joined := strings.Join(ffmpegArgs, " ")
			calls = append(calls, joined)
			_ = os.WriteFile(outPath, []byte("partial"), 0o644)
			if strings.Contains(joined, "-hwaccel cuda") {
				return []byte("cuda failed"), errors.New("cuda pipeline error -40")
			}
			return []byte("ok"), os.WriteFile(outPath, []byte("encoded"), 0o644)
		}}

		if err := encodeShakaIntermediateMP4(context.Background(), runner, VODPipelineConfig{}, encodeDir, outPath, "input.mp4", rung, opts, "seed-fallback"); err != nil {
			t.Fatalf("expected half-GPU NVENC fallback success, got: %v", err)
		}
		if len(calls) != 2 {
			t.Fatalf("expected 2 encode attempts (CUDA -> half-GPU), got %d: %v", len(calls), calls)
		}
		if !strings.Contains(calls[0], "-hwaccel cuda -hwaccel_output_format cuda") ||
			!strings.Contains(calls[0], "scale_cuda=") ||
			!strings.Contains(calls[0], "overlay_cuda") ||
			!strings.Contains(calls[0], "-c:v h264_nvenc") {
			t.Fatalf("first attempt must be full CUDA zero-copy pipeline: %s", calls[0])
		}
		if strings.Contains(calls[1], "-hwaccel") || strings.Contains(calls[1], "scale_cuda") {
			t.Fatalf("second attempt must be half-GPU (CPU decode/filter), got: %s", calls[1])
		}
		if !strings.Contains(calls[1], "-c:v h264_nvenc") || !strings.Contains(calls[1], "drawtext=") {
			t.Fatalf("second attempt must be NVENC with CPU watermark filter, got: %s", calls[1])
		}
	})

	t.Run("cuda and half-GPU NVENC both fail then CPU software succeeds", func(t *testing.T) {
		encodeDir := t.TempDir()
		outPath := filepath.Join(encodeDir, "720p.mp4")
		var calls []string
		runner := &ffmpegRunner{runInDirFn: func(_ context.Context, _ string, ffmpegArgs ...string) ([]byte, error) {
			if len(calls) > 0 {
				if _, err := os.Stat(outPath); err == nil {
					t.Fatalf("residual output was not cleaned before attempt %d", len(calls)+1)
				}
			}
			joined := strings.Join(ffmpegArgs, " ")
			calls = append(calls, joined)
			_ = os.WriteFile(outPath, []byte("partial"), 0o644)
			if strings.Contains(joined, "nvenc") {
				return []byte("nvenc failed"), errors.New("nvenc session unavailable")
			}
			return []byte("ok"), os.WriteFile(outPath, []byte("encoded"), 0o644)
		}}

		if err := encodeShakaIntermediateMP4(context.Background(), runner, VODPipelineConfig{}, encodeDir, outPath, "input.mp4", rung, opts, "seed-fallback"); err != nil {
			t.Fatalf("expected CPU software fallback success, got: %v", err)
		}
		if len(calls) != 3 {
			t.Fatalf("expected 3 encode attempts (CUDA -> NVENC -> CPU), got %d: %v", len(calls), calls)
		}
		if !strings.Contains(calls[0], "-hwaccel cuda") || !strings.Contains(calls[0], "-c:v h264_nvenc") {
			t.Fatalf("first attempt must be full CUDA zero-copy: %s", calls[0])
		}
		if strings.Contains(calls[1], "-hwaccel") || !strings.Contains(calls[1], "-c:v h264_nvenc") {
			t.Fatalf("second attempt must be half-GPU NVENC: %s", calls[1])
		}
		if strings.Contains(calls[2], "nvenc") || strings.Contains(calls[2], "-hwaccel") {
			t.Fatalf("third attempt must be CPU software encoding: %s", calls[2])
		}
		if !strings.Contains(calls[2], "-c:v libx264") || !strings.Contains(calls[2], "-threads 4") {
			t.Fatalf("third attempt must use libx264 with -threads 4: %s", calls[2])
		}
	})
}

func TestParseFFprobeJSON_AudioFields(t *testing.T) {
	payload := []byte(`{
		"format": {"duration": "30.000000"},
		"streams": [
			{"codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080, "avg_frame_rate": "30000/1001"},
			{"codec_type": "audio", "codec_name": "AAC", "sample_rate": "48000", "channels": 2, "bit_rate": "128000"},
			{"codec_type": "audio", "codec_name": "opus", "sample_rate": "44100", "channels": 6, "bit_rate": "64000"}
		]
	}`)
	meta, err := ParseFFprobeJSON(payload)
	if err != nil {
		t.Fatalf("ParseFFprobeJSON failed: %v", err)
	}
	if !meta.HasAudio {
		t.Fatalf("expected HasAudio=true")
	}
	if meta.AudioCodec != "aac" || meta.AudioSampleRate != 48000 || meta.AudioChannels != 2 || meta.AudioBitrateKbps != 128 {
		t.Fatalf("unexpected first audio stream metadata: %+v", meta)
	}
	if meta.ProbeDegraded {
		t.Fatalf("expected non-degraded probe metadata: %+v", meta)
	}
	if meta.Width != 1920 || meta.Height != 1080 || meta.DurationMs != 30000 {
		t.Fatalf("unexpected video metadata: %+v", meta)
	}

	noAudio, err := ParseFFprobeJSON([]byte(`{
		"format": {"duration": "10.0"},
		"streams": [
			{"codec_type": "video", "codec_name": "h264", "width": 1280, "height": 720, "avg_frame_rate": "25/1"}
		]
	}`))
	if err != nil {
		t.Fatalf("ParseFFprobeJSON(no audio) failed: %v", err)
	}
	if noAudio.HasAudio || noAudio.AudioCodec != "" || noAudio.AudioSampleRate != 0 || noAudio.AudioChannels != 0 || noAudio.AudioBitrateKbps != 0 {
		t.Fatalf("expected zero audio metadata without audio stream: %+v", noAudio)
	}
}

func TestCanCopyAudioStreamMatrix(t *testing.T) {
	base := probeMetadata{
		HasAudio:         true,
		AudioCodec:       "aac",
		AudioSampleRate:  48000,
		AudioChannels:    2,
		AudioBitrateKbps: 128,
	}
	tests := []struct {
		name string
		meta probeMetadata
		want bool
	}{
		{name: "aac 48k stereo 128k", meta: base, want: true},
		{name: "aac 48k stereo unknown bitrate", meta: func() probeMetadata { m := base; m.AudioBitrateKbps = 0; return m }(), want: true},
		{name: "aac 48k stereo 320k boundary", meta: func() probeMetadata { m := base; m.AudioBitrateKbps = 320; return m }(), want: true},
		{name: "aac 48k stereo 321k", meta: func() probeMetadata { m := base; m.AudioBitrateKbps = 321; return m }(), want: false},
		{name: "aac 44.1k stereo", meta: func() probeMetadata { m := base; m.AudioSampleRate = 44100; return m }(), want: false},
		{name: "aac 48k mono", meta: func() probeMetadata { m := base; m.AudioChannels = 1; return m }(), want: false},
		{name: "aac 48k 5.1", meta: func() probeMetadata { m := base; m.AudioChannels = 6; return m }(), want: false},
		{name: "opus 48k stereo", meta: func() probeMetadata { m := base; m.AudioCodec = "opus"; return m }(), want: false},
		{name: "ac3 48k stereo", meta: func() probeMetadata { m := base; m.AudioCodec = "ac3"; return m }(), want: false},
		{name: "uppercase AAC", meta: func() probeMetadata { m := base; m.AudioCodec = "AAC"; return m }(), want: true},
		{name: "degraded probe", meta: func() probeMetadata { m := base; m.ProbeDegraded = true; return m }(), want: false},
		{name: "no audio", meta: func() probeMetadata { m := base; m.HasAudio = false; return m }(), want: false},
		{name: "empty codec", meta: func() probeMetadata { m := base; m.AudioCodec = ""; return m }(), want: false},
		{name: "missing sample rate", meta: func() probeMetadata { m := base; m.AudioSampleRate = 0; return m }(), want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := canCopyAudioStream(tc.meta); got != tc.want {
				t.Fatalf("canCopyAudioStream(%+v) = %v, want %v", tc.meta, got, tc.want)
			}
		})
	}
}

func TestBuildAudioMP4ArgsWithMeta(t *testing.T) {
	copyMeta := probeMetadata{
		HasAudio:         true,
		AudioCodec:       "aac",
		AudioSampleRate:  48000,
		AudioChannels:    2,
		AudioBitrateKbps: 128,
	}
	copyArgs := strings.Join(buildAudioMP4ArgsWithMeta("input.mp4", "audio.mp4", copyMeta), " ")
	for _, needle := range []string{
		"-vn -map 0:a:0?",
		"-c:a copy",
		"-avoid_negative_ts make_zero",
		"-movflags +faststart audio.mp4",
	} {
		if !strings.Contains(copyArgs, needle) {
			t.Fatalf("copy audio args missing %q: %s", needle, copyArgs)
		}
	}
	for _, forbidden := range []string{"-c:a aac", "-b:a", "-ar", "-ac"} {
		if strings.Contains(copyArgs, forbidden) {
			t.Fatalf("copy audio args must not contain %q: %s", forbidden, copyArgs)
		}
	}

	reencodeArgs := strings.Join(buildAudioMP4ArgsWithMeta("input.mp4", "audio.mp4", probeMetadata{
		HasAudio: true, AudioCodec: "opus", AudioSampleRate: 48000, AudioChannels: 2,
	}), " ")
	if !strings.Contains(reencodeArgs, "-c:a aac -b:a 128k -ar 48000 -ac 2") {
		t.Fatalf("non-copy audio args must re-encode AAC 128k 48k stereo: %s", reencodeArgs)
	}
	if strings.Contains(reencodeArgs, "-c:a copy") {
		t.Fatalf("non-copy audio args must not contain -c:a copy: %s", reencodeArgs)
	}
}

func TestEncodeShakaAudioMP4WithMeta_CopyFailureFallsBackToReencode(t *testing.T) {
	copyMeta := probeMetadata{
		HasAudio:         true,
		AudioCodec:       "aac",
		AudioSampleRate:  48000,
		AudioChannels:    2,
		AudioBitrateKbps: 192,
	}

	t.Run("copy fails then AAC re-encode succeeds", func(t *testing.T) {
		encodeDir := t.TempDir()
		outPath := filepath.Join(encodeDir, "audio.mp4")
		var calls []string
		runner := &ffmpegRunner{runInDirFn: func(_ context.Context, _ string, ffmpegArgs ...string) ([]byte, error) {
			if len(calls) > 0 {
				if _, err := os.Stat(outPath); err == nil {
					t.Fatalf("residual audio output was not cleaned before fallback")
				}
			}
			joined := strings.Join(ffmpegArgs, " ")
			calls = append(calls, joined)
			_ = os.WriteFile(outPath, []byte("partial"), 0o644)
			if strings.Contains(joined, "-c:a copy") {
				return []byte("copy failed"), errors.New("stream copy failed")
			}
			return []byte("ok"), os.WriteFile(outPath, []byte("aac"), 0o644)
		}}

		if err := encodeShakaAudioMP4WithMeta(context.Background(), runner, VODPipelineConfig{}, encodeDir, outPath, "input.mp4", copyMeta); err != nil {
			t.Fatalf("expected AAC re-encode fallback success, got: %v", err)
		}
		if len(calls) != 2 {
			t.Fatalf("expected 2 audio attempts (copy -> re-encode), got %d: %v", len(calls), calls)
		}
		if !strings.Contains(calls[0], "-c:a copy") {
			t.Fatalf("first audio attempt must use -c:a copy: %s", calls[0])
		}
		if !strings.Contains(calls[1], "-c:a aac -b:a 128k -ar 48000 -ac 2") || strings.Contains(calls[1], "-c:a copy") {
			t.Fatalf("second audio attempt must re-encode AAC: %s", calls[1])
		}
	})

	t.Run("copy succeeds without fallback", func(t *testing.T) {
		encodeDir := t.TempDir()
		outPath := filepath.Join(encodeDir, "audio.mp4")
		var calls []string
		runner := &ffmpegRunner{runInDirFn: func(_ context.Context, _ string, ffmpegArgs ...string) ([]byte, error) {
			joined := strings.Join(ffmpegArgs, " ")
			calls = append(calls, joined)
			return []byte("ok"), os.WriteFile(outPath, []byte("aac"), 0o644)
		}}
		if err := encodeShakaAudioMP4WithMeta(context.Background(), runner, VODPipelineConfig{}, encodeDir, outPath, "input.mp4", copyMeta); err != nil {
			t.Fatalf("copy success path failed: %v", err)
		}
		if len(calls) != 1 || !strings.Contains(calls[0], "-c:a copy") {
			t.Fatalf("expected single -c:a copy attempt, got: %v", calls)
		}
	})

	t.Run("reencode failure does not retry", func(t *testing.T) {
		encodeDir := t.TempDir()
		outPath := filepath.Join(encodeDir, "audio.mp4")
		var calls []string
		runner := &ffmpegRunner{runInDirFn: func(_ context.Context, _ string, ffmpegArgs ...string) ([]byte, error) {
			calls = append(calls, strings.Join(ffmpegArgs, " "))
			_ = os.WriteFile(outPath, []byte("partial"), 0o644)
			return []byte("failed"), errors.New("encode failed")
		}}
		err := encodeShakaAudioMP4WithMeta(context.Background(), runner, VODPipelineConfig{}, encodeDir, outPath, "input.mp4", probeMetadata{
			HasAudio: true, AudioCodec: "opus", AudioSampleRate: 48000, AudioChannels: 2,
		})
		if err == nil {
			t.Fatalf("expected re-encode failure")
		}
		if len(calls) != 1 {
			t.Fatalf("non-copy failure must not retry, got %d calls: %v", len(calls), calls)
		}
		if _, statErr := os.Stat(outPath); statErr == nil {
			t.Fatalf("partial audio output must be cleaned on failure")
		}
	})
}
