package data

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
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
		CodecType    string `json:"codec_type"`
		CodecName    string `json:"codec_name"`
		Width        int32  `json:"width"`
		Height       int32  `json:"height"`
		AvgFrameRate string `json:"avg_frame_rate"`
		RFrameRate   string `json:"r_frame_rate"`
		Duration     string `json:"duration"`
		SampleRate   string `json:"sample_rate"`
		Channels     int    `json:"channels"`
		BitRate      string `json:"bit_rate"`
	} `json:"streams"`
}

// BuildProbeArgs returns the canonical ffprobe JSON probe arguments used by the
// production VOD pipeline.
func BuildProbeArgs(inputPath string) []string {
	return []string{
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		inputPath,
	}
}

func parseFFprobeFrameRate(raw string) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0/0" {
		return 0
	}
	if idx := strings.IndexByte(raw, '/'); idx >= 0 {
		num, numErr := strconv.ParseFloat(strings.TrimSpace(raw[:idx]), 64)
		den, denErr := strconv.ParseFloat(strings.TrimSpace(raw[idx+1:]), 64)
		if numErr != nil || denErr != nil || den <= 0 || num <= 0 {
			return 0
		}
		return num / den
	}
	parsed, err := strconv.ParseFloat(raw, 64)
	if err != nil || parsed <= 0 {
		return 0
	}
	return parsed
}

// ParseFFprobeJSON parses `ffprobe -print_format json -show_format -show_streams`
// output into probeMetadata. Missing real duration or resolution marks
// ProbeDegraded=true instead of silently fabricating values.
func ParseFFprobeJSON(data []byte) (probeMetadata, error) {
	var parsed ffprobeJSON
	if err := json.Unmarshal(data, &parsed); err != nil {
		return probeMetadata{ProbeDegraded: true}, fmt.Errorf("parse ffprobe json: %w", err)
	}
	var meta probeMetadata
	if sec, err := strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64); err == nil && sec > 0 {
		meta.DurationMs = int64(sec * 1000)
	}
	foundVideo := false
	foundAudio := false
	for _, st := range parsed.Streams {
		switch strings.ToLower(strings.TrimSpace(st.CodecType)) {
		case "video":
			if foundVideo {
				continue
			}
			foundVideo = true
			meta.Width = st.Width
			meta.Height = st.Height
			meta.Codec = strings.ToLower(strings.TrimSpace(st.CodecName))
			meta.FrameRate = parseFFprobeFrameRate(st.AvgFrameRate)
			if meta.FrameRate <= 0 {
				meta.FrameRate = parseFFprobeFrameRate(st.RFrameRate)
			}
			if meta.DurationMs <= 0 {
				if sec, err := strconv.ParseFloat(strings.TrimSpace(st.Duration), 64); err == nil && sec > 0 {
					meta.DurationMs = int64(sec * 1000)
				}
			}
		case "audio":
			if foundAudio {
				continue
			}
			foundAudio = true
			meta.HasAudio = true
			meta.AudioCodec = strings.ToLower(strings.TrimSpace(st.CodecName))
			if sampleRate, err := strconv.Atoi(strings.TrimSpace(st.SampleRate)); err == nil && sampleRate > 0 {
				meta.AudioSampleRate = sampleRate
			}
			if st.Channels > 0 {
				meta.AudioChannels = st.Channels
			}
			if bitRate, err := strconv.ParseInt(strings.TrimSpace(st.BitRate), 10, 64); err == nil && bitRate > 0 {
				meta.AudioBitrateKbps = int((bitRate + 500) / 1000)
			}
		}
	}
	meta.ProbeDegraded = meta.DurationMs <= 0 || meta.Width <= 0 || meta.Height <= 0
	return meta, nil
}

