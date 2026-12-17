package data

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"math"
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
	cfg   VODPipelineConfig
	s3    *S3MinioClient
	guard *ScratchAdmissionGuard
}

// NewVodTranscodeActivity constructs an activity from environment configuration.
func NewVodTranscodeActivity() *VodTranscodeActivity {
	return NewVodTranscodeActivityWithConfig(LoadVODPipelineConfigFromEnv())
}

// NewVodTranscodeActivityWithConfig constructs an activity with explicit config.
func NewVodTranscodeActivityWithConfig(cfg VODPipelineConfig) *VodTranscodeActivity {
	return &VodTranscodeActivity{cfg: cfg, s3: NewS3MinioClient(cfg), guard: NewScratchAdmissionGuard(cfg)}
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
	Rungs            []abrRung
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
		if IsScratchDiskPressureError(err) {
			// Do not mark the video FAILED: disk pressure is a transient worker
			// condition and Temporal should reschedule the activity elsewhere.
			log.Printf("vod transcode: deferring video %s due to scratch disk pressure: %v", input.VideoID, err)
			return err
		}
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
	if err := a.checkScratchAdmission(ctx); err != nil {
		return nil, err
	}
	baseWorkDir := strings.TrimSpace(cfg.WorkDir)
	if baseWorkDir != "" {
		if err := os.MkdirAll(baseWorkDir, 0o755); err != nil {
			return nil, fmt.Errorf("vod transcode: create scratch root %s: %w", baseWorkDir, err)
		}
	}
	workDir, err := os.MkdirTemp(baseWorkDir, "vod-worker-"+sanitizeID(input.VideoID)+"-")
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
		defer cleanupDockerWorkdir(cfg.DockerContainer, containerDir)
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

	// 4. Package a Multi-Bitrate ABR CMAF fMP4 HLS ladder:
	//    <cmafRoot>/<quality>/{index.m3u8,init.mp4,seg_*.m4s} plus master.m3u8.
	cmafDir := outHostDir
	if cfg.UseDocker {
		cmafDir = containerDir
	}
	rungs := buildABRLadder(meta)
	if len(rungs) == 0 {
		return nil, fmt.Errorf("vod transcode: could not build ABR ladder from %dx%d source", meta.Width, meta.Height)
	}
	preset := effectiveFFmpegPreset(cfg)
	if err := encodeMOTRungs(ctx, runner, cmafDir, ffmpegInput, meta, rungs, preset); err != nil {
		return nil, fmt.Errorf("vod transcode: encode rungs: %w", err)
	}

	if cfg.UseDocker {
		if err := copyDockerOutput(ctx, cfg.DockerContainer, containerDir, outHostDir); err != nil {
			return nil, fmt.Errorf("vod transcode: copy output from container: %w", err)
		}
	}
	if err := os.WriteFile(filepath.Join(outHostDir, "master.m3u8"), []byte(renderMasterPlaylist(rungs)), 0o644); err != nil {
		return nil, fmt.Errorf("vod transcode: write master playlist: %w", err)
	}
	if err := validateTranscodeOutputs(outHostDir, rungs); err != nil {
		return nil, err
	}

	// 5. Stream all generated artifacts to MinIO vod-media/<videoId>/ preserving
	//    the nested <quality>/ layout.
	uploaded := make(map[string]struct{})
	walkErr := filepath.WalkDir(outHostDir, func(localPath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		relPath, err := filepath.Rel(outHostDir, localPath)
		if err != nil {
			return err
		}
		relKey := filepath.ToSlash(relPath)
		if relKey == "input"+ext {
			return nil
		}
		stat, statErr := entry.Info()
		if statErr != nil || stat.Size() == 0 {
			return nil
		}
		objectKey := input.VideoID + "/" + relKey
		if err := a.s3.UploadFile(ctx, cfg.VodBucket, objectKey, localPath, detectObjectContentType(localPath)); err != nil {
			return fmt.Errorf("vod transcode: upload %s: %w", objectKey, err)
		}
		uploaded[relKey] = struct{}{}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	if err := validateUploadedOutputs(uploaded, rungs); err != nil {
		return nil, err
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
		Rungs:            rungs,
	}
	return result, nil
}

func (a *VodTranscodeActivity) checkScratchAdmission(ctx context.Context) error {
	if a == nil {
		return nil
	}
	if a.guard != nil {
		return a.guard.CheckAdmission(ctx)
	}
	return NewScratchAdmissionGuard(a.cfg).CheckAdmission(ctx)
}

// tagRawTranscoded best-effort tags the raw upload object with transcoded=true so
// the bucket lifecycle rule can reclaim it faster. Failures are only logged and
// never fail an otherwise-ready video.
func (a *VodTranscodeActivity) tagRawTranscoded(ctx context.Context, rawKey string) {
	if a == nil {
		return
	}
	rawKey = strings.TrimLeft(strings.TrimSpace(rawKey), "/")
	if rawKey == "" {
		return
	}
	client := a.s3
	if client == nil {
		client = NewS3MinioClient(a.cfg)
	}
	bucket := strings.Trim(a.cfg.RawBucket, "/")
	if bucket == "" {
		bucket = "raw-upload"
	}
	tagCtx := context.Background()
	if ctx != nil {
		tagCtx = context.WithoutCancel(ctx)
	}
	tagCtx, cancel := context.WithTimeout(tagCtx, 15*time.Second)
	defer cancel()
	if err := client.PutObjectTagging(tagCtx, bucket, rawKey, map[string]string{"transcoded": "true"}); err != nil {
		log.Printf("vod transcode: tag raw object %s/%s warning (continuing): %v", bucket, rawKey, err)
	}
}

func (a *VodTranscodeActivity) reportSuccess(ctx context.Context, input biz.VodTranscodeInput, result *vodPipelineResult) error {
	conn, vodClient, err := dialVodGRPC(a.cfg.VODGRPCAddr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	bucket := strings.Trim(a.cfg.VodBucket, "/")
	if bucket == "" {
		bucket = "vod-media"
	}
	base := "/" + bucket + "/" + input.VideoID
	profiles := buildResultProfiles(base, result)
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
		Profiles:         profiles,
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
	a.tagRawTranscoded(ctx, input.RawObjectKey)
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

// abrRung describes one adaptive-bitrate CMAF HLS rendition.
type abrRung struct {
	Quality     string
	Width       int32
	Height      int32
	BitrateKbps int32
	CopyVideo   bool
	Codec       string
}

// buildABRLadder selects a highest-to-lowest ABR ladder for the probed source
// without ever upscaling. The top rung stream-copies H.264/HEVC sources; all
// lower rungs are transcoded to H.264 with aligned keyframes.
func buildABRLadder(meta probeMetadata) []abrRung {
	srcW, srcH := meta.Width, meta.Height
	if srcW <= 0 || srcH <= 0 {
		return nil
	}
	canCopy := isH264Codec(meta.Codec) || isHEVCCodec(meta.Codec)
	copyCodec := "h264"
	if isHEVCCodec(meta.Codec) {
		copyCodec = "h265"
	}
	makeRung := func(quality string, targetH, bitrateKbps int32, copyVideo bool) abrRung {
		rung := abrRung{
			Quality:     quality,
			BitrateKbps: bitrateKbps,
			CopyVideo:   copyVideo,
			Codec:       "h264",
		}
		if copyVideo {
			rung.Width = srcW
			rung.Height = srcH
			rung.Codec = copyCodec
			return rung
		}
		targetH = clampTargetHeight(srcH, targetH)
		rung.Height = targetH
		rung.Width = evenWidthForHeight(srcW, srcH, targetH)
		return rung
	}

	switch {
	case srcH >= 1080:
		return []abrRung{
			makeRung("1080p", 1080, 5000, canCopy),
			makeRung("720p", 720, 2500, false),
			makeRung("480p", 480, 1000, false),
		}
	case srcH >= 720:
		return []abrRung{
			makeRung("720p", 720, 2500, canCopy),
			makeRung("480p", 480, 1000, false),
		}
	case srcH >= 480:
		return []abrRung{
			makeRung("480p", 480, 1000, canCopy),
			makeRung("360p", 360, 600, false),
		}
	default:
		return []abrRung{
			makeRung(qualityLabel(srcH), srcH, 600, canCopy),
		}
	}
}

func clampTargetHeight(srcH, targetH int32) int32 {
	if targetH <= 0 || targetH > srcH {
		targetH = srcH
	}
	if targetH > 2 && targetH%2 != 0 {
		targetH--
	}
	return targetH
}

func evenWidthForHeight(srcW, srcH, targetH int32) int32 {
	if srcW <= 0 || srcH <= 0 || targetH <= 0 {
		return 0
	}
	w := int32(math.Round(float64(srcW) * float64(targetH) / float64(srcH)))
	if w < 2 {
		w = 2
	}
	if w%2 != 0 {
		w++
	}
	return w
}

func effectiveFFmpegPreset(cfg VODPipelineConfig) string {
	if preset := strings.TrimSpace(cfg.FFmpegPreset); preset != "" {
		return preset
	}
	if preset := strings.TrimSpace(os.Getenv("VOD_FFMPEG_PRESET")); preset != "" {
		return preset
	}
	return "superfast"
}

func maxRateKbps(bitrateKbps int32) int32 {
	maxRate := int32(math.Round(float64(bitrateKbps) * 1.15))
	if maxRate < bitrateKbps {
		maxRate = bitrateKbps
	}
	return maxRate
}

// buildRungCMAFArgs builds the FFmpeg command for one rung. Paths are relative
// to the CMAF root so FFmpeg writes <quality>/{index.m3u8,init.mp4,seg_*.m4s}.
func buildRungCMAFArgs(inputPath string, rung abrRung, meta probeMetadata, preset string) []string {
	if strings.TrimSpace(preset) == "" {
		preset = "superfast"
	}
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-i", inputPath,
		"-map", "0:v:0", "-map", "0:a:0?",
	}
	if rung.CopyVideo {
		args = append(args, "-c:v", "copy")
		if isHEVCCodec(rung.Codec) || isHEVCCodec(meta.Codec) {
			args = append(args, "-tag:v", "hvc1")
		}
	} else {
		args = append(args, "-c:v", "libx264", "-preset", preset)
		if rung.Height > 0 {
			args = append(args, "-vf", fmt.Sprintf("scale=-2:%d", rung.Height))
		}
		args = append(args,
			"-b:v", fmt.Sprintf("%dk", rung.BitrateKbps),
			"-maxrate", fmt.Sprintf("%dk", maxRateKbps(rung.BitrateKbps)),
			"-bufsize", fmt.Sprintf("%dk", rung.BitrateKbps*2),
			"-pix_fmt", "yuv420p",
			"-g", "48",
			"-keyint_min", "48",
			"-sc_threshold", "0",
			"-force_key_frames", "expr:gte(t,n_forced*6)",
		)
	}
	args = append(args,
		"-c:a", "aac",
		"-b:a", "128k",
		"-ar", "44100",
		"-ac", "2",
		"-f", "hls",
		"-hls_time", "6",
		"-hls_list_size", "0",
		"-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_flags", "independent_segments",
		"-hls_segment_filename", path.Join(rung.Quality, "seg_%03d.m4s"),
		path.Join(rung.Quality, "index.m3u8"),
	)
	return args
}

func encodeABRRung(ctx context.Context, runner *ffmpegRunner, cmafDir, ffmpegInput string, meta probeMetadata, rung *abrRung, preset string) error {
	if rung == nil {
		return fmt.Errorf("nil ABR rung")
	}
	if err := runner.EnsureDir(ctx, cmafDir, rung.Quality); err != nil {
		return fmt.Errorf("prepare rung dir: %w", err)
	}
	if _, err := runner.RunInDir(ctx, cmafDir, buildRungCMAFArgs(ffmpegInput, *rung, meta, preset)...); err != nil {
		if !rung.CopyVideo {
			return err
		}
		// Fast stream copy failed (e.g. incompatible source profile): fall back
		// to a software H.264 encode for this rung.
		fallback := *rung
		fallback.CopyVideo = false
		fallback.Codec = "h264"
		if fallback.Height <= 0 || fallback.Width <= 0 {
			return fmt.Errorf("stream copy failed and rung has no dimensions: %w", err)
		}
		if cleanErr := runner.RemoveRungDir(ctx, cmafDir, rung.Quality); cleanErr != nil {
			return fmt.Errorf("stream copy failed (%v) and cleanup failed: %w", err, cleanErr)
		}
		if err := runner.EnsureDir(ctx, cmafDir, rung.Quality); err != nil {
			return fmt.Errorf("stream copy failed (%v) and prepare fallback rung dir failed: %w", err, err)
		}
		if _, retryErr := runner.RunInDir(ctx, cmafDir, buildRungCMAFArgs(ffmpegInput, fallback, meta, preset)...); retryErr != nil {
			return fmt.Errorf("stream copy failed (%v) and software H.264 fallback failed: %w", err, retryErr)
		}
		rung.CopyVideo = false
		rung.Codec = "h264"
	}
	return nil
}

// buildMOTCMAFArgs builds a single multi-output FFmpeg command that decodes the
// input once and uses -filter_complex split to scale N transcoded rungs in
// parallel into independent CMAF fMP4 HLS renditions. Stream-copy rungs are
// filtered out (they still use buildRungCMAFArgs). Returns nil when fewer than
// two rungs require video re-encoding.
func buildMOTCMAFArgs(inputPath string, rungs []abrRung, preset string) []string {
	if strings.TrimSpace(preset) == "" {
		preset = "superfast"
	}
	transcoded := make([]abrRung, 0, len(rungs))
	for _, rung := range rungs {
		if rung.CopyVideo {
			continue
		}
		if rung.Height <= 0 {
			return nil
		}
		transcoded = append(transcoded, rung)
	}
	if len(transcoded) < 2 {
		return nil
	}

	var filter strings.Builder
	fmt.Fprintf(&filter, "[0:v]split=%d", len(transcoded))
	for i := range transcoded {
		fmt.Fprintf(&filter, "[v%d]", i)
	}
	for i, rung := range transcoded {
		fmt.Fprintf(&filter, ";[v%d]scale=-2:%d[out%d]", i, rung.Height, i)
	}

	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-i", inputPath,
		"-filter_complex", filter.String(),
	}
	for i, rung := range transcoded {
		args = append(args,
			"-map", fmt.Sprintf("[out%d]", i),
			"-map", "0:a:0?",
			"-c:v", "libx264",
			"-preset", preset,
			"-b:v", fmt.Sprintf("%dk", rung.BitrateKbps),
			"-maxrate", fmt.Sprintf("%dk", maxRateKbps(rung.BitrateKbps)),
			"-bufsize", fmt.Sprintf("%dk", rung.BitrateKbps*2),
			"-pix_fmt", "yuv420p",
			"-g", "48",
			"-keyint_min", "48",
			"-sc_threshold", "0",
			"-force_key_frames", "expr:gte(t,n_forced*6)",
			"-c:a", "aac",
			"-b:a", "128k",
			"-ar", "44100",
			"-ac", "2",
			"-f", "hls",
			"-hls_time", "6",
			"-hls_list_size", "0",
			"-hls_segment_type", "fmp4",
			"-hls_fmp4_init_filename", "init.mp4",
			"-hls_flags", "independent_segments",
			"-hls_segment_filename", path.Join(rung.Quality, "seg_%03d.m4s"),
			path.Join(rung.Quality, "index.m3u8"),
		)
	}
	return args
}

// encodeMOTRungs encodes stream-copy rungs with the single-rung path and runs a
// single MOT split command for two or more transcoded rungs. If the MOT command
// fails, failed rung directories are cleaned up and each rung falls back to an
// independent encodeABRRung for full compatibility.
func encodeMOTRungs(ctx context.Context, runner *ffmpegRunner, cmafDir, ffmpegInput string, meta probeMetadata, rungs []abrRung, preset string) error {
	if runner == nil {
		return fmt.Errorf("nil ffmpeg runner")
	}
	copyIdx := make([]int, 0, len(rungs))
	transcodeIdx := make([]int, 0, len(rungs))
	for i := range rungs {
		if rungs[i].CopyVideo {
			copyIdx = append(copyIdx, i)
		} else {
			transcodeIdx = append(transcodeIdx, i)
		}
	}
	for _, idx := range copyIdx {
		if err := encodeABRRung(ctx, runner, cmafDir, ffmpegInput, meta, &rungs[idx], preset); err != nil {
			return err
		}
	}
	if len(transcodeIdx) < 2 {
		for _, idx := range transcodeIdx {
			if err := encodeABRRung(ctx, runner, cmafDir, ffmpegInput, meta, &rungs[idx], preset); err != nil {
				return err
			}
		}
		return nil
	}

	motRungs := make([]abrRung, 0, len(transcodeIdx))
	for _, idx := range transcodeIdx {
		motRungs = append(motRungs, rungs[idx])
	}
	motArgs := buildMOTCMAFArgs(ffmpegInput, motRungs, preset)
	if len(motArgs) > 0 {
		for _, idx := range transcodeIdx {
			if err := runner.EnsureDir(ctx, cmafDir, rungs[idx].Quality); err != nil {
				return fmt.Errorf("prepare rung dir: %w", err)
			}
		}
		if _, err := runner.RunInDir(ctx, cmafDir, motArgs...); err == nil {
			return nil
		} else {
			log.Printf("vod transcode: MOT split encode failed, falling back to per-rung encode: %v", err)
		}
		for _, idx := range transcodeIdx {
			if cleanErr := runner.RemoveRungDir(ctx, cmafDir, rungs[idx].Quality); cleanErr != nil {
				log.Printf("vod transcode: cleanup MOT rung %s warning: %v", rungs[idx].Quality, cleanErr)
			}
		}
	}
	for _, idx := range transcodeIdx {
		if err := encodeABRRung(ctx, runner, cmafDir, ffmpegInput, meta, &rungs[idx], preset); err != nil {
			return err
		}
	}
	return nil
}

// renderMasterPlaylist produces an RFC-8216 multi-variant master playlist.
func renderMasterPlaylist(rungs []abrRung) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:7\n")
	b.WriteString("#EXT-X-INDEPENDENT-SEGMENTS\n")
	for _, rung := range rungs {
		bandwidth := int64(rung.BitrateKbps+128) * 1000
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d,NAME=%q\n",
			bandwidth, rung.Width, rung.Height, rung.Quality)
		fmt.Fprintf(&b, "%s/index.m3u8\n", rung.Quality)
	}
	return b.String()
}

