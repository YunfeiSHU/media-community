package data

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
)

// ExecMediaRunner invokes local ffprobe, ffmpeg, and Shaka packager binaries.
type ExecMediaRunner struct {
	FFprobeBin  string
	FFmpegBin   string
	PackagerBin string
	runCommand  func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// NewExecMediaRunner constructs an ExecMediaRunner using PATH defaults.
func NewExecMediaRunner() *ExecMediaRunner {
	return &ExecMediaRunner{
		FFprobeBin:  "ffprobe",
		FFmpegBin:   "ffmpeg",
		PackagerBin: "packager",
	}
}

type ffprobeJSON struct {
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		CodecType string `json:"codec_type"`
		CodecName string `json:"codec_name"`
		Width     int32  `json:"width"`
		Height    int32  `json:"height"`
	} `json:"streams"`
}

func (r *ExecMediaRunner) Probe(ctx context.Context, inputPath string) (biz.ProbeInfo, error) {
	cmd := exec.CommandContext(ctx, r.FFprobeBin,
		"-v", "quiet", "-print_format", "json", "-show_format", "-show_streams", inputPath,
	)
	out, err := cmd.Output()
	if err != nil {
		return biz.ProbeInfo{}, fmt.Errorf("ffprobe failed: %w", err)
	}
	var parsed ffprobeJSON
	if err := json.Unmarshal(out, &parsed); err != nil {
		return biz.ProbeInfo{}, fmt.Errorf("parse ffprobe json: %w", err)
	}
	var info biz.ProbeInfo
	if sec, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil {
		info.DurationMs = int64(sec * 1000)
	}
	for _, st := range parsed.Streams {
		switch st.CodecType {
		case "video":
			info.Width = st.Width
			info.Height = st.Height
			info.VideoCodec = st.CodecName
		case "audio":
			info.HasAudio = true
		}
	}
	return info, nil
}

// BuildTranscodeArgs produces deterministic FFmpeg CLI arguments including optional watermark filter.
// It remains backward compatible with software encoding unless spec.UseNVENC is enabled.
func BuildTranscodeArgs(inputPath, outMP4 string, spec biz.ProfileSpec, watermarkSeed string) []string {
	return BuildTranscodeArgsWithOptions(inputPath, outMP4, spec, watermarkSeed, spec.UseNVENC)
}

// BuildTranscodeArgsWithOptions produces FFmpeg CLI arguments and optionally selects
// NVIDIA NVENC hardware encoders (h264_nvenc / hevc_nvenc with -preset p4).
func BuildTranscodeArgsWithOptions(inputPath, outMP4 string, spec biz.ProfileSpec, watermarkSeed string, useNVENC bool) []string {
	vcodec := "libx264"
	if spec.Codec == commonv1.VideoCodec_VIDEO_CODEC_H265 {
		vcodec = "libx265"
	}
	if useNVENC {
		if spec.Codec == commonv1.VideoCodec_VIDEO_CODEC_H265 {
			vcodec = "hevc_nvenc"
		} else {
			vcodec = "h264_nvenc"
		}
	}
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2",
		spec.Width, spec.Height, spec.Width, spec.Height)
	watermarkTag := ""
	if watermarkSeed != "" {
		// Canonical CRC32-protected forensic tag embedded in pixels + MP4 metadata
		// so downstream systems can extract and verify the attribution source.
		watermarkTag = biz.EncodeForensicTag(watermarkSeed, biz.DefaultForensicBatchID)
		if filter := biz.BuildBlindWatermarkFilter(watermarkTag); filter != "" {
			vf += "," + filter
		}
	}
	args := []string{
		"-y", "-i", inputPath,
		"-vf", vf,
		"-c:v", vcodec,
	}
	if useNVENC {
		args = append(args, "-preset", "p4")
	}
	args = append(args,
		"-b:v", fmt.Sprintf("%dk", spec.BitrateKbps),
		"-g", "48", "-keyint_min", "48", "-sc_threshold", "0",
		"-c:a", "aac", "-b:a", "128k",
	)
	if watermarkTag != "" {
		args = append(args, "-metadata", "comment=wm:"+watermarkTag)
	}
	args = append(args, "-movflags", "+faststart", outMP4)
	return args
}

