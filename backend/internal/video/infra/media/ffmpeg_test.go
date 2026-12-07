package media

import (
	"slices"
	"strings"
	"testing"

	"github.com/example/media-platform/internal/video/config"
)

func TestHLSVersionedPrefix(t *testing.T) {
	if got := HLSVersionedPrefix(42, 0); got != "video/hls/42" {
		t.Fatalf("HLSVersionedPrefix(42, 0) = %q, want video/hls/42", got)
	}
	if got := HLSVersionedPrefix(42, 108); got != "video/hls/42/108" {
		t.Fatalf("HLSVersionedPrefix(42, 108) = %q, want video/hls/42/108", got)
	}
}

func TestParseSourceInfo(t *testing.T) {
	stderr := `
  Duration: 00:01:23.45, start: 0.000000, bitrate: 1500 kb/s
    Stream #0:0(und): Video: h264 (High), yuv420p, 1920x1080, 1400 kb/s, 25 fps, 25 tbr
    Stream #0:1(und): Audio: aac (LC), 48000 Hz, stereo, fltp, 128 kb/s
`
	info, err := parseSourceInfo(stderr)
	if err != nil {
		t.Fatalf("parseSourceInfo error: %v", err)
	}
	if info.DurationSec < 83.4 || info.DurationSec > 83.5 {
		t.Fatalf("DurationSec = %v, want ~83.45", info.DurationSec)
	}
	if info.FPS != 25 {
		t.Fatalf("FPS = %v, want 25", info.FPS)
	}
	if !info.HasAudio {
		t.Fatal("HasAudio = false, want true")
	}

	noAudioStderr := `
  Duration: 00:00:10.00, start: 0.000000, bitrate: 800 kb/s
    Stream #0:0: Video: h264, yuv420p, 1280x720, 60 fps
`
	infoNoAudio, err := parseSourceInfo(noAudioStderr)
	if err != nil {
		t.Fatalf("parseSourceInfo no audio error: %v", err)
	}
	if infoNoAudio.HasAudio {
		t.Fatal("HasAudio = true, want false")
	}
	if infoNoAudio.FPS != 60 {
		t.Fatalf("FPS = %v, want 60", infoNoAudio.FPS)
	}
}

func TestBuildABRArgs_WithAudioAndStrictGOP(t *testing.T) {
	cfg := config.Transcoder{
		SegmentSeconds: 4,
		GOPSeconds:     2,
		Preset:         "veryfast",
	}
	info := sourceInfo{DurationSec: 30, FPS: 25, HasAudio: true}

	args := buildABRArgs("/tmp/source.mp4", info, cfg, DefaultProfiles)
	joined := strings.Join(args, " ")

	if !strings.Contains(joined, "[0:v]split=3[v0][v1][v2]") {
		t.Fatalf("expected single-decode split=3 in filter_complex, got: %s", joined)
	}
	// 25fps * 2s GOP = 50 frames
	for _, want := range []string{
		"-g:v:0 50", "-keyint_min:v:0 50", "-sc_threshold:v:0 0", "-force_key_frames:v:0 expr:gte(t,n_forced*2)",
		"-g:v:1 50", "-g:v:2 50",
		"-hls_time 4",
		"-hls_flags independent_segments",
		"-master_pl_name master.m3u8",
		"-var_stream_map v:0,a:0,name:360p v:1,a:1,name:720p v:2,a:2,name:1080p",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in ffmpeg args, got: %s", want, joined)
		}
	}
}

func TestBuildABRArgs_NoAudioOmitsAudioMapping(t *testing.T) {
	cfg := config.Transcoder{}
	info := sourceInfo{DurationSec: 12, FPS: 0, HasAudio: false}

	args := buildABRArgs("/tmp/silent.mp4", info, cfg, DefaultProfiles)
	joined := strings.Join(args, " ")

	if slices.Contains(args, "0:a:0") {
		t.Fatalf("did not expect audio mapping 0:a:0 when HasAudio=false: %s", joined)
	}
	if !strings.Contains(joined, "-var_stream_map v:0,name:360p v:1,name:720p v:2,name:1080p") {
		t.Fatalf("expected video-only var_stream_map, got: %s", joined)
	}
	// default 30fps * 2s = 60
	if !strings.Contains(joined, "-g:v:0 60") {
		t.Fatalf("expected default 60-frame GOP, got: %s", joined)
	}
}