func (r *ExecMediaRunner) Probe(ctx context.Context, inputPath string) (biz.ProbeInfo, error) {
	cmd := exec.CommandContext(ctx, r.FFprobeBin,
		BuildProbeArgs(inputPath)...,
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
	return BuildPackagerArgsWithClearKey(inputMP4s, outDir, enableDRM, keyIDHex, contentKeyHex, false)
}

// BuildPackagerArgsWithClearKey builds Shaka Packager arguments generating
// unified CMAF for DASH and HLS, optionally adding the W3C Common System
// protection system (required for local EME ClearKey playback).
func BuildPackagerArgsWithClearKey(inputMP4s []string, outDir string, enableDRM bool, keyIDHex, contentKeyHex string, enableClearKey bool) ([]string, string, string) {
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
		"--generate_static_live_mpd",
		"--segment_duration", "6",
		"--mpd_output", dashPath,
		"--hls_master_playlist_output", hlsPath,
	)

	if enableDRM && keyIDHex != "" && contentKeyHex != "" {
		protectionSystems := "Widevine,FairPlay"
		if enableClearKey {
			protectionSystems = "Widevine,FairPlay,Common"
		}
		args = append(args,
			"--enable_raw_key_encryption",
			"--protection_scheme", "cbcs",
			"--clear_lead", "0",
			"--hls_key_uri", fmt.Sprintf("skd://%s", strings.ToLower(keyIDHex)),
			"--keys", fmt.Sprintf("label=:key_id=%s:key=%s", strings.ToLower(keyIDHex), strings.ToLower(contentKeyHex)),
			"--protection_systems", protectionSystems,
		)
	}
	return args, dashPath, hlsPath
}

// BuildPackagerArgsSeparated builds Shaka Packager arguments where each video
// rendition is packaged as a video-only stream and at most one dedicated audio
// rendition is packaged when audioMP4 is non-empty.
func BuildPackagerArgsSeparated(videoMP4s []string, audioMP4 string, outDir string, enableDRM bool, keyIDHex, contentKeyHex string, enableClearKey bool) ([]string, string, string) {
	cmafDir := filepath.Join(outDir, "cmaf")
	dashPath := filepath.Join(cmafDir, "manifest.mpd")
	hlsPath := filepath.Join(cmafDir, "master.m3u8")

	var args []string
	for i, mp4 := range videoMP4s {
		vSeg := filepath.Join(cmafDir, fmt.Sprintf("v%d_$Number$.m4s", i))
		vInit := filepath.Join(cmafDir, fmt.Sprintf("v%d_init.mp4", i))
		vPlaylist := fmt.Sprintf("v%d.m3u8", i)
		args = append(args, fmt.Sprintf("in=%s,stream=video,init_segment=%s,segment_template=%s,playlist_name=%s",
			mp4, vInit, vSeg, vPlaylist))
	}
	if strings.TrimSpace(audioMP4) != "" {
		aSeg := filepath.Join(cmafDir, "a0_$Number$.m4s")
		aInit := filepath.Join(cmafDir, "a0_init.mp4")
		args = append(args, fmt.Sprintf("in=%s,stream=audio,init_segment=%s,segment_template=%s,playlist_name=a0.m3u8,hls_group_id=audio,hls_name=default",
			audioMP4, aInit, aSeg))
	}

	args = append(args,
		"--generate_static_live_mpd",
		"--segment_duration", "6",
		"--mpd_output", dashPath,
		"--hls_master_playlist_output", hlsPath,
	)

	if enableDRM && keyIDHex != "" && contentKeyHex != "" {
		protectionSystems := "Widevine,FairPlay"
		if enableClearKey {
			protectionSystems = "Widevine,FairPlay,Common"
		}
		args = append(args,
			"--enable_raw_key_encryption",
			"--protection_scheme", "cbcs",
			"--clear_lead", "0",
			"--hls_key_uri", fmt.Sprintf("skd://%s", strings.ToLower(keyIDHex)),
			"--keys", fmt.Sprintf("label=:key_id=%s:key=%s", strings.ToLower(keyIDHex), strings.ToLower(contentKeyHex)),
			"--protection_systems", protectionSystems,
		)
	}
	return args, dashPath, hlsPath
}

