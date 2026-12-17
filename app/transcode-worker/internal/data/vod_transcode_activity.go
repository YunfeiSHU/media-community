package data

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// VodTranscodeActivity executes the real MinIO + FFmpeg + gRPC callback pipeline.
type VodTranscodeActivity struct {
	cfg VODPipelineConfig
	s3  *S3MinioClient
}

// NewVodTranscodeActivity constructs an activity from environment configuration.
func NewVodTranscodeActivity() *VodTranscodeActivity {
	return NewVodTranscodeActivityWithConfig(LoadVODPipelineConfigFromEnv())
}

// NewVodTranscodeActivityWithConfig constructs an activity with explicit config.
func NewVodTranscodeActivityWithConfig(cfg VODPipelineConfig) *VodTranscodeActivity {
	return &VodTranscodeActivity{cfg: cfg, s3: NewS3MinioClient(cfg)}
}

// vodPipelineResult captures probe metadata and uploaded object paths.
type vodPipelineResult struct {
	DurationMs       int64
	Width            int32
	Height           int32
	Codec            string
	CoverPath        string
	SpritePath       string
	HlsManifestPath  string
	DashManifestPath string
}

// Execute is the Temporal activity entrypoint for VodTranscodeWorkflow.
func (a *VodTranscodeActivity) Execute(ctx context.Context, input biz.VodTranscodeInput) error {
	if a == nil {
		return fmt.Errorf("vod transcode activity is nil")
	}
	if strings.TrimSpace(input.VideoID) == "" || strings.TrimSpace(input.RawObjectKey) == "" {
		return fmt.Errorf("vod transcode: video_id and raw_object_key are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := a.runPipeline(ctx, input)
	if err != nil {
		a.reportFailure(ctx, input.VideoID, err)
		return err
	}
	return a.reportSuccess(ctx, input, result)
}

func (a *VodTranscodeActivity) runPipeline(ctx context.Context, input biz.VodTranscodeInput) (*vodPipelineResult, error) {
	cfg := a.cfg
	if a.s3 == nil {
		a.s3 = NewS3MinioClient(cfg)
	}
	workDir, err := os.MkdirTemp("", "vod-worker-"+sanitizeID(input.VideoID)+"-")
	if err != nil {
		return nil, fmt.Errorf("vod transcode: create workdir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	ext := filepath.Ext(strings.TrimSpace(input.RawObjectKey))
	if ext == "" {
		ext = ".mp4"
	}
	rawKey := strings.TrimLeft(strings.TrimSpace(input.RawObjectKey), "/")
	inputHost := filepath.Join(workDir, "input"+ext)
	if err := a.s3.DownloadToFile(ctx, cfg.RawBucket, rawKey, inputHost); err != nil {
		return nil, fmt.Errorf("vod transcode: download raw object: %w", err)
	}

	runner := &ffmpegRunner{cfg: cfg}
	var (
		ffmpegInput  string
		ffmpegOut    func(name string) string
		outHostDir   string
		containerDir string
	)
	if cfg.UseDocker {
		containerDir = "/tmp/vod_" + sanitizeID(input.VideoID) + "_" + randomHex(4)
		if err := prepareDockerWorkdir(ctx, cfg.DockerContainer, workDir, containerDir, inputHost, "input"+ext); err != nil {
			return nil, fmt.Errorf("vod transcode: prepare docker workdir: %w", err)
		}
		ffmpegInput = path.Join(containerDir, "input"+ext)
		ffmpegOut = func(name string) string { return path.Join(containerDir, name) }
		outHostDir = filepath.Join(workDir, "out")
	} else {
		outHostDir = filepath.Join(workDir, "out")
		if err := os.MkdirAll(outHostDir, 0o755); err != nil {
			return nil, fmt.Errorf("vod transcode: mkdir output dir: %w", err)
		}
		ffmpegInput = inputHost
		ffmpegOut = func(name string) string { return filepath.Join(outHostDir, name) }
	}

	// 1. Probe duration, resolution and video codec.
	probeOut, _ := runner.Run(ctx, "-hide_banner", "-i", ffmpegInput)
	meta := parseProbeMetadata(string(probeOut))
	if meta.Width <= 0 || meta.Height <= 0 {
		return nil, fmt.Errorf("vod transcode: ffmpeg probe found no video stream: %s", truncateForLog(string(probeOut), 1024))
	}
	durationMs := meta.DurationMs
	if durationMs <= 0 {
		durationMs = 60000
	}
	durationSec := float64(durationMs) / 1000.0
	if durationSec <= 0 {
		durationSec = 60
	}

	// 2. Extract cover.jpg: prefer a frame at 10s, fall back to the first frame.
	coverPath := ffmpegOut("cover.jpg")
	if _, err := runner.Run(ctx, "-y", "-hide_banner", "-loglevel", "error",
		"-ss", "10", "-i", ffmpegInput, "-frames:v", "1", "-q:v", "2", coverPath,
	); err != nil || !runner.FileExistsNonEmpty(ctx, coverPath) {
		if _, fallbackErr := runner.Run(ctx, "-y", "-hide_banner", "-loglevel", "error",
			"-i", ffmpegInput, "-frames:v", "1", "-q:v", "2", coverPath,
		); fallbackErr != nil {
			return nil, fmt.Errorf("vod transcode: extract cover: %w", fallbackErr)
		}
	}

	// 3. Extract a real 10x6 (60-frame) sprite.jpg (keyframe-skip fast path for long videos).
	spritePath := ffmpegOut("sprite.jpg")
	spriteFilter := buildSpriteFilter(durationSec)
	spriteExtracted := false
	if durationSec >= 120 {
		fastArgs := append([]string{
			"-y", "-hide_banner", "-loglevel", "error",
			"-skip_frame", "nokey",
			"-i", ffmpegInput,
		}, buildSpriteArgs(spriteFilter, spritePath)...)
		if _, err := runner.Run(ctx, fastArgs...); err == nil && runner.FileExistsNonEmpty(ctx, spritePath) {
			spriteExtracted = true
		}
	}
	if !spriteExtracted {
		if _, err := runner.Run(ctx, append([]string{
			"-y", "-hide_banner", "-loglevel", "error",
			"-i", ffmpegInput,
		}, buildSpriteArgs(spriteFilter, spritePath)...)...); err != nil {
			return nil, fmt.Errorf("vod transcode: extract 10x6 sprite: %w", err)
		}
	}

	// 4. Package CMAF fMP4 HLS (master.m3u8 + init.mp4 + seg_*.m4s).
	cmafDir := outHostDir
	if cfg.UseDocker {
		cmafDir = containerDir
	}
	const (
		masterName = "master.m3u8"
		segName    = "seg_%03d.m4s"
	)
	isHEVC := isHEVCCodec(meta.Codec)
	var cmafErr error
	if isHEVC {
		_, cmafErr = runner.RunInDir(ctx, cmafDir, buildCMAFArgs(ffmpegInput, segName, masterName, true, false)...)
	} else if isH264Codec(meta.Codec) {
		_, cmafErr = runner.RunInDir(ctx, cmafDir, buildCMAFArgs(ffmpegInput, segName, masterName, false, true)...)
	} else {
		_, cmafErr = runner.RunInDir(ctx, cmafDir, buildCMAFArgs(ffmpegInput, segName, masterName, false, false)...)
	}
	if cmafErr != nil {
		// Retry with a software H.264 transcode for unsupported source/copy modes.
		if _, retryErr := runner.RunInDir(ctx, cmafDir, buildCMAFArgs(ffmpegInput, segName, masterName, false, false)...); retryErr != nil {
			return nil, fmt.Errorf("vod transcode: package CMAF HLS: %w (fallback: %v)", cmafErr, retryErr)
		}
	}

	if cfg.UseDocker {
		if err := copyDockerOutput(ctx, cfg.DockerContainer, containerDir, outHostDir); err != nil {
			return nil, fmt.Errorf("vod transcode: copy output from container: %w", err)
		}
	}
	entries, err := os.ReadDir(outHostDir)
	if err != nil {
		return nil, fmt.Errorf("vod transcode: read output dir: %w", err)
	}

	// 5. Stream all generated artifacts to MinIO vod-media/<videoId>/.
	uploaded := make(map[string]struct{})
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "input"+ext {
			continue
		}
		localPath := filepath.Join(outHostDir, name)
		stat, statErr := entry.Info()
		if statErr != nil || stat.Size() == 0 {
			continue
		}
		objectKey := input.VideoID + "/" + name
		if err := a.s3.UploadFile(ctx, cfg.VodBucket, objectKey, localPath, ""); err != nil {
			return nil, fmt.Errorf("vod transcode: upload %s: %w", objectKey, err)
		}
		uploaded[name] = struct{}{}
	}
	for _, required := range []string{"cover.jpg", "sprite.jpg", "master.m3u8"} {
		if _, ok := uploaded[required]; !ok {
			return nil, fmt.Errorf("vod transcode: required output %s was not uploaded", required)
		}
	}
	hasSegment := false
	for name := range uploaded {
		if strings.HasPrefix(name, "seg_") && strings.HasSuffix(name, ".m4s") {
			hasSegment = true
			break
		}
	}
	if !hasSegment {
		return nil, fmt.Errorf("vod transcode: no CMAF segments produced")
	}
	if _, ok := uploaded["init.mp4"]; !ok {
		return nil, fmt.Errorf("vod transcode: CMAF init.mp4 was not produced")
	}

	base := "/" + strings.Trim(cfg.VodBucket, "/") + "/" + input.VideoID
	result := &vodPipelineResult{
		DurationMs:       durationMs,
		Width:            meta.Width,
		Height:           meta.Height,
		Codec:            meta.Codec,
		CoverPath:        base + "/cover.jpg",
		SpritePath:       base + "/sprite.jpg",
		HlsManifestPath:  base + "/master.m3u8",
		DashManifestPath: base + "/master.m3u8",
	}
	return result, nil
}

func (a *VodTranscodeActivity) reportSuccess(ctx context.Context, input biz.VodTranscodeInput, result *vodPipelineResult) error {
	conn, vodClient, err := dialVodGRPC(a.cfg.VODGRPCAddr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	codec := commonv1.VideoCodec_VIDEO_CODEC_H264
	if isHEVCCodec(result.Codec) {
		codec = commonv1.VideoCodec_VIDEO_CODEC_H265
	}
	quality := qualityLabel(result.Height)
	bitrate := int32(2500)
	if result.Height >= 1080 {
		bitrate = 5000
	} else if result.Height >= 720 {
		bitrate = 2500
	} else {
		bitrate = 800
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := vodClient.UpdateTranscodeResult(callCtx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:          input.VideoID,
		Success:          true,
		DurationMs:       result.DurationMs,
		CoverPath:        result.CoverPath,
		SpritePath:       result.SpritePath,
		DashManifestPath: result.DashManifestPath,
		HlsManifestPath:  result.HlsManifestPath,
		DrmEnabled:       input.EnableDRM,
		Profiles: []*commonv1.MediaProfile{{
			Quality:     quality,
			Width:       result.Width,
			Height:      result.Height,
			BitrateKbps: bitrate,
			Codec:       codec,
		}},
	}); err != nil {
		return fmt.Errorf("vod transcode: UpdateTranscodeResult callback failed: %w", err)
	}
	if _, err := vodClient.ApplyModerationResult(callCtx, &vodv1.ApplyModerationResultRequest{
		VideoId:     input.VideoID,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
		Reason:      "auto-approved after transcode",
	}); err != nil {
		return fmt.Errorf("vod transcode: ApplyModerationResult callback failed: %w", err)
	}
	return nil
}

func (a *VodTranscodeActivity) reportFailure(ctx context.Context, videoID string, cause error) {
	conn, vodClient, err := dialVodGRPC(a.cfg.VODGRPCAddr)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	callCtx, cancel := context.WithTimeout(base, 10*time.Second)
	defer cancel()
	_, _ = vodClient.UpdateTranscodeResult(callCtx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:      videoID,
		Success:      false,
		ErrorMessage: cause.Error(),
	})
}

func dialVodGRPC(addr string) (*grpc.ClientConn, vodv1.VodServiceClient, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, nil, fmt.Errorf("vod transcode: VOD_GRPC_ADDR is not configured")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, fmt.Errorf("vod transcode: dial media-vod %s: %w", addr, err)
	}
	return conn, vodv1.NewVodServiceClient(conn), nil
}

func qualityLabel(height int32) string {
	switch {
	case height >= 1080:
		return "1080p"
	case height >= 720:
		return "720p"
	case height >= 480:
		return "480p"
	default:
		return "360p"
	}
}

func buildCMAFArgs(inputPath, segmentPattern, masterPath string, hevc, copyVideo bool) []string {
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-i", inputPath,
		"-map", "0:v:0", "-map", "0:a:0?",
	}
	switch {
	case hevc:
		args = append(args, "-c:v", "copy", "-tag:v", "hvc1")
	case copyVideo:
		args = append(args, "-c:v", "copy")
	default:
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p")
	}
	args = append(args,
		"-c:a", "aac", "-b:a", "128k", "-ac", "2",
		"-f", "hls",
		"-hls_time", "6",
		"-hls_list_size", "0",
		"-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_flags", "independent_segments",
		"-hls_segment_filename", segmentPattern,
		masterPath,
	)
	return args
}

func buildSpriteFilter(durationSec float64) string {
	if durationSec <= 0 {
		durationSec = 60
	}
	return fmt.Sprintf("fps=60/%s,scale=160:90,tile=10x6", strconv.FormatFloat(durationSec, 'f', 3, 64))
}

func buildSpriteArgs(spriteFilter, spritePath string) []string {
	return []string{"-vf", spriteFilter, "-frames:v", "1", "-update", "1", spritePath}
}

type ffmpegRunner struct {
	cfg VODPipelineConfig
}

func (r *ffmpegRunner) Run(ctx context.Context, ffmpegArgs ...string) ([]byte, error) {
	var cmd *exec.Cmd
	if r.cfg.UseDocker {
		args := append([]string{"exec", r.cfg.DockerContainer, r.cfg.FFmpegBin}, ffmpegArgs...)
		cmd = exec.CommandContext(ctx, "docker", args...)
	} else {
		cmd = exec.CommandContext(ctx, r.cfg.FFmpegBin, ffmpegArgs...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("ffmpeg failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (r *ffmpegRunner) RunInDir(ctx context.Context, workDir string, ffmpegArgs ...string) ([]byte, error) {
	var cmd *exec.Cmd
	if r.cfg.UseDocker {
		args := append([]string{"exec", "-w", workDir, r.cfg.DockerContainer, r.cfg.FFmpegBin}, ffmpegArgs...)
		cmd = exec.CommandContext(ctx, "docker", args...)
	} else {
		cmd = exec.CommandContext(ctx, r.cfg.FFmpegBin, ffmpegArgs...)
		if workDir != "" {
			cmd.Dir = workDir
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("ffmpeg failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (r *ffmpegRunner) FileExistsNonEmpty(ctx context.Context, filePath string) bool {
	if !r.cfg.UseDocker {
		stat, err := os.Stat(filePath)
		return err == nil && stat.Size() > 0
	}
	cmd := exec.CommandContext(ctx, "docker", "exec", r.cfg.DockerContainer, "test", "-s", filePath)
	return cmd.Run() == nil
}

func prepareDockerWorkdir(ctx context.Context, container, hostWorkDir, containerDir, inputHost, inputName string) error {
	initDir := filepath.Join(hostWorkDir, "init")
	if err := os.MkdirAll(initDir, 0o755); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "docker", "cp", initDir, container+":"+containerDir).CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp init dir: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "docker", "cp", inputHost, container+":"+path.Join(containerDir, inputName)).CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp input: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func copyDockerOutput(ctx context.Context, container, containerDir, outHostDir string) error {
	if err := os.RemoveAll(outHostDir); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "docker", "cp", container+":"+containerDir, outHostDir).CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp output: %w: %s", err, strings.TrimSpace(string(out)))
	}
	// Some docker versions nest the copied directory under outHostDir.
	if entries, err := os.ReadDir(outHostDir); err == nil && len(entries) == 1 && entries[0].IsDir() {
		nested := filepath.Join(outHostDir, entries[0].Name())
		for _, entry := range mustReadDir(nested) {
			_ = os.Rename(filepath.Join(nested, entry.Name()), filepath.Join(outHostDir, entry.Name()))
		}
		_ = os.RemoveAll(nested)
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exec.CommandContext(cleanupCtx, "docker", "exec", container, "rm", "-rf", containerDir).Run()
	return nil
}

func mustReadDir(dir string) []os.DirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	return entries
}

type probeMetadata struct {
	DurationMs int64
	Width      int32
	Height     int32
	Codec      string
	HasAudio   bool
}

var (
	probeDurationRe = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)
	probeVideoRe    = regexp.MustCompile(`Video:\s*([a-zA-Z0-9_]+).*?,\s*(\d{2,5})x(\d{2,5})`)
	probeAudioRe    = regexp.MustCompile(`Audio:\s*[a-zA-Z0-9_]+`)
)

func parseProbeMetadata(output string) probeMetadata {
	var meta probeMetadata
	if m := probeDurationRe.FindStringSubmatch(output); len(m) == 4 {
		h, _ := strconv.ParseFloat(m[1], 64)
		mi, _ := strconv.ParseFloat(m[2], 64)
		s, _ := strconv.ParseFloat(m[3], 64)
		meta.DurationMs = int64((h*3600 + mi*60 + s) * 1000)
	}
	if m := probeVideoRe.FindStringSubmatch(output); len(m) == 4 {
		meta.Codec = strings.ToLower(m[1])
		w, _ := strconv.ParseInt(m[2], 10, 32)
		h, _ := strconv.ParseInt(m[3], 10, 32)
		meta.Width = int32(w)
		meta.Height = int32(h)
	}
	meta.HasAudio = probeAudioRe.MatchString(output)
	return meta
}

func isHEVCCodec(codec string) bool {
	lower := strings.ToLower(codec)
	return strings.Contains(lower, "hevc") || strings.Contains(lower, "265")
}

func isH264Codec(codec string) bool {
	lower := strings.ToLower(codec)
	return strings.Contains(lower, "h264") || strings.Contains(lower, "avc")
}

func sanitizeID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "video"
	}
	return b.String()
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

func truncateForLog(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