func validateTranscodeOutputs(outDir string, rungs []abrRung) error {
	checkFile := func(rel string) error {
		stat, err := os.Stat(filepath.Join(outDir, filepath.FromSlash(rel)))
		if err != nil || stat.IsDir() || stat.Size() == 0 {
			return fmt.Errorf("vod transcode: required output %s is missing or empty", rel)
		}
		return nil
	}
	for _, rel := range []string{"cover.jpg", "sprite.jpg", "master.m3u8"} {
		if err := checkFile(rel); err != nil {
			return err
		}
	}
	for _, rung := range rungs {
		entries, err := os.ReadDir(filepath.Join(outDir, rung.Quality))
		if err != nil {
			return fmt.Errorf("vod transcode: read rung %s output: %w", rung.Quality, err)
		}
		hasSegment := false
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "seg_") && strings.HasSuffix(name, ".m4s") {
				if info, infoErr := entry.Info(); infoErr == nil && info.Size() > 0 {
					hasSegment = true
				}
			}
		}
		for _, rel := range []string{rung.Quality + "/index.m3u8", rung.Quality + "/init.mp4"} {
			if err := checkFile(rel); err != nil {
				return err
			}
		}
		if !hasSegment {
			return fmt.Errorf("vod transcode: rung %s produced no CMAF segments", rung.Quality)
		}
	}
	return nil
}