func (r *ExecMediaRunner) execCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	if r.runCommand != nil {
		return r.runCommand(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (r *ExecMediaRunner) TranscodeProfile(ctx context.Context, inputPath, outMP4 string, spec biz.ProfileSpec, watermarkSeed string) error {
	args := BuildTranscodeArgsWithOptions(inputPath, outMP4, spec, watermarkSeed, spec.UseNVENC)
	out, err := r.execCommand(ctx, r.FFmpegBin, args...)
	if err == nil {
		return nil
	}
	if !spec.UseNVENC {
		return fmt.Errorf("ffmpeg transcode %s failed: %w: %s", spec.Quality, err, string(out))
	}
	// No GPU or NVENC session unavailable: gracefully fall back to software encoding.
	fallbackArgs := BuildTranscodeArgsWithOptions(inputPath, outMP4, spec, watermarkSeed, false)
	fallbackOut, fallbackErr := r.execCommand(ctx, r.FFmpegBin, fallbackArgs...)
	if fallbackErr != nil {
		return fmt.Errorf("ffmpeg transcode %s failed with NVENC (%v) and software fallback: %w: %s",
			spec.Quality, err, fallbackErr, string(fallbackOut))
	}
	return nil
}

func (r *ExecMediaRunner) ExtractCoverAndSprite(ctx context.Context, inputPath, coverOut, spriteOut string) error {
	coverCmd := exec.CommandContext(ctx, r.FFmpegBin,
		"-y", "-i", inputPath, "-frames:v", "1", "-q:v", "2", coverOut,
	)
	if out, err := coverCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg cover failed: %w: %s", err, string(out))
	}
	spriteCmd := exec.CommandContext(ctx, r.FFmpegBin,
		"-y", "-i", inputPath, "-vf", "fps=1,scale=160:90,tile=5x1", "-frames:v", "1", "-update", "1", spriteOut,
	)
	if out, err := spriteCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg sprite failed: %w: %s", err, string(out))
	}
	return nil
}

// BuildPackagerArgs builds Shaka Packager arguments generating unified CMAF (.m4s) for both DASH and HLS.
func BuildPackagerArgs(inputMP4s []string, outDir string, enableDRM bool, keyIDHex, contentKeyHex string) ([]string, string, string) {
	cmafDir := filepath.Join(outDir, "cmaf")
	dashPath := filepath.Join(cmafDir, "manifest.mpd")
	hlsPath := filepath.Join(cmafDir, "master.m3u8")

	var args []string
	for i, mp4 := range inputMP4s {
		vSeg := filepath.Join(cmafDir, fmt.Sprintf("v%d_$Number$.m4s", i))
		vInit := filepath.Join(cmafDir, fmt.Sprintf("v%d_init.mp4", i))
		vPlaylist := fmt.Sprintf("v%d.m3u8", i)
		args = append(args, fmt.Sprintf("in=%s,stream=video,init_segment=%s,segment_template=%s,playlist_name=%s",
			mp4, vInit, vSeg, vPlaylist))
		if i == 0 {
			aSeg := filepath.Join(cmafDir, "a0_$Number$.m4s")
			aInit := filepath.Join(cmafDir, "a0_init.mp4")
			args = append(args, fmt.Sprintf("in=%s,stream=audio,init_segment=%s,segment_template=%s,playlist_name=a0.m3u8,hls_group_id=audio,hls_name=default",
				mp4, aInit, aSeg))
		}
	}

	args = append(args,
		"--segment_duration", "2",
		"--mpd_output", dashPath,
		"--hls_master_playlist_output", hlsPath,
	)

	if enableDRM && keyIDHex != "" && contentKeyHex != "" {
		args = append(args,
			"--enable_raw_key_encryption",
			"--protection_scheme", "cbcs",
			"--clear_lead", "0",
			"--hls_key_uri", fmt.Sprintf("skd://%s", strings.ToLower(keyIDHex)),
			"--keys", fmt.Sprintf("label=:key_id=%s:key=%s", strings.ToLower(keyIDHex), strings.ToLower(contentKeyHex)),
			"--protection_systems", "Widevine,FairPlay",
		)
	}
	return args, dashPath, hlsPath
}

func (r *ExecMediaRunner) PackageCMAF(ctx context.Context, inputMP4s []string, outDir string, enableDRM bool, keyIDHex, contentKeyHex string) (string, string, error) {
	cmafDir := filepath.Join(outDir, "cmaf")
	if err := os.MkdirAll(cmafDir, 0o755); err != nil {
		return "", "", err
	}
	args, dashPath, hlsPath := BuildPackagerArgs(inputMP4s, outDir, enableDRM, keyIDHex, contentKeyHex)
	cmd := exec.CommandContext(ctx, r.PackagerBin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("shaka packager failed: %w: %s", err, string(out))
	}
	return dashPath, hlsPath, nil
}

// MemoryResultReporter records callbacks in-memory for local runs and testing.
type MemoryResultReporter struct {
	Results []*vodv1.UpdateTranscodeResultRequest
}

func (m *MemoryResultReporter) ReportTranscodeResult(_ context.Context, req *vodv1.UpdateTranscodeResultRequest) error {
	m.Results = append(m.Results, req)
	return nil
}