// InjectClearKeyHLSKeyTags scans the Shaka-generated CMAF media playlists
// (excluding master.m3u8) and idempotently adds a standard W3C ClearKey
// #EXT-X-KEY tag after every SAMPLE-AES key line.
func InjectClearKeyHLSKeyTags(cmafDir, keyIDHex string) error {
	cmafDir = strings.TrimSpace(cmafDir)
	if cmafDir == "" {
		return fmt.Errorf("clearkey hls injection: cmaf dir is required")
	}
	keyIDHex = strings.TrimSpace(keyIDHex)
	keyIDHex = strings.TrimPrefix(strings.TrimPrefix(keyIDHex, "0x"), "0X")
	keyIDHex = strings.ToLower(keyIDHex)
	if !isHex32Bytes(keyIDHex) {
		return fmt.Errorf("clearkey hls injection: key_id must be a 16-byte hex string")
	}
	info, err := os.Stat(cmafDir)
	if err != nil {
		return fmt.Errorf("clearkey hls injection: stat cmaf dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("clearkey hls injection: %s is not a directory", cmafDir)
	}
	clearKeyTag := fmt.Sprintf(
		`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="clearkey://%s",KEYID=0x%s,KEYFORMAT="org.w3.clearkey",KEYFORMATVERSIONS="1"`,
		keyIDHex, keyIDHex,
	)
	return filepath.WalkDir(cmafDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".m3u8") {
			return nil
		}
		if strings.EqualFold(entry.Name(), "master.m3u8") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("clearkey hls injection: read %s: %w", path, err)
		}
		content := string(data)
		if !strings.Contains(content, "#EXT-X-KEY:METHOD=SAMPLE-AES") {
			return nil
		}
		hasClearKey := strings.Contains(content, `KEYFORMAT="org.w3.clearkey"`)
		hasIdentity := strings.Contains(content, `KEYFORMAT="identity"`)
		if hasClearKey && !hasIdentity {
			return nil
		}
		lines := strings.Split(content, "\n")
		filtered := make([]string, 0, len(lines)+1)
		lastKeyIdx := -1
		usesCRLF := false
		removedIdentity := false
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#EXT-X-KEY:") && strings.Contains(trimmed, `KEYFORMAT="identity"`) {
				// Shaka Packager emits KEYFORMAT="identity" with URI="skd://..." when
				// Common protection system is enabled. hls.js tries to XHR-fetch
				// identity key URIs directly and fails with keyLoadError on skd://.
				removedIdentity = true
				continue
			}
			if strings.HasPrefix(trimmed, "#EXT-X-KEY:") && strings.Contains(trimmed, "METHOD=SAMPLE-AES") {
				lastKeyIdx = len(filtered)
				if strings.HasSuffix(line, "\r") {
					usesCRLF = true
				}
			}
			filtered = append(filtered, line)
		}
		changed := removedIdentity
		if !hasClearKey && lastKeyIdx >= 0 {
			tagLine := clearKeyTag
			if usesCRLF {
				tagLine += "\r"
			}
			injected := make([]string, 0, len(filtered)+1)
			injected = append(injected, filtered[:lastKeyIdx+1]...)
			injected = append(injected, tagLine)
			injected = append(injected, filtered[lastKeyIdx+1:]...)
			filtered = injected
			changed = true
		}
		if !changed {
			return nil
		}
		perm := fs.FileMode(0o644)
		if stat, statErr := entry.Info(); statErr == nil {
			perm = stat.Mode().Perm()
		}
		if err := os.WriteFile(path, []byte(strings.Join(filtered, "\n")), perm); err != nil {
			return fmt.Errorf("clearkey hls injection: write %s: %w", path, err)
		}
		return nil
	})
}

// DeriveProductionDRMKeys deterministically derives 16-byte hex key material
// from videoID using the same domain-separated SHA-256 derivation as the
// drm-license LocalKMSClient so packaged CBCS streams and /license responses
// agree on key_id/content_key.
func DeriveProductionDRMKeys(videoID string) (keyIDHex, contentKeyHex string) {
	keyID := sha256.Sum256([]byte("drm-key-id:" + videoID))
	contentKey := sha256.Sum256([]byte("drm-content-key:" + videoID))
	return hex.EncodeToString(keyID[:16]), hex.EncodeToString(contentKey[:16])
}