func validateUploadedOutputs(uploaded map[string]struct{}, rungs []abrRung) error {
	for _, rel := range []string{"cover.jpg", "sprite.jpg", "master.m3u8"} {
		if _, ok := uploaded[rel]; !ok {
			return fmt.Errorf("vod transcode: required output %s was not uploaded", rel)
		}
	}
	for _, rung := range rungs {
		prefix := rung.Quality + "/"
		for _, rel := range []string{prefix + "index.m3u8", prefix + "init.mp4"} {
			if _, ok := uploaded[rel]; !ok {
				return fmt.Errorf("vod transcode: required output %s was not uploaded", rel)
			}
		}
		hasSegment := false
		for name := range uploaded {
			if strings.HasPrefix(name, prefix+"seg_") && strings.HasSuffix(name, ".m4s") {
				hasSegment = true
				break
			}
		}
		if !hasSegment {
			return fmt.Errorf("vod transcode: rung %s has no uploaded CMAF segments", rung.Quality)
		}
	}
	return nil
}

func buildResultProfiles(base string, result *vodPipelineResult) []*commonv1.MediaProfile {
	if result == nil {
		return nil
	}
	rungs := result.Rungs
	if len(rungs) == 0 {
		// Backward-compatible single-profile fallback for callers that predate ABR.
		bitrate := int32(2500)
		if result.Height >= 1080 {
			bitrate = 5000
		} else if result.Height >= 720 {
			bitrate = 2500
		} else {
			bitrate = 800
		}
		rungs = []abrRung{{
			Quality:     qualityLabel(result.Height),
			Width:       result.Width,
			Height:      result.Height,
			BitrateKbps: bitrate,
			Codec:       result.Codec,
		}}
	}
	profiles := make([]*commonv1.MediaProfile, 0, len(rungs))
	for _, rung := range rungs {
		codec := commonv1.VideoCodec_VIDEO_CODEC_H264
		if isHEVCCodec(rung.Codec) {
			codec = commonv1.VideoCodec_VIDEO_CODEC_H265
		}
		profiles = append(profiles, &commonv1.MediaProfile{
			Quality:      rung.Quality,
			Width:        rung.Width,
			Height:       rung.Height,
			BitrateKbps:  rung.BitrateKbps,
			Codec:        codec,
			PlaylistPath: base + "/" + rung.Quality + "/index.m3u8",
		})
	}
	return profiles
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
	cfg        VODPipelineConfig
	runInDirFn func(ctx context.Context, workDir string, ffmpegArgs ...string) ([]byte, error)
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
	if r.runInDirFn != nil {
		return r.runInDirFn(ctx, workDir, ffmpegArgs...)
	}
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

func (r *ffmpegRunner) EnsureDir(ctx context.Context, baseDir, relDir string) error {
	if r.cfg.UseDocker {
		target := path.Join(baseDir, relDir)
		out, err := exec.CommandContext(ctx, "docker", "exec", r.cfg.DockerContainer, "mkdir", "-p", target).CombinedOutput()
		if err != nil {
			return fmt.Errorf("docker mkdir %s: %w: %s", target, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return os.MkdirAll(filepath.Join(baseDir, filepath.FromSlash(relDir)), 0o755)
}

func (r *ffmpegRunner) RemoveRungDir(ctx context.Context, baseDir, relDir string) error {
	if r.cfg.UseDocker {
		target := path.Join(baseDir, relDir)
		out, err := exec.CommandContext(ctx, "docker", "exec", r.cfg.DockerContainer, "rm", "-rf", target).CombinedOutput()
		if err != nil {
			return fmt.Errorf("docker rm -rf %s: %w: %s", target, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return os.RemoveAll(filepath.Join(baseDir, filepath.FromSlash(relDir)))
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

func cleanupDockerWorkdir(container, containerDir string) {
	if strings.TrimSpace(container) == "" || strings.TrimSpace(containerDir) == "" {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(cleanupCtx, "docker", "exec", container, "rm", "-rf", containerDir).Run()
}

// ReapStaleScratchDirs removes orphaned vod-worker-* scratch directories older
// than maxAge left behind by prior crashes, SIGKILL, or OOM events.
func ReapStaleScratchDirs(workDir string, maxAge time.Duration, now time.Time) (int, error) {
	root := strings.TrimSpace(workDir)
	if root == "" {
		root = os.TempDir()
	}
	if maxAge <= 0 {
		maxAge = 2 * time.Hour
	}
	if now.IsZero() {
		now = time.Now()
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("vod scratch reaper: read %s: %w", root, err)
	}
	reclaimed := 0
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "vod-worker-") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		if now.Sub(info.ModTime()) < maxAge {
			continue
		}
		if rmErr := os.RemoveAll(filepath.Join(root, entry.Name())); rmErr == nil {
			reclaimed++
		}
	}
	return reclaimed, nil
}

func copyDockerOutput(ctx context.Context, container, containerDir, outHostDir string) error {
	if err := os.RemoveAll(outHostDir); err != nil {
		return err
	}
	if err := os.MkdirAll(outHostDir, 0o755); err != nil {
		return err
	}
	// Remove raw input file inside the container before copying outputs back so
	// docker cp does not duplicate the multi-GB source into host temp storage.
	_, _ = exec.CommandContext(ctx, "docker", "exec", container, "sh", "-c", "rm -f "+path.Join(containerDir, "input*")).CombinedOutput()
	if out, err := exec.CommandContext(ctx, "docker", "cp", container+":"+containerDir+"/.", outHostDir).CombinedOutput(); err != nil {
		// Older docker versions may not accept the trailing /. syntax; copy the
		// directory itself and flatten one nesting level when needed.
		if err := os.RemoveAll(outHostDir); err != nil {
			return err
		}
		if out2, err2 := exec.CommandContext(ctx, "docker", "cp", container+":"+containerDir, outHostDir).CombinedOutput(); err2 != nil {
			return fmt.Errorf("docker cp output: %w: %s (fallback: %v: %s)", err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
		}
		flattenSingleNestedDir(outHostDir)
	}
	cleanupDockerWorkdir(container, containerDir)
	return nil
}

func flattenSingleNestedDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return
	}
	nested := filepath.Join(dir, entries[0].Name())
	for _, entry := range mustReadDir(nested) {
		_ = os.Rename(filepath.Join(nested, entry.Name()), filepath.Join(dir, entry.Name()))
	}
	_ = os.RemoveAll(nested)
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