func isHex32Bytes(v string) bool {
	v = strings.TrimSpace(v)
	if len(v) != 32 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

// BuildProductionPackagerArgs builds Shaka Packager arguments for the production
// VOD pipeline, enforcing fail-closed key material when DRM is enabled. When
// enableDRM is true and keys are omitted they are derived deterministically
// from videoID (matching drm-license's LocalKMSClient).
func BuildProductionPackagerArgs(inputMP4s []string, outDir string, enableDRM bool, videoID, keyIDHex, contentKeyHex string) ([]string, string, string, error) {
	keyIDHex = strings.TrimSpace(keyIDHex)
	contentKeyHex = strings.TrimSpace(contentKeyHex)
	if enableDRM {
		if keyIDHex == "" || contentKeyHex == "" {
			derivedKeyID, derivedContentKey := DeriveProductionDRMKeys(strings.TrimSpace(videoID))
			if keyIDHex == "" {
				keyIDHex = derivedKeyID
			}
			if contentKeyHex == "" {
				contentKeyHex = derivedContentKey
			}
		}
		if !isHex32Bytes(keyIDHex) || !isHex32Bytes(contentKeyHex) {
			return nil, "", "", fmt.Errorf("shaka packager: drm key_id and content_key must be 16-byte hex strings")
		}
	}
	args, dashPath, hlsPath := BuildPackagerArgs(inputMP4s, outDir, enableDRM, keyIDHex, contentKeyHex)
	return args, dashPath, hlsPath, nil
}

// BuildProductionPackagerArgsWithClearKey builds production Shaka Packager
// arguments with an explicit ClearKey switch. When enableClearKey is true the
// W3C Common protection system is added so init.mp4/manifest.mpd carry the
// standard Common System v1 PSSH.
func BuildProductionPackagerArgsWithClearKey(inputMP4s []string, outDir string, enableDRM bool, videoID, keyIDHex, contentKeyHex string, enableClearKey bool) ([]string, string, string, error) {
	keyIDHex = strings.TrimSpace(keyIDHex)
	contentKeyHex = strings.TrimSpace(contentKeyHex)
	if enableDRM {
		if keyIDHex == "" || contentKeyHex == "" {
			derivedKeyID, derivedContentKey := DeriveProductionDRMKeys(strings.TrimSpace(videoID))
			if keyIDHex == "" {
				keyIDHex = derivedKeyID
			}
			if contentKeyHex == "" {
				contentKeyHex = derivedContentKey
			}
		}
		if !isHex32Bytes(keyIDHex) || !isHex32Bytes(contentKeyHex) {
			return nil, "", "", fmt.Errorf("shaka packager: drm key_id and content_key must be 16-byte hex strings")
		}
	}
	args, dashPath, hlsPath := BuildPackagerArgsWithClearKey(inputMP4s, outDir, enableDRM, keyIDHex, contentKeyHex, enableClearKey)
	return args, dashPath, hlsPath, nil
}

// BuildProductionPackagerArgsSeparated builds production Shaka Packager
// arguments for separated video-only renditions plus an optional single audio
// rendition. DRM key material is derived deterministically when omitted.
func BuildProductionPackagerArgsSeparated(videoMP4s []string, audioMP4 string, outDir string, enableDRM bool, videoID, keyIDHex, contentKeyHex string, enableClearKey bool) ([]string, string, string, error) {
	keyIDHex = strings.TrimSpace(keyIDHex)
	contentKeyHex = strings.TrimSpace(contentKeyHex)
	if enableDRM {
		if keyIDHex == "" || contentKeyHex == "" {
			derivedKeyID, derivedContentKey := DeriveProductionDRMKeys(strings.TrimSpace(videoID))
			if keyIDHex == "" {
				keyIDHex = derivedKeyID
			}
			if contentKeyHex == "" {
				contentKeyHex = derivedContentKey
			}
		}
		if !isHex32Bytes(keyIDHex) || !isHex32Bytes(contentKeyHex) {
			return nil, "", "", fmt.Errorf("shaka packager: drm key_id and content_key must be 16-byte hex strings")
		}
	}
	args, dashPath, hlsPath := BuildPackagerArgsSeparated(videoMP4s, audioMP4, outDir, enableDRM, keyIDHex, contentKeyHex, enableClearKey)
	return args, dashPath, hlsPath, nil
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
