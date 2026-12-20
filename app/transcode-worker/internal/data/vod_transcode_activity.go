package data

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// VodTranscodeActivity executes the real MinIO + FFmpeg + gRPC callback pipeline.
type VodTranscodeActivity struct {
	cfg   VODPipelineConfig
	s3    *S3MinioClient
	guard *ScratchAdmissionGuard
	// runner is an optional injected runner used by unit tests.
	runner *ffmpegRunner
	// packagerLookPath and packagerRunFn allow tests to simulate Shaka
	// Packager availability/execution without external binaries.
	packagerLookPath func(string) (string, error)
	packagerRunFn    func(ctx context.Context, name string, args ...string) ([]byte, error)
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
	WatermarkSeed    string
	ProbeDegraded    bool
	ShakaPackaged    bool
}

// Execute is the Temporal activity entrypoint for VodTranscodeWorkflow.
func (a *VodTranscodeActivity) Execute(ctx context.Context, input biz.VodTranscodeInput) error {
	if a == nil {
		return fmt.Errorf("vod transcode activity is nil")
	}
	if strings.TrimSpace(input.VideoID) == "" || strings.TrimSpace(input.RawObjectKey) == "" {
		return temporal.NewNonRetryableApplicationError(
			"vod transcode: video_id and raw_object_key are required",
			biz.NonRetryableTranscodeErrorType, nil,
		)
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
		if isPermanentTranscodeFailure(err) {
			return nonRetryableTranscodeError(err)
		}
		return err
	}
	return a.reportSuccess(ctx, input, result)
}

// ExecuteThumbnails is the Temporal activity entrypoint for the parallel
// VodThumbnailActivity branch. It downloads the raw source, extracts cover.jpg,
// multi-sheet sprite_%02d.jpg storyboards and sprites.vtt, then uploads them
// to MinIO vod-media/<videoId>/.
func (a *VodTranscodeActivity) ExecuteThumbnails(ctx context.Context, input biz.VodTranscodeInput) (biz.VodThumbnailOutput, error) {
	if a == nil {
		return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnail activity is nil")
	}
	if strings.TrimSpace(input.VideoID) == "" || strings.TrimSpace(input.RawObjectKey) == "" {
		return biz.VodThumbnailOutput{}, temporal.NewNonRetryableApplicationError(
			"vod thumbnails: video_id and raw_object_key are required",
			biz.NonRetryableTranscodeErrorType, nil,
		)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := a.cfg
	if a.s3 == nil {
		a.s3 = NewS3MinioClient(cfg)
	}
	if err := a.checkScratchAdmission(ctx); err != nil {
		return biz.VodThumbnailOutput{}, err
	}
	baseWorkDir := strings.TrimSpace(cfg.WorkDir)
	if baseWorkDir != "" {
		if err := os.MkdirAll(baseWorkDir, 0o755); err != nil {
			return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: create scratch root %s: %w", baseWorkDir, err)
		}
	}
	workDir, err := os.MkdirTemp(baseWorkDir, "vod-thumb-"+sanitizeID(input.VideoID)+"-")
	if err != nil {
		return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: create workdir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	ext := filepath.Ext(strings.TrimSpace(input.RawObjectKey))
	if ext == "" {
		ext = ".mp4"
	}
	rawKey := strings.TrimLeft(strings.TrimSpace(input.RawObjectKey), "/")
	inputHost := filepath.Join(workDir, "input"+ext)
	if err := a.s3.DownloadToFile(ctx, cfg.RawBucket, rawKey, inputHost); err != nil {
		return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: download raw object: %w", err)
	}

	runner := a.newRunner()
	hostOutDir := filepath.Join(workDir, "out")
	if err := os.MkdirAll(hostOutDir, 0o755); err != nil {
		return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: mkdir output dir: %w", err)
	}
	ffmpegInput := inputHost
	ffmpegOut := func(name string) string { return filepath.Join(hostOutDir, name) }
	if cfg.UseDocker {
		containerDir := "/tmp/vod_thumbs_" + sanitizeID(input.VideoID) + "_" + randomHex(4)
		if err := prepareDockerWorkdir(ctx, cfg.DockerContainer, workDir, containerDir, inputHost, "input"+ext); err != nil {
			return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: prepare docker workdir: %w", err)
		}
		defer cleanupDockerWorkdir(cfg.DockerContainer, containerDir)
		ffmpegInput = path.Join(containerDir, "input"+ext)
		ffmpegOut = func(name string) string { return path.Join(containerDir, name) }
	}

	meta, probeErr := probeProductionMedia(ctx, cfg, runner, ffmpegInput)
	if probeErr != nil {
		return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: probe media: %w", probeErr)
	}
	durationSec := float64(meta.DurationMs) / 1000.0

	coverPath := ffmpegOut("cover.jpg")
	if _, err := runner.Run(ctx, "-y", "-hide_banner", "-loglevel", "error",
		"-ss", "10", "-i", ffmpegInput, "-frames:v", "1", "-q:v", "2", coverPath,
	); err != nil || !runner.FileExistsNonEmpty(ctx, coverPath) {
		if _, fallbackErr := runner.Run(ctx, "-y", "-hide_banner", "-loglevel", "error",
			"-i", ffmpegInput, "-frames:v", "1", "-q:v", "2", coverPath,
		); fallbackErr != nil {
			return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: extract cover: %w", fallbackErr)
		}
	}

	intervalSec := computeSpritePlan(durationSec)
	spritePattern := ffmpegOut(spriteFilePatternFormat)
	spriteFilter := buildSpriteSheetFilter(intervalSec)
	spritesExtracted := false
	if durationSec >= 120 {
		if _, err := runner.Run(ctx, "-y", "-hide_banner", "-loglevel", "error",
			"-skip_frame", "nokey", "-i", ffmpegInput, "-vf", spriteFilter, spritePattern,
		); err == nil {
			if cfg.UseDocker {
				spritesExtracted = true
			} else if files, _ := listSpriteFiles(hostOutDir); len(files) > 0 {
				spritesExtracted = true
			}
		}
	}
	if !spritesExtracted {
		if _, err := runner.Run(ctx, "-y", "-hide_banner", "-loglevel", "error",
			"-i", ffmpegInput, "-vf", spriteFilter, spritePattern,
		); err != nil {
			return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: extract sprites: %w", err)
		}
	}

	if cfg.UseDocker {
		containerDir := path.Dir(ffmpegInput)
		_, _ = exec.CommandContext(ctx, "docker", "exec", cfg.DockerContainer, "rm", "-f", ffmpegInput).CombinedOutput()
		if err := copyDockerPathFromContainer(ctx, cfg.DockerContainer, containerDir, hostOutDir); err != nil {
			return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: copy output from container: %w", err)
		}
	}

	spriteFiles, err := listSpriteFiles(hostOutDir)
	if err != nil {
		return biz.VodThumbnailOutput{}, err
	}
	if len(spriteFiles) == 0 {
		// Tolerate test doubles that materialize the ffmpeg output pattern
		// literally instead of numbered sprite_01.jpg files.
		literalPattern := filepath.Join(hostOutDir, spriteFilePatternFormat)
		if stat, statErr := os.Stat(literalPattern); statErr == nil && !stat.IsDir() && stat.Size() > 0 {
			renamed := filepath.Join(hostOutDir, "sprite_01.jpg")
			if renameErr := os.Rename(literalPattern, renamed); renameErr == nil {
				spriteFiles = []string{"sprite_01.jpg"}
			}
		}
	}

	vttContent := RenderSpriteVTT(
		durationSec, intervalSec, spriteFiles,
		spriteGridCols, spriteGridRows, spriteTileWidth, spriteTileHeight,
	)
	vttPath := filepath.Join(hostOutDir, "sprites.vtt")
	if err := os.WriteFile(vttPath, []byte(vttContent), 0o644); err != nil {
		return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnails: write sprites.vtt: %w", err)
	}

	bucket := strings.Trim(cfg.VodBucket, "/")
	if bucket == "" {
		bucket = "vod-media"
	}
	items := make([]uploadItem, 0, len(spriteFiles)+2)
	appendItem := func(relKey string) {
		items = append(items, uploadItem{
			RelKey:    relKey,
			LocalPath: filepath.Join(hostOutDir, filepath.FromSlash(relKey)),
			ObjectKey: input.VideoID + "/" + relKey,
		})
	}
	appendItem("cover.jpg")
	for _, spriteName := range spriteFiles {
		appendItem(spriteName)
	}
	appendItem("sprites.vtt")
	if err := uploadFilesConcurrently(ctx, items, effectiveUploadConcurrency(cfg), func(uploadCtx context.Context, item uploadItem) error {
		if err := a.s3.UploadFile(uploadCtx, bucket, item.ObjectKey, item.LocalPath, detectObjectContentType(item.LocalPath)); err != nil {
			return fmt.Errorf("vod thumbnails: upload %s: %w", item.ObjectKey, err)
		}
		return nil
	}); err != nil {
		return biz.VodThumbnailOutput{}, err
	}

	base := "/" + bucket + "/" + input.VideoID
	return biz.VodThumbnailOutput{
		CoverPath:   base + "/cover.jpg",
		SpritePath:  base + "/sprites.vtt",
		SpriteCount: len(spriteFiles),
	}, nil
}

func listSpriteFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("vod thumbnails: read output dir: %w", err)
	}
	names := make([]string, 0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "sprite_") || !strings.HasSuffix(strings.ToLower(name), ".jpg") {
			continue
		}
		if strings.Contains(name, "%") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || info.Size() == 0 {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// ExecuteHeatUpgrade is the Temporal activity entrypoint for
// VodHeatUpgradeWorkflow. It only adds HQ renditions and atomically rewrites
// master.m3u8 without interrupting the already-READY base ladder.
func (a *VodTranscodeActivity) ExecuteHeatUpgrade(ctx context.Context, input biz.VodTranscodeInput) error {
	if a == nil {
		return fmt.Errorf("vod heat upgrade activity is nil")
	}
	if strings.TrimSpace(input.VideoID) == "" || strings.TrimSpace(input.RawObjectKey) == "" {
		return temporal.NewNonRetryableApplicationError(
			"vod heat upgrade: video_id and raw_object_key are required",
			biz.NonRetryableTranscodeErrorType, nil,
		)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := a.runHeatUpgradePipeline(ctx, input)
	if err != nil {
		if IsScratchDiskPressureError(err) {
			log.Printf("vod heat upgrade: deferring video %s due to scratch disk pressure: %v", input.VideoID, err)
			return err
		}
		// Stage-2 errors must never mark an already-live READY video as FAILED.
		log.Printf("vod heat upgrade: video %s failed without marking READY video failed: %v", input.VideoID, err)
		if errors.Is(err, ErrMinioObjectNotFound) {
			return temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("vod heat upgrade: %s: %v", biz.RawObjectNotFoundMarker, err),
				biz.NonRetryableTranscodeErrorType, err,
			)
		}
		if isPermanentTranscodeFailure(err) {
			return nonRetryableTranscodeError(err)
		}
		return err
	}
	if err := a.reportHeatUpgradeSuccess(ctx, input, result); err != nil {
		return err
	}
	a.tagRawTranscoded(ctx, input.RawObjectKey)
	return nil
}

func nonRetryableTranscodeError(err error) error {
	if err == nil {
		return nil
	}
	return temporal.NewNonRetryableApplicationError(err.Error(), biz.NonRetryableTranscodeErrorType, err)
}

func isPermanentTranscodeFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrMinioObjectNotFound) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"ffmpeg probe found no video stream",
		"could not build abr ladder",
		"invalid input",
		"requires shaka packager",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func (a *VodTranscodeActivity) runHeatUpgradePipeline(ctx context.Context, input biz.VodTranscodeInput) (*vodPipelineResult, error) {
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
			return nil, fmt.Errorf("vod heat upgrade: create scratch root %s: %w", baseWorkDir, err)
		}
	}
	workDir, err := os.MkdirTemp(baseWorkDir, "vod-worker-"+sanitizeID(input.VideoID)+"-hq-")
	if err != nil {
		return nil, fmt.Errorf("vod heat upgrade: create workdir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	ext := filepath.Ext(strings.TrimSpace(input.RawObjectKey))
	if ext == "" {
		ext = ".mp4"
	}
	rawKey := strings.TrimLeft(strings.TrimSpace(input.RawObjectKey), "/")
	inputHost := filepath.Join(workDir, "input"+ext)
	if err := a.s3.DownloadToFile(ctx, cfg.RawBucket, rawKey, inputHost); err != nil {
		return nil, fmt.Errorf("vod heat upgrade: download raw object: %w", err)
	}

	runner := a.newRunner()
	var (
		ffmpegInput  string
		outHostDir   string
		containerDir string
	)
	if cfg.UseDocker {
		containerDir = "/tmp/vod_hq_" + sanitizeID(input.VideoID) + "_" + randomHex(4)
		if err := prepareDockerWorkdir(ctx, cfg.DockerContainer, workDir, containerDir, inputHost, "input"+ext); err != nil {
			return nil, fmt.Errorf("vod heat upgrade: prepare docker workdir: %w", err)
		}
		defer cleanupDockerWorkdir(cfg.DockerContainer, containerDir)
		ffmpegInput = path.Join(containerDir, "input"+ext)
		outHostDir = filepath.Join(workDir, "out")
	} else {
		outHostDir = filepath.Join(workDir, "out")
		if err := os.MkdirAll(outHostDir, 0o755); err != nil {
			return nil, fmt.Errorf("vod heat upgrade: mkdir output dir: %w", err)
		}
		ffmpegInput = inputHost
	}

	meta, probeErr := probeProductionMedia(ctx, cfg, runner, ffmpegInput)
	if probeErr != nil {
		return nil, fmt.Errorf("vod heat upgrade: ffmpeg probe found no video stream: %w", probeErr)
	}
	if meta.Width <= 0 || meta.Height <= 0 {
		return nil, fmt.Errorf("vod heat upgrade: ffmpeg probe found no video stream")
	}
	if meta.ProbeDegraded {
		log.Printf("vod heat upgrade: video %s probe degraded (duration_ms=%d width=%d height=%d)",
			input.VideoID, meta.DurationMs, meta.Width, meta.Height)
	}
	durationMs := meta.DurationMs
	watermarkSeed := deriveForensicWatermarkSeed(input.VideoID)

	enableHEVC := cfg.HQEnableHEVC || input.EnableHEVC
	rungs := buildABRLadderForTier(meta, "hq", enableHEVC)
	preset := effectiveFFmpegPreset(cfg)
	runtimeOpts := encodeRuntimeOpts{
		Preset:    preset,
		UseNVENC:  cfg.UseNVENC || input.UseNVENC,
		Threads:   effectiveFFmpegThreads(cfg),
		GOPFrames: computeGOPFrames(meta.FrameRate, 2.0),
	}
	successRungs := make([]abrRung, 0, len(rungs))
	if len(rungs) > 0 {
		cmafDir := outHostDir
		if cfg.UseDocker {
			cmafDir = containerDir
		}
		for i := range rungs {
			rung := rungs[i]
			if err := encodeABRRungWithOpts(ctx, runner, cmafDir, ffmpegInput, meta, &rung, runtimeOpts, watermarkSeed); err != nil {
				if isHEVCCodec(rung.Codec) || strings.HasSuffix(strings.ToLower(rung.Quality), "_hevc") {
					log.Printf("vod heat upgrade: HEVC rung %s failed, skipping without blocking H.264: %v", rung.Quality, err)
					if cleanErr := runner.RemoveRungDir(ctx, cmafDir, rung.Quality); cleanErr != nil {
						log.Printf("vod heat upgrade: cleanup failed HEVC rung %s warning: %v", rung.Quality, cleanErr)
					}
					continue
				}
				return nil, fmt.Errorf("vod heat upgrade: encode rung %s: %w", rung.Quality, err)
			}
			successRungs = append(successRungs, rung)
		}
		if len(successRungs) == 0 {
			return nil, fmt.Errorf("vod heat upgrade: no HQ rungs were encoded")
		}
		if cfg.UseDocker {
			if err := copyDockerOutput(ctx, cfg.DockerContainer, containerDir, outHostDir); err != nil {
				return nil, fmt.Errorf("vod heat upgrade: copy output from container: %w", err)
			}
		}
		if err := validateHQOutputs(outHostDir, successRungs); err != nil {
			return nil, err
		}
		if err := ValidateABRRenditionAlignment(outHostDir, successRungs); err != nil {
			return nil, fmt.Errorf("vod heat upgrade: %w", err)
		}

		vodBucket := strings.Trim(cfg.VodBucket, "/")
		if vodBucket == "" {
			vodBucket = "vod-media"
		}
		items := make([]uploadItem, 0)
		seenRelKey := make(map[string]struct{})
		for _, rung := range successRungs {
			rungDir := filepath.Join(outHostDir, filepath.FromSlash(rung.Quality))
			walkErr := filepath.WalkDir(rungDir, func(localPath string, entry fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if entry.IsDir() {
					return nil
				}
				stat, statErr := entry.Info()
				if statErr != nil || stat.Size() == 0 {
					return nil
				}
				relPath, err := filepath.Rel(outHostDir, localPath)
				if err != nil {
					return err
				}
				relKey := filepath.ToSlash(relPath)
				if _, exists := seenRelKey[relKey]; exists {
					return nil
				}
				seenRelKey[relKey] = struct{}{}
				objectKey := input.VideoID + "/" + relKey
				items = append(items, uploadItem{
					RelKey:    relKey,
					LocalPath: localPath,
					ObjectKey: objectKey,
				})
				return nil
			})
			if walkErr != nil {
				return nil, walkErr
			}
		}
		if err := uploadFilesConcurrently(ctx, items, effectiveUploadConcurrency(cfg), func(uploadCtx context.Context, item uploadItem) error {
			if err := a.s3.UploadFile(uploadCtx, vodBucket, item.ObjectKey, item.LocalPath, detectObjectContentType(item.LocalPath)); err != nil {
				return fmt.Errorf("vod heat upgrade: upload %s: %w", item.ObjectKey, err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		uploaded := make(map[string]struct{}, len(items))
		for _, item := range items {
			uploaded[item.RelKey] = struct{}{}
		}
		if err := validateUploadedHQOutputs(uploaded, successRungs); err != nil {
			return nil, err
		}

		vodBucket = strings.Trim(cfg.VodBucket, "/")
		if vodBucket == "" {
			vodBucket = "vod-media"
		}
		masterKey := input.VideoID + "/master.m3u8"
		existingContent := ""
		if data, err := a.s3.DownloadBytes(ctx, vodBucket, masterKey); err != nil {
			if !errors.Is(err, ErrMinioObjectNotFound) {
				return nil, fmt.Errorf("vod heat upgrade: download existing master playlist: %w", err)
			}
		} else {
			existingContent = string(data)
		}
		existingRungs := parseMasterPlaylistRungs(existingContent)
		merged := mergeABRLadders(existingRungs, successRungs)
		if len(merged) == 0 {
			return nil, fmt.Errorf("vod heat upgrade: merged master playlist has no rungs")
		}
		rendered := renderMasterPlaylist(merged)
		if err := os.WriteFile(filepath.Join(outHostDir, "master.m3u8"), []byte(rendered), 0o644); err != nil {
			return nil, fmt.Errorf("vod heat upgrade: write merged master playlist: %w", err)
		}
		if err := a.s3.UploadBytes(ctx, vodBucket, masterKey, []byte(rendered), detectObjectContentType("master.m3u8")); err != nil {
			return nil, fmt.Errorf("vod heat upgrade: overwrite master playlist: %w", err)
		}
	}

	vodBucket := strings.Trim(cfg.VodBucket, "/")
	if vodBucket == "" {
		vodBucket = "vod-media"
	}
	base := "/" + vodBucket + "/" + input.VideoID
	return &vodPipelineResult{
		DurationMs:       durationMs,
		Width:            meta.Width,
		Height:           meta.Height,
		Codec:            meta.Codec,
		CoverPath:        base + "/cover.jpg",
		SpritePath:       base + "/sprites.vtt",
		HlsManifestPath:  base + "/master.m3u8",
		DashManifestPath: "",
		Rungs:            successRungs,
		WatermarkSeed:    watermarkSeed,
		ProbeDegraded:    meta.ProbeDegraded,
	}, nil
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

	packagerBin := resolvePackagerBin(cfg)
	packagerAvailable := a.packagerAvailable(packagerBin)
	if input.EnableDRM && !packagerAvailable {
		return nil, fmt.Errorf("vod transcode: enable_drm=true requires shaka packager binary %q (configure VOD_PACKAGER_BIN or install packager); refusing to emit plaintext stream with drm_enabled=true", packagerBin)
	}

	ext := filepath.Ext(strings.TrimSpace(input.RawObjectKey))
	if ext == "" {
		ext = ".mp4"
	}
	rawKey := strings.TrimLeft(strings.TrimSpace(input.RawObjectKey), "/")
	inputHost := filepath.Join(workDir, "input"+ext)
	if err := a.s3.DownloadToFile(ctx, cfg.RawBucket, rawKey, inputHost); err != nil {
		return nil, fmt.Errorf("vod transcode: download raw object: %w", err)
	}

	runner := a.newRunner()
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

	// 1. Probe duration, resolution, frame rate and video codec using ffprobe
	//    JSON first, falling back to ffmpeg stderr only on probe failure.
	meta, probeErr := probeProductionMedia(ctx, cfg, runner, ffmpegInput)
	if probeErr != nil {
		return nil, fmt.Errorf("vod transcode: ffmpeg probe found no video stream: %w", probeErr)
	}
	if meta.Width <= 0 || meta.Height <= 0 {
		return nil, fmt.Errorf("vod transcode: ffmpeg probe found no video stream")
	}
	if meta.ProbeDegraded {
		log.Printf("vod transcode: video %s probe degraded (duration_ms=%d width=%d height=%d); refusing to fabricate duration",
			input.VideoID, meta.DurationMs, meta.Width, meta.Height)
	}
	durationMs := meta.DurationMs
	durationSec := float64(durationMs) / 1000.0
	watermarkSeed := deriveForensicWatermarkSeed(input.VideoID)

	if !input.SkipThumbnails {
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
		// The parallel VodThumbnailActivity now owns multi-sheet sprites + sprites.vtt;
		// this local legacy path is retained when SkipThumbnails is false.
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
	}

	// 4. Package a Multi-Bitrate ABR CMAF ladder. Prefer Shaka Packager
	//    (single CMAF .m4s set + real manifest.mpd + master.m3u8, with CBCS
	//    encryption when DRM is requested). When no packager binary is
	//    available a non-DRM video falls back to the FFmpeg MOT HLS-only fast
	//    path with DashManifestPath intentionally left empty.
	cmafDir := outHostDir
	if cfg.UseDocker {
		cmafDir = containerDir
	}
	rungs := buildABRLadderForTier(meta, input.Tier, cfg.HQEnableHEVC || input.EnableHEVC)
	if len(rungs) == 0 {
		return nil, fmt.Errorf("vod transcode: could not build ABR ladder from %dx%d source", meta.Width, meta.Height)
	}
	preset := effectiveFFmpegPreset(cfg)
	runtimeOpts := encodeRuntimeOpts{
		Preset:    preset,
		UseNVENC:  cfg.UseNVENC || input.UseNVENC,
		Threads:   effectiveFFmpegThreads(cfg),
		GOPFrames: computeGOPFrames(meta.FrameRate, 2.0),
	}
	var (
		shakaPackaged bool
		dashRelPath   string
		hlsRelPath    string
	)
	if packagerAvailable {
		dashRel, hlsRel, shakaErr := a.packageWithShaka(
			ctx, runner, cfg, input, ffmpegInput, outHostDir, containerDir, meta, rungs, preset, watermarkSeed,
		)
		if shakaErr == nil {
			shakaPackaged = true
			dashRelPath = dashRel
			hlsRelPath = hlsRel
		} else if input.EnableDRM {
			return nil, fmt.Errorf("vod transcode: DRM packaging failed (fail-closed): %w", shakaErr)
		} else {
			log.Printf("vod transcode: shaka packaging failed, falling back to FFmpeg HLS-only path: %v", shakaErr)
		}
	}

	if !shakaPackaged {
		if err := encodeMOTRungsWithOpts(ctx, runner, cmafDir, ffmpegInput, meta, rungs, runtimeOpts, watermarkSeed); err != nil {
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
		if err := ValidateABRRenditionAlignment(outHostDir, rungs); err != nil {
			return nil, err
		}
		if err := validateTranscodeOutputs(outHostDir, rungs, input.SkipThumbnails); err != nil {
			return nil, err
		}
		hlsRelPath = "master.m3u8"
		dashRelPath = ""
	}

	// 5. Stream all generated artifacts to MinIO vod-media/<videoId>/ preserving
	//    the nested <quality>/ layout.
	items := make([]uploadItem, 0)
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
		items = append(items, uploadItem{
			RelKey:    relKey,
			LocalPath: localPath,
			ObjectKey: objectKey,
		})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	if err := uploadFilesConcurrently(ctx, items, effectiveUploadConcurrency(cfg), func(uploadCtx context.Context, item uploadItem) error {
		if err := a.s3.UploadFile(uploadCtx, cfg.VodBucket, item.ObjectKey, item.LocalPath, detectObjectContentType(item.LocalPath)); err != nil {
			return fmt.Errorf("vod transcode: upload %s: %w", item.ObjectKey, err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	uploaded := make(map[string]struct{}, len(items))
	for _, item := range items {
		uploaded[item.RelKey] = struct{}{}
	}
	if shakaPackaged {
		if err := validateUploadedShakaOutputs(uploaded, hlsRelPath, dashRelPath, input.SkipThumbnails); err != nil {
			return nil, err
		}
	} else {
		if err := validateUploadedOutputsWithSkip(uploaded, rungs, input.SkipThumbnails); err != nil {
			return nil, err
		}
	}

	base := "/" + strings.Trim(cfg.VodBucket, "/") + "/" + input.VideoID
	dashManifestPath := ""
	if shakaPackaged && dashRelPath != "" {
		dashManifestPath = base + "/" + filepath.ToSlash(dashRelPath)
	}
	spritePathResult := base + "/sprite.jpg"
	if input.SkipThumbnails {
		spritePathResult = base + "/sprites.vtt"
	}
	result := &vodPipelineResult{
		DurationMs:       durationMs,
		Width:            meta.Width,
		Height:           meta.Height,
		Codec:            meta.Codec,
		CoverPath:        base + "/cover.jpg",
		SpritePath:       spritePathResult,
		HlsManifestPath:  base + "/" + filepath.ToSlash(hlsRelPath),
		DashManifestPath: dashManifestPath,
		Rungs:            rungs,
		WatermarkSeed:    watermarkSeed,
		ProbeDegraded:    meta.ProbeDegraded,
		ShakaPackaged:    shakaPackaged,
	}
	return result, nil
}

func deriveForensicWatermarkSeed(videoID string) string {
	trimmed := strings.TrimSpace(videoID)
	if trimmed == "" {
		trimmed = "unknown"
	}
	sum := sha256.Sum256([]byte("vod-forensic-watermark:" + trimmed))
	return hex.EncodeToString(sum[:16])
}

func runFFprobeJSONProbe(ctx context.Context, cfg VODPipelineConfig, inputPath string) (probeMetadata, error) {
	if strings.TrimSpace(inputPath) == "" {
		return probeMetadata{ProbeDegraded: true}, fmt.Errorf("ffprobe: input path is empty")
	}
	bin := strings.TrimSpace(cfg.FFprobeBin)
	if bin == "" {
		bin = defaultFFprobeBin
	}
	args := BuildProbeArgs(inputPath)
	var cmd *exec.Cmd
	if cfg.UseDocker && strings.TrimSpace(cfg.DockerContainer) != "" {
		dockerArgs := append([]string{"exec", cfg.DockerContainer, bin}, args...)
		cmd = exec.CommandContext(ctx, "docker", dockerArgs...)
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
	}
	out, err := cmd.Output()
	if err != nil {
		return probeMetadata{ProbeDegraded: true}, fmt.Errorf("ffprobe json probe failed: %w", err)
	}
	meta, err := ParseFFprobeJSON(out)
	if err != nil {
		return meta, err
	}
	return meta, nil
}

// probeProductionMedia prefers ffprobe JSON metadata and only falls back to
// ffmpeg stderr parsing when the JSON probe fails or returns incomplete fields.
// If real duration or resolution still cannot be parsed it marks ProbeDegraded
// instead of fabricating placeholder metadata.
func probeProductionMedia(ctx context.Context, cfg VODPipelineConfig, runner *ffmpegRunner, inputPath string) (probeMetadata, error) {
	meta, jsonErr := runFFprobeJSONProbe(ctx, cfg, inputPath)
	if jsonErr == nil && !meta.ProbeDegraded {
		return meta, nil
	}

	var fallbackOutput []byte
	var fallbackErr error
	if runner != nil {
		fallbackOutput, fallbackErr = runner.Run(ctx, "-hide_banner", "-i", inputPath)
	}
	fallback := parseProbeMetadata(string(fallbackOutput))
	if meta.Width <= 0 {
		meta.Width = fallback.Width
	}
	if meta.Height <= 0 {
		meta.Height = fallback.Height
	}
	if meta.DurationMs <= 0 {
		meta.DurationMs = fallback.DurationMs
	}
	if meta.Codec == "" {
		meta.Codec = fallback.Codec
	}
	if meta.FrameRate <= 0 {
		meta.FrameRate = fallback.FrameRate
	}
	if !meta.HasAudio {
		meta.HasAudio = fallback.HasAudio
	}
	meta.ProbeDegraded = meta.DurationMs <= 0 || meta.Width <= 0 || meta.Height <= 0
	if meta.Width <= 0 || meta.Height <= 0 {
		if fallbackErr != nil && jsonErr != nil {
			return meta, fmt.Errorf("ffprobe: %v; ffmpeg: %v", jsonErr, fallbackErr)
		}
		return meta, fmt.Errorf("could not parse video resolution from probe output: %s", truncateForLog(string(fallbackOutput), 512))
	}
	return meta, nil
}

func resolvePackagerBin(cfg VODPipelineConfig) string {
	if bin := strings.TrimSpace(cfg.PackagerBin); bin != "" {
		return bin
	}
	return "packager"
}

func (a *VodTranscodeActivity) packagerAvailable(bin string) bool {
	if strings.TrimSpace(bin) == "" {
		return false
	}
	lookup := exec.LookPath
	if a != nil && a.packagerLookPath != nil {
		lookup = a.packagerLookPath
	}
	_, err := lookup(bin)
	return err == nil
}

func (a *VodTranscodeActivity) runPackagerCommand(ctx context.Context, bin string, args ...string) error {
	var (
		out []byte
		err error
	)
	if a != nil && a.packagerRunFn != nil {
		out, err = a.packagerRunFn(ctx, bin, args...)
	} else {
		out, err = exec.CommandContext(ctx, bin, args...).CombinedOutput()
	}
	if err != nil {
		return fmt.Errorf("shaka packager failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func verifyNonEmptyFile(filePath string) error {
	stat, err := os.Stat(filePath)
	if err != nil {
		return err
	}
	if stat.IsDir() || stat.Size() == 0 {
		return fmt.Errorf("%s is empty", filePath)
	}
	return nil
}

func copyDockerPathFromContainer(ctx context.Context, container, src, dst string) error {
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "docker", "cp", container+":"+src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker cp %s: %w: %s", src, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func copyDockerFileFromContainer(ctx context.Context, container, src, dst string) error {
	out, err := exec.CommandContext(ctx, "docker", "cp", container+":"+src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker cp %s: %w: %s", src, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// packageWithShaka encodes aligned intermediate MP4 rungs with watermark
// metadata/filter then invokes Shaka Packager to produce a single CMAF segment
// set plus manifest.mpd and master.m3u8 (CBCS encrypted when DRM is enabled).
func (a *VodTranscodeActivity) packageWithShaka(
	ctx context.Context,
	runner *ffmpegRunner,
	cfg VODPipelineConfig,
	input biz.VodTranscodeInput,
	ffmpegInput, outHostDir, containerDir string,
	meta probeMetadata,
	rungs []abrRung,
	preset, watermarkSeed string,
) (dashRel, hlsRel string, err error) {
	if len(rungs) == 0 {
		return "", "", fmt.Errorf("shaka packaging: no rungs to package")
	}
	runtimeOpts := encodeRuntimeOpts{
		Preset:    preset,
		UseNVENC:  cfg.UseNVENC || input.UseNVENC,
		Threads:   effectiveFFmpegThreads(cfg),
		GOPFrames: computeGOPFrames(meta.FrameRate, 2.0),
		VideoOnly: true,
	}
	if runtimeOpts.UseNVENC && !cfg.UseDocker {
		runtimeOpts.CUDAPipeline = true
	}
	hostMP4Dir := filepath.Join(outHostDir, "shaka-input")
	const containerMP4Rel = "shaka-input"
	encodeDir := hostMP4Dir
	if cfg.UseDocker {
		encodeDir = path.Join(containerDir, containerMP4Rel)
		if err := runner.EnsureDir(ctx, containerDir, containerMP4Rel); err != nil {
			return "", "", fmt.Errorf("prepare container shaka input dir: %w", err)
		}
	} else {
		if err := os.RemoveAll(hostMP4Dir); err != nil {
			return "", "", err
		}
		if err := os.MkdirAll(hostMP4Dir, 0o755); err != nil {
			return "", "", fmt.Errorf("prepare shaka input dir: %w", err)
		}
	}
	if runtimeOpts.CUDAPipeline && strings.TrimSpace(watermarkSeed) != "" {
		tag := biz.EncodeForensicTag(strings.TrimSpace(watermarkSeed), biz.DefaultForensicBatchID)
		watermarkPNGPath := filepath.Join(hostMP4Dir, "watermark.png")
		if err := biz.WriteBlindWatermarkPNG(tag, watermarkPNGPath); err != nil {
			// Degrade gracefully to the CPU-filter/half-GPU path when the PNG
			// cannot be materialized; never block transcoding.
			log.Printf("vod transcode: pre-render CUDA blind watermark PNG failed, disabling CUDA zero-copy pipeline: %v", err)
			runtimeOpts.CUDAPipeline = false
			runtimeOpts.WatermarkPNGPath = ""
		} else {
			runtimeOpts.WatermarkPNGPath = watermarkPNGPath
		}
	}
	defer func() {
		if cfg.UseDocker {
			_ = runner.RemoveRungDir(ctx, containerDir, containerMP4Rel)
		}
		_ = os.RemoveAll(hostMP4Dir)
	}()

	mp4sHost := make([]string, 0, len(rungs))
	for _, rung := range rungs {
		name := rung.Quality + ".mp4"
		var outPath string
		if cfg.UseDocker {
			outPath = path.Join(encodeDir, name)
		} else {
			outPath = filepath.Join(encodeDir, name)
		}
		if err := encodeShakaIntermediateMP4(ctx, runner, cfg, encodeDir, outPath, ffmpegInput, rung, runtimeOpts, watermarkSeed); err != nil {
			return "", "", fmt.Errorf("encode %s intermediate mp4: %w", rung.Quality, err)
		}
		mp4sHost = append(mp4sHost, filepath.Join(hostMP4Dir, name))
	}
	audioMP4Host := ""
	if meta.HasAudio || meta.ProbeDegraded {
		audioName := "audio.mp4"
		var audioOutPath string
		if cfg.UseDocker {
			audioOutPath = path.Join(encodeDir, audioName)
		} else {
			audioOutPath = filepath.Join(encodeDir, audioName)
		}
		if err := encodeShakaAudioMP4WithMeta(ctx, runner, cfg, encodeDir, audioOutPath, ffmpegInput, meta); err != nil {
			if meta.HasAudio {
				return "", "", fmt.Errorf("encode audio intermediate mp4: %w", err)
			}
			log.Printf("vod transcode: degraded probe audio extraction skipped (silent source): %v", err)
		} else {
			audioMP4Host = filepath.Join(hostMP4Dir, audioName)
		}
	}
	if cfg.UseDocker {
		if err := copyDockerPathFromContainer(ctx, cfg.DockerContainer, path.Join(containerDir, containerMP4Rel), hostMP4Dir); err != nil {
			return "", "", fmt.Errorf("copy intermediate mp4 from container: %w", err)
		}
		if !input.SkipThumbnails {
			for _, name := range []string{"cover.jpg", "sprite.jpg"} {
				if err := copyDockerFileFromContainer(ctx, cfg.DockerContainer, path.Join(containerDir, name), filepath.Join(outHostDir, name)); err != nil {
					return "", "", fmt.Errorf("copy %s from container: %w", name, err)
				}
			}
		}
	}

	packagerArgs, dashPath, hlsPath, err := BuildProductionPackagerArgsSeparated(
		mp4sHost, audioMP4Host, outHostDir, input.EnableDRM, input.VideoID, "", "", cfg.EnableClearKey,
	)
	if err != nil {
		return "", "", err
	}
	if err := a.runPackagerCommand(ctx, resolvePackagerBin(cfg), packagerArgs...); err != nil {
		return "", "", err
	}
	if input.EnableDRM && cfg.EnableClearKey {
		keyIDHex, _ := DeriveProductionDRMKeys(strings.TrimSpace(input.VideoID))
		if err := InjectClearKeyHLSKeyTags(filepath.Dir(dashPath), keyIDHex); err != nil {
			return "", "", fmt.Errorf("clearkey HLS key tag injection failed: %w", err)
		}
	}
	if err := verifyNonEmptyFile(dashPath); err != nil {
		return "", "", fmt.Errorf("shaka DASH manifest validation failed: %w", err)
	}
	if err := verifyNonEmptyFile(hlsPath); err != nil {
		return "", "", fmt.Errorf("shaka HLS master validation failed: %w", err)
	}
	dashRel, err = filepath.Rel(outHostDir, dashPath)
	if err != nil {
		return "", "", err
	}
	hlsRel, err = filepath.Rel(outHostDir, hlsPath)
	if err != nil {
		return "", "", err
	}
	return filepath.ToSlash(dashRel), filepath.ToSlash(hlsRel), nil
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

func (a *VodTranscodeActivity) newRunner() *ffmpegRunner {
	if a != nil && a.runner != nil {
		return a.runner
	}
	cfg := VODPipelineConfig{}
	if a != nil {
		cfg = a.cfg
	}
	return &ffmpegRunner{cfg: cfg}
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
		Stage:            transcodeStageForInput(input),
		DurationMs:       result.DurationMs,
		CoverPath:        result.CoverPath,
		SpritePath:       result.SpritePath,
		DashManifestPath: result.DashManifestPath,
		HlsManifestPath:  result.HlsManifestPath,
		DrmEnabled:       input.EnableDRM,
		WatermarkSeed:    result.WatermarkSeed,
		Profiles:         profiles,
	}); err != nil {
		return fmt.Errorf("vod transcode: UpdateTranscodeResult callback failed: %w", err)
	}
	// Stage-1 fast publish of a >=1080p source keeps the raw object within the
	// standard 7-day retention window so the stage-2 HQ upgrade can re-read it.
	if input.Tier == "fast" && result != nil && result.Height >= 1080 {
		return nil
	}
	a.tagRawTranscoded(ctx, input.RawObjectKey)
	return nil
}

func transcodeStageForInput(input biz.VodTranscodeInput) string {
	switch strings.ToLower(strings.TrimSpace(input.Tier)) {
	case "fast":
		return "fast"
	case "hq":
		return "hq"
	default:
		return "standard"
	}
}

// Moderate is the independent post-transcode moderation activity. It calls
// media-vod's SubmitModeration RPC to move an AUDITING video to READY or
// BLOCKED. Any RPC/auditor failure is returned so Temporal retries and the
// video stays fail-closed in AUDITING.
func (a *VodTranscodeActivity) Moderate(ctx context.Context, input biz.VodTranscodeInput) error {
	if a == nil {
		return fmt.Errorf("vod moderation activity is nil")
	}
	videoID := strings.TrimSpace(input.VideoID)
	if videoID == "" {
		return temporal.NewNonRetryableApplicationError(
			"vod moderation: video_id is required",
			biz.NonRetryableTranscodeErrorType, nil,
		)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	conn, vodClient, err := dialVodGRPC(a.cfg.VODGRPCAddr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := vodClient.SubmitModeration(callCtx, &vodv1.SubmitModerationRequest{
		VideoId: videoID,
	})
	if err != nil {
		log.Printf("vod moderation: video %s failed moderation (fail-closed, video remains AUDITING): %v", videoID, err)
		return fmt.Errorf("vod moderation: SubmitModeration callback failed: %w", err)
	}
	log.Printf("vod moderation: video %s moderation finished status=%s audit_status=%s reason=%q",
		videoID, resp.GetStatus(), resp.GetAuditStatus(), resp.GetReason())
	return nil
}

// ReportTranscodeFailed is invoked by the workflow exactly once after the
// transcode activity exhausts retries or fails non-retryably.
func (a *VodTranscodeActivity) ReportTranscodeFailed(ctx context.Context, input biz.VodTranscodeFailureInput) error {
	if a == nil {
		return fmt.Errorf("vod transcode activity is nil")
	}
	videoID := strings.TrimSpace(input.VideoID)
	if videoID == "" {
		return temporal.NewNonRetryableApplicationError(
			"vod transcode failure report: video_id is required",
			biz.NonRetryableTranscodeErrorType, nil,
		)
	}
	conn, vodClient, err := dialVodGRPC(a.cfg.VODGRPCAddr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	callCtx, cancel := context.WithTimeout(base, 15*time.Second)
	defer cancel()
	if _, err := vodClient.UpdateTranscodeResult(callCtx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:      videoID,
		Success:      false,
		ErrorMessage: input.ErrorMessage,
	}); err != nil {
		return fmt.Errorf("vod transcode: report failure callback failed: %w", err)
	}
	return nil
}

// ReportHeatUpgradeFailed notifies media-vod to release or permanently disable
// a stuck HQ_QUEUED stage after the heat upgrade activity terminally fails.
func (a *VodTranscodeActivity) ReportHeatUpgradeFailed(ctx context.Context, input biz.VodHeatUpgradeFailureInput) error {
	if a == nil {
		return fmt.Errorf("vod heat upgrade activity is nil")
	}
	videoID := strings.TrimSpace(input.VideoID)
	if videoID == "" {
		return temporal.NewNonRetryableApplicationError(
			"vod heat upgrade failure report: video_id is required",
			biz.NonRetryableTranscodeErrorType, nil,
		)
	}
	conn, vodClient, err := dialVodGRPC(a.cfg.VODGRPCAddr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	callCtx, cancel := context.WithTimeout(base, 15*time.Second)
	defer cancel()
	if _, err := vodClient.ReleaseHQUpgrade(callCtx, &vodv1.ReleaseHQUpgradeRequest{
		VideoId:   videoID,
		Permanent: input.Permanent,
		Reason:    input.Reason,
	}); err != nil {
		return fmt.Errorf("vod heat upgrade: ReleaseHQUpgrade callback failed: %w", err)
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

func (a *VodTranscodeActivity) reportHeatUpgradeSuccess(ctx context.Context, input biz.VodTranscodeInput, result *vodPipelineResult) error {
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
	var profiles []*commonv1.MediaProfile
	if result != nil && len(result.Rungs) > 0 {
		profiles = buildResultProfiles(base, result)
	}
	req := &vodv1.UpdateTranscodeResultRequest{
		VideoId:    input.VideoID,
		Success:    true,
		Stage:      "hq",
		DrmEnabled: input.EnableDRM,
		Profiles:   profiles,
	}
	if result != nil {
		req.DurationMs = result.DurationMs
		req.CoverPath = result.CoverPath
		req.SpritePath = result.SpritePath
		req.DashManifestPath = result.DashManifestPath
		req.HlsManifestPath = result.HlsManifestPath
		req.WatermarkSeed = result.WatermarkSeed
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := vodClient.UpdateTranscodeResult(callCtx, req); err != nil {
		return fmt.Errorf("vod heat upgrade: UpdateTranscodeResult callback failed: %w", err)
	}
	// Deliberately no ApplyModerationResult for stage-2: the video is already
	// approved and live.
	return nil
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
// without ever upscaling. Every rung is re-encoded so all renditions share the
// same closed-GOP, keyframe grid and zero-based timestamps (BUG-001: stream copy
// on the top rung followed the source GOP/PTS and broke cross-rung alignment).
func buildABRLadder(meta probeMetadata) []abrRung {
	if meta.Width <= 0 || meta.Height <= 0 {
		return nil
	}
	srcH := meta.Height
	switch {
	case srcH >= 1080:
		return []abrRung{
			newABRRung(meta, "1080p", 1080, 5000, false),
			newABRRung(meta, "720p", 720, 2500, false),
			newABRRung(meta, "480p", 480, 1000, false),
		}
	case srcH >= 720:
		return []abrRung{
			newABRRung(meta, "720p", 720, 2500, false),
			newABRRung(meta, "480p", 480, 1000, false),
		}
	case srcH >= 480:
		return []abrRung{
			newABRRung(meta, "480p", 480, 1000, false),
			newABRRung(meta, "360p", 360, 600, false),
		}
	default:
		return []abrRung{
			newABRRung(meta, qualityLabel(srcH), srcH, 600, false),
		}
	}
}

func sourceCopyCapability(meta probeMetadata) (bool, string) {
	canCopy := isH264Codec(meta.Codec) || isHEVCCodec(meta.Codec)
	copyCodec := "h264"
	if isHEVCCodec(meta.Codec) {
		copyCodec = "h265"
	}
	return canCopy, copyCodec
}

func newABRRung(meta probeMetadata, quality string, targetH, bitrateKbps int32, copyVideo bool) abrRung {
	srcW, srcH := meta.Width, meta.Height
	rung := abrRung{
		Quality:     quality,
		BitrateKbps: bitrateKbps,
		CopyVideo:   copyVideo,
		Codec:       "h264",
	}
	if copyVideo {
		_, copyCodec := sourceCopyCapability(meta)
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

func newTranscodedRung(meta probeMetadata, quality string, targetH, bitrateKbps int32, codec string) abrRung {
	rung := newABRRung(meta, quality, targetH, bitrateKbps, false)
	if strings.TrimSpace(codec) != "" {
		rung.Codec = codec
	}
	return rung
}

func hevcBitrateFor(baseBitrateKbps int32) int32 {
	if baseBitrateKbps <= 0 {
		return 600
	}
	scaled := int32(math.Round(float64(baseBitrateKbps) * 0.7))
	if scaled < 1 {
		return 1
	}
	return scaled
}

// buildABRLadderForTier selects the ladder for a two-stage tiered transcode:
//
//	""     -> legacy full ladder (identical to buildABRLadder)
//	"fast" -> stage-1 quick-publish ladder (720p+480p for >=1080p sources)
//	"hq"   -> stage-2 HQ ladder (1080p + optional 1080p_hevc / native HEVC)
func buildABRLadderForTier(meta probeMetadata, tier string, enableHEVC bool) []abrRung {
	if meta.Width <= 0 || meta.Height <= 0 {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "":
		return buildABRLadder(meta)
	case "fast":
		if meta.Height >= 1080 {
			return []abrRung{
				newABRRung(meta, "720p", 720, 2500, false),
				newABRRung(meta, "480p", 480, 1000, false),
			}
		}
		return buildABRLadder(meta)
	case "hq":
		if meta.Height >= 1080 {
			rungs := []abrRung{newABRRung(meta, "1080p", 1080, 5000, false)}
			if enableHEVC {
				rungs = append(rungs, newTranscodedRung(meta, "1080p_hevc", 1080, hevcBitrateFor(5000), "h265"))
			}
			return rungs
		}
		if !enableHEVC {
			return nil
		}
		var (
			baseHeight  int32
			baseQuality string
			baseBitrate int32
		)
		switch {
		case meta.Height >= 720:
			baseHeight, baseQuality, baseBitrate = 720, "720p", 2500
		case meta.Height >= 480:
			baseHeight, baseQuality, baseBitrate = 480, "480p", 1000
		default:
			baseHeight, baseQuality, baseBitrate = meta.Height, qualityLabel(meta.Height), 600
		}
		return []abrRung{
			newTranscodedRung(meta, baseQuality+"_hevc", baseHeight, hevcBitrateFor(baseBitrate), "h265"),
		}
	default:
		return buildABRLadder(meta)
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

func watermarkFilterAndTag(watermarkSeed string) (string, string) {
	seed := strings.TrimSpace(watermarkSeed)
	if seed == "" {
		return "", ""
	}
	tag := biz.EncodeForensicTag(seed, biz.DefaultForensicBatchID)
	return biz.BuildBlindWatermarkFilter(tag), tag
}

// encodeRuntimeOpts controls encoder selection, preset and CPU thread limits
// for the production VOD FFmpeg encode paths.
type encodeRuntimeOpts struct {
	Preset           string
	UseNVENC         bool
	Threads          int
	GOPFrames        int
	VideoOnly        bool
	CUDAPipeline     bool
	WatermarkPNGPath string
}

func (o encodeRuntimeOpts) normalizedPreset() string {
	if preset := strings.TrimSpace(o.Preset); preset != "" {
		return preset
	}
	return "superfast"
}

func (o encodeRuntimeOpts) normalizedGOPFrames() int {
	if o.GOPFrames <= 0 {
		return 48
	}
	return o.GOPFrames
}

// computeGOPFrames converts a source frame rate and target GOP duration into a
// frame count aligned to the 6s segment boundary. Invalid inputs fall back to
// 24fps / 2s and the result is clamped to [24, 240].
func computeGOPFrames(frameRate float64, gopSec float64) int {
	if math.IsNaN(frameRate) || math.IsInf(frameRate, 0) || frameRate <= 0 {
		frameRate = 24.0
	}
	if math.IsNaN(gopSec) || math.IsInf(gopSec, 0) || gopSec <= 0 {
		gopSec = 2.0
	}
	frames := int(math.Round(frameRate * gopSec))
	if frames < 24 {
		frames = 24
	}
	if frames > 240 {
		frames = 240
	}
	return frames
}

// appendAlignedVideoEncodeArgsWithOpts appends the shared BUG-001/DT-020
// encoding parameters ensuring every ABR rung uses the same closed GOP, 6s
// keyframe grid, BT.709 color tags and zero-based timestamps. When NVENC is
// enabled it selects h264_nvenc/hevc_nvenc with fixed NVENC options and omits
// incompatible libx264/libx265 private params; otherwise it uses
// libx264/libx265 with an optional -threads CPU limit.
func appendAlignedVideoEncodeArgsWithOpts(args []string, codec string, opts encodeRuntimeOpts, bitrateKbps int32) []string {
	gopFrames := strconv.Itoa(opts.normalizedGOPFrames())
	if opts.UseNVENC {
		if isHEVCCodec(codec) {
			args = append(args,
				"-c:v", "hevc_nvenc",
				"-preset", "p4",
				"-rc", "vbr",
				"-no-scenecut", "1",
				"-forced-idr", "1",
				"-tag:v", "hvc1",
			)
		} else {
			args = append(args,
				"-c:v", "h264_nvenc",
				"-preset", "p4",
				"-rc", "vbr",
				"-no-scenecut", "1",
				"-forced-idr", "1",
			)
		}
		return append(args,
			"-b:v", fmt.Sprintf("%dk", bitrateKbps),
			"-maxrate", fmt.Sprintf("%dk", maxRateKbps(bitrateKbps)),
			"-bufsize", fmt.Sprintf("%dk", bitrateKbps*2),
			"-pix_fmt", "yuv420p",
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-colorspace", "bt709",
			"-avoid_negative_ts", "make_zero",
			"-g", gopFrames,
			"-keyint_min", gopFrames,
			"-force_key_frames", "expr:gte(t,n_forced*6)",
		)
	}
	preset := opts.normalizedPreset()
	if isHEVCCodec(codec) {
		args = append(args,
			"-c:v", "libx265",
			"-preset", preset,
			"-tag:v", "hvc1",
			"-flags", "+cgop",
			"-x265-params", "open-gop=0",
		)
	} else {
		args = append(args,
			"-c:v", "libx264",
			"-preset", preset,
			"-flags", "+cgop",
			"-x264-params", "open-gop=0",
		)
	}
	if opts.Threads > 0 {
		args = append(args, "-threads", strconv.Itoa(opts.Threads))
	}
	return append(args,
		"-b:v", fmt.Sprintf("%dk", bitrateKbps),
		"-maxrate", fmt.Sprintf("%dk", maxRateKbps(bitrateKbps)),
		"-bufsize", fmt.Sprintf("%dk", bitrateKbps*2),
		"-pix_fmt", "yuv420p",
		"-color_primaries", "bt709",
		"-color_trc", "bt709",
		"-colorspace", "bt709",
		"-avoid_negative_ts", "make_zero",
		"-g", gopFrames,
		"-keyint_min", gopFrames,
		"-sc_threshold", "0",
		"-force_key_frames", "expr:gte(t,n_forced*6)",
	)
}

// appendAlignedVideoEncodeArgs is the backward-compatible software-encoding
// wrapper used by existing callers and tests.
func appendAlignedVideoEncodeArgs(args []string, codec, preset string, bitrateKbps int32) []string {
	return appendAlignedVideoEncodeArgsWithOpts(args, codec, encodeRuntimeOpts{Preset: preset}, bitrateKbps)
}

func appendAlignedAudioEncodeArgs(args []string) []string {
	return append(args,
		"-c:a", "aac",
		"-b:a", "128k",
		"-ar", "48000",
		"-ac", "2",
	)
}

func buildRungVideoFilter(rung abrRung, watermarkFilter string) string {
	vf := ""
	if rung.Height > 0 {
		vf = fmt.Sprintf("scale=-2:%d", rung.Height)
	}
	if watermarkFilter != "" {
		if vf != "" {
			vf += "," + watermarkFilter
		} else {
			vf = watermarkFilter
		}
	}
	return vf
}

// buildRungCMAFArgs builds the FFmpeg command for one rung. Paths are relative
// to the CMAF root so FFmpeg writes <quality>/{index.m3u8,init.mp4,seg_*.m4s}.
// An optional watermark seed injects the blind watermark filter after scaling
// and writes the forensic tag into the output metadata.
func buildRungCMAFArgsWithOpts(inputPath string, rung abrRung, meta probeMetadata, opts encodeRuntimeOpts, watermarkSeed ...string) []string {
	opts.Preset = opts.normalizedPreset()
	seed := ""
	if len(watermarkSeed) > 0 {
		seed = watermarkSeed[0]
	}
	wmFilter, wmTag := watermarkFilterAndTag(seed)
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
		args = append(args, "-avoid_negative_ts", "make_zero")
	} else {
		if vf := buildRungVideoFilter(rung, wmFilter); vf != "" {
			args = append(args, "-vf", vf)
		}
		args = appendAlignedVideoEncodeArgsWithOpts(args, rung.Codec, opts, rung.BitrateKbps)
	}
	args = appendAlignedAudioEncodeArgs(args)
	if wmTag != "" {
		args = append(args, "-metadata", "comment=wm:"+wmTag)
	}
	args = append(args,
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

// buildRungCMAFArgs is the backward-compatible software-encoding wrapper.
func buildRungCMAFArgs(inputPath string, rung abrRung, meta probeMetadata, preset string, watermarkSeed ...string) []string {
	return buildRungCMAFArgsWithOpts(inputPath, rung, meta, encodeRuntimeOpts{Preset: preset}, watermarkSeed...)
}

// buildRungMP4Args builds the aligned intermediate MP4 transcode command used
// by the Shaka Packager production packaging path.
func buildRungMP4ArgsWithOpts(inputPath, outMP4 string, rung abrRung, opts encodeRuntimeOpts, watermarkSeed string) []string {
	opts.Preset = opts.normalizedPreset()
	wmFilter, wmTag := watermarkFilterAndTag(watermarkSeed)
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-i", inputPath,
		"-map", "0:v:0",
	}
	if !opts.VideoOnly {
		args = append(args, "-map", "0:a:0?")
	}
	if vf := buildRungVideoFilter(rung, wmFilter); vf != "" {
		args = append(args, "-vf", vf)
	}
	args = appendAlignedVideoEncodeArgsWithOpts(args, rung.Codec, opts, rung.BitrateKbps)
	if opts.VideoOnly {
		args = append(args, "-an")
	} else {
		args = appendAlignedAudioEncodeArgs(args)
	}
	if wmTag != "" {
		args = append(args, "-metadata", "comment=wm:"+wmTag)
	}
	args = append(args, "-movflags", "+faststart", outMP4)
	return args
}

// buildRungMP4CUDAArgs builds the full-link CUDA zero-copy NVENC command for
// one aligned intermediate MP4 rung. Video frames stay in CUDA device memory
// from NVDEC decode through scale_cuda / overlay_cuda / NVENC encode. BT.709
// color tags are written via bitstream metadata filters instead of CPU-side
// -pix_fmt / -colorspace options, which would force an auto_scale failure (-40)
// on CUDA hardware frames.
func buildRungMP4CUDAArgs(inputPath, outMP4 string, rung abrRung, opts encodeRuntimeOpts, watermarkSeed string) []string {
	seed := strings.TrimSpace(watermarkSeed)
	wmTag := ""
	if seed != "" {
		wmTag = biz.EncodeForensicTag(seed, biz.DefaultForensicBatchID)
	}
	scaleTarget := ""
	switch {
	case rung.Width > 0 && rung.Height > 0:
		scaleTarget = fmt.Sprintf("w=%d:h=%d", rung.Width, rung.Height)
	case rung.Height > 0:
		scaleTarget = fmt.Sprintf("w=-2:h=%d", rung.Height)
	}

	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-hwaccel", "cuda", "-hwaccel_output_format", "cuda",
		"-i", inputPath,
	}
	useOverlay := strings.TrimSpace(opts.WatermarkPNGPath) != "" && seed != ""
	if useOverlay {
		args = append(args, "-i", opts.WatermarkPNGPath)
		// overlay_cuda outputs 32px-aligned CUDA frames (e.g. 1920x1088), so
		// explicitly disable scale_cuda passthrough to force down to the
		// intended rung height even when metadata reports the same target size.
		trailingScale := "scale_cuda=format=yuv420p:passthrough=0"
		if scaleTarget != "" {
			trailingScale = "scale_cuda=" + scaleTarget + ":format=yuv420p:passthrough=0"
		}
		filter := fmt.Sprintf(
			"[0:v]scale_cuda=format=yuv420p[src];[1:v]format=yuva420p,hwupload_cuda[wm];[src][wm]overlay_cuda=x=8:y=8:eof_action=repeat[wmed];[wmed]%s[vout]",
			trailingScale,
		)
		args = append(args, "-filter_complex", filter, "-map", "[vout]")
	} else {
		vf := "scale_cuda=format=yuv420p"
		if scaleTarget != "" {
			vf = "scale_cuda=" + scaleTarget + ":format=yuv420p"
		}
		args = append(args, "-map", "0:v:0", "-vf", vf)
	}
	if !opts.VideoOnly {
		args = append(args, "-map", "0:a:0?")
	}

	gopFrames := strconv.Itoa(opts.normalizedGOPFrames())
	hevc := isHEVCCodec(rung.Codec)
	if hevc {
		args = append(args,
			"-c:v", "hevc_nvenc",
			"-preset", "p4",
			"-rc", "vbr",
			"-no-scenecut", "1",
			"-forced-idr", "1",
			"-tag:v", "hvc1",
		)
	} else {
		args = append(args,
			"-c:v", "h264_nvenc",
			"-preset", "p4",
			"-rc", "vbr",
			"-no-scenecut", "1",
			"-forced-idr", "1",
		)
	}
	args = append(args,
		"-g", gopFrames,
		"-keyint_min", gopFrames,
		"-force_key_frames", "expr:gte(t,n_forced*6)",
		"-b:v", fmt.Sprintf("%dk", rung.BitrateKbps),
		"-maxrate", fmt.Sprintf("%dk", maxRateKbps(rung.BitrateKbps)),
		"-bufsize", fmt.Sprintf("%dk", rung.BitrateKbps*2),
	)
	if hevc {
		args = append(args, "-bsf:v", "hevc_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1")
	} else {
		args = append(args, "-bsf:v", "h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1")
	}
	args = append(args, "-avoid_negative_ts", "make_zero")
	if opts.VideoOnly {
		args = append(args, "-an")
	} else {
		args = appendAlignedAudioEncodeArgs(args)
	}
	if wmTag != "" {
		args = append(args, "-metadata", "comment=wm:"+wmTag)
	}
	args = append(args, "-movflags", "+faststart", outMP4)
	return args
}

// canCopyAudioStream returns true only when the probed source audio track is
// already standard AAC 48kHz stereo at <= 320kbps (or unknown bitrate), making
// a stream copy into the separated audio.mp4 safe and lossless.
func canCopyAudioStream(meta probeMetadata) bool {
	return meta.HasAudio &&
		!meta.ProbeDegraded &&
		strings.ToLower(meta.AudioCodec) == "aac" &&
		meta.AudioSampleRate == 48000 &&
		meta.AudioChannels == 2 &&
		(meta.AudioBitrateKbps <= 0 || meta.AudioBitrateKbps <= 320)
}

// buildAudioMP4ArgsWithMeta chooses -c:a copy for compatible AAC stereo 48kHz
// sources and otherwise re-encodes to AAC 128k stereo 48kHz.
func buildAudioMP4ArgsWithMeta(inputPath, outMP4 string, meta probeMetadata) []string {
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-i", inputPath,
		"-vn", "-map", "0:a:0?",
	}
	if canCopyAudioStream(meta) {
		args = append(args, "-c:a", "copy")
	} else {
		args = append(args, "-c:a", "aac", "-b:a", "128k", "-ar", "48000", "-ac", "2")
	}
	args = append(args,
		"-avoid_negative_ts", "make_zero",
		"-movflags", "+faststart",
		outMP4,
	)
	return args
}

// buildAudioMP4Args builds the single dedicated audio encode command used by
// the separated Shaka packaging path (AAC 128k stereo 48kHz audio.mp4).
func buildAudioMP4Args(inputPath, outMP4 string) []string {
	return buildAudioMP4ArgsWithMeta(inputPath, outMP4, probeMetadata{})
}

// buildRungMP4Args is the backward-compatible software-encoding wrapper.
func buildRungMP4Args(inputPath, outMP4 string, rung abrRung, preset, watermarkSeed string) []string {
	return buildRungMP4ArgsWithOpts(inputPath, outMP4, rung, encodeRuntimeOpts{Preset: preset}, watermarkSeed)
}

// encodeRungWithRuntimeFallback runs an FFmpeg rung encode and, when NVENC
// fails (missing GPU, driver error, consumer-GPU concurrent session limit),
// cleans partial output and retries with CPU software encoding plus -threads.
func encodeRungWithRuntimeFallback(ctx context.Context, runner *ffmpegRunner, cmafDir, quality string, opts encodeRuntimeOpts, buildArgs func(encodeRuntimeOpts) []string) error {
	if runner == nil {
		return fmt.Errorf("nil ffmpeg runner")
	}
	if err := runner.EnsureDir(ctx, cmafDir, quality); err != nil {
		return fmt.Errorf("prepare rung dir: %w", err)
	}
	_, err := runner.RunInDir(ctx, cmafDir, buildArgs(opts)...)
	if err == nil {
		return nil
	}
	if !opts.UseNVENC {
		return err
	}
	log.Printf("vod transcode: NVENC encode failed for rung %s, cleaning partial output and falling back to CPU software encoding (threads=%d): %v",
		quality, opts.Threads, err)
	if cleanErr := runner.RemoveRungDir(ctx, cmafDir, quality); cleanErr != nil {
		return fmt.Errorf("NVENC encode failed (%v) and cleanup for software fallback failed: %w", err, cleanErr)
	}
	if err := runner.EnsureDir(ctx, cmafDir, quality); err != nil {
		return fmt.Errorf("NVENC encode failed (%v) and prepare software fallback rung dir failed: %w", err, err)
	}
	fallbackOpts := opts
	fallbackOpts.UseNVENC = false
	if _, retryErr := runner.RunInDir(ctx, cmafDir, buildArgs(fallbackOpts)...); retryErr != nil {
		return fmt.Errorf("NVENC encode failed (%v) and CPU software fallback failed (threads=%d): %w", err, fallbackOpts.Threads, retryErr)
	}
	return nil
}

func encodeABRRungWithOpts(ctx context.Context, runner *ffmpegRunner, cmafDir, ffmpegInput string, meta probeMetadata, rung *abrRung, opts encodeRuntimeOpts, watermarkSeed ...string) error {
	if rung == nil {
		return fmt.Errorf("nil ABR rung")
	}
	seed := ""
	if len(watermarkSeed) > 0 {
		seed = watermarkSeed[0]
	}
	if rung.CopyVideo {
		opts.UseNVENC = false
	}
	buildArgs := func(rt encodeRuntimeOpts) []string {
		return buildRungCMAFArgsWithOpts(ffmpegInput, *rung, meta, rt, seed)
	}
	if err := encodeRungWithRuntimeFallback(ctx, runner, cmafDir, rung.Quality, opts, buildArgs); err != nil {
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
		fallbackOpts := opts
		fallbackOpts.UseNVENC = false
		if _, retryErr := runner.RunInDir(ctx, cmafDir, buildRungCMAFArgsWithOpts(ffmpegInput, fallback, meta, fallbackOpts, seed)...); retryErr != nil {
			return fmt.Errorf("stream copy failed (%v) and software H.264 fallback failed: %w", err, retryErr)
		}
		rung.CopyVideo = false
		rung.Codec = "h264"
	}
	return nil
}

// encodeABRRung is the backward-compatible wrapper with software encoding.
func encodeABRRung(ctx context.Context, runner *ffmpegRunner, cmafDir, ffmpegInput string, meta probeMetadata, rung *abrRung, preset string, watermarkSeed ...string) error {
	return encodeABRRungWithOpts(ctx, runner, cmafDir, ffmpegInput, meta, rung, encodeRuntimeOpts{Preset: preset}, watermarkSeed...)
}

func removeEncodeOutputFile(ctx context.Context, cfg VODPipelineConfig, outPath string) {
	if cfg.UseDocker {
		_ = exec.CommandContext(ctx, "docker", "exec", cfg.DockerContainer, "rm", "-f", outPath).Run()
		return
	}
	_ = os.Remove(outPath)
}

// encodeShakaIntermediateMP4 encodes one aligned intermediate MP4 for Shaka
// Packager with three-level fallback: full CUDA zero-copy pipeline ->
// half-GPU (CPU decode/filter + NVENC) -> CPU software encoding.
func encodeShakaIntermediateMP4(ctx context.Context, runner *ffmpegRunner, cfg VODPipelineConfig, encodeDir, outPath, inputPath string, rung abrRung, opts encodeRuntimeOpts, watermarkSeed string) error {
	if runner == nil {
		return fmt.Errorf("nil ffmpeg runner")
	}
	if opts.UseNVENC && opts.CUDAPipeline {
		cudaOpts := opts
		cudaOpts.UseNVENC = true
		cudaOpts.CUDAPipeline = true
		_, cudaErr := runner.RunInDir(ctx, encodeDir, buildRungMP4CUDAArgs(inputPath, outPath, rung, cudaOpts, watermarkSeed)...)
		if cudaErr == nil {
			return nil
		}
		log.Printf("vod transcode: full CUDA zero-copy encode failed for rung %s, cleaning partial output and falling back to half-GPU NVENC (threads=%d): %v",
			rung.Quality, opts.Threads, cudaErr)
		removeEncodeOutputFile(ctx, cfg, outPath)

		halfOpts := opts
		halfOpts.CUDAPipeline = false
		halfOpts.UseNVENC = true
		if _, halfErr := runner.RunInDir(ctx, encodeDir, buildRungMP4ArgsWithOpts(inputPath, outPath, rung, halfOpts, watermarkSeed)...); halfErr == nil {
			return nil
		} else {
			log.Printf("vod transcode: half-GPU NVENC encode failed for rung %s, cleaning partial output and falling back to CPU software encoding (threads=%d): %v",
				rung.Quality, opts.Threads, halfErr)
			removeEncodeOutputFile(ctx, cfg, outPath)

			cpuOpts := opts
			cpuOpts.CUDAPipeline = false
			cpuOpts.UseNVENC = false
			if _, cpuErr := runner.RunInDir(ctx, encodeDir, buildRungMP4ArgsWithOpts(inputPath, outPath, rung, cpuOpts, watermarkSeed)...); cpuErr != nil {
				return fmt.Errorf("full CUDA encode failed (%v), half-GPU NVENC fallback failed (%v) and CPU software fallback failed (threads=%d): %w",
					cudaErr, halfErr, cpuOpts.Threads, cpuErr)
			}
			return nil
		}
	}
	_, err := runner.RunInDir(ctx, encodeDir, buildRungMP4ArgsWithOpts(inputPath, outPath, rung, opts, watermarkSeed)...)
	if err == nil {
		return nil
	}
	if !opts.UseNVENC {
		return err
	}
	log.Printf("vod transcode: NVENC intermediate MP4 encode failed for rung %s, cleaning partial output and falling back to CPU software encoding (threads=%d): %v",
		rung.Quality, opts.Threads, err)
	removeEncodeOutputFile(ctx, cfg, outPath)
	fallbackOpts := opts
	fallbackOpts.UseNVENC = false
	fallbackOpts.CUDAPipeline = false
	if _, retryErr := runner.RunInDir(ctx, encodeDir, buildRungMP4ArgsWithOpts(inputPath, outPath, rung, fallbackOpts, watermarkSeed)...); retryErr != nil {
		return fmt.Errorf("NVENC intermediate MP4 encode failed (%v) and CPU software fallback failed (threads=%d): %w", err, fallbackOpts.Threads, retryErr)
	}
	return nil
}

// encodeShakaAudioMP4 encodes the single shared audio.mp4 rendition used by
// the separated Shaka packaging path.
func encodeShakaAudioMP4(ctx context.Context, runner *ffmpegRunner, cfg VODPipelineConfig, encodeDir, outPath, inputPath string) error {
	return encodeShakaAudioMP4WithMeta(ctx, runner, cfg, encodeDir, outPath, inputPath, probeMetadata{})
}

// encodeShakaAudioMP4WithMeta encodes the shared audio.mp4 rendition, copying
// a compatible AAC 48kHz stereo source track and automatically falling back to
// AAC re-encoding if stream copy fails.
func encodeShakaAudioMP4WithMeta(ctx context.Context, runner *ffmpegRunner, cfg VODPipelineConfig, encodeDir, outPath, inputPath string, meta probeMetadata) error {
	if runner == nil {
		return fmt.Errorf("nil ffmpeg runner")
	}
	copyEligible := canCopyAudioStream(meta)
	if _, err := runner.RunInDir(ctx, encodeDir, buildAudioMP4ArgsWithMeta(inputPath, outPath, meta)...); err != nil {
		removeEncodeOutputFile(ctx, cfg, outPath)
		if !copyEligible {
			return err
		}
		log.Printf("vod transcode: audio stream copy failed, cleaning partial output and falling back to AAC re-encode: %v", err)
		if _, retryErr := runner.RunInDir(ctx, encodeDir, buildAudioMP4ArgsWithMeta(inputPath, outPath, probeMetadata{})...); retryErr != nil {
			removeEncodeOutputFile(ctx, cfg, outPath)
			return fmt.Errorf("audio stream copy failed (%v) and AAC re-encode fallback failed: %w", err, retryErr)
		}
	}
	return nil
}

// buildMOTCMAFArgs builds a single multi-output FFmpeg command that decodes the
// input once and uses -filter_complex split to scale N transcoded rungs in
// parallel into independent CMAF fMP4 HLS renditions. Stream-copy rungs are
// filtered out (they still use buildRungCMAFArgs). Returns nil when fewer than
// two rungs require video re-encoding.
func buildMOTCMAFArgsWithOpts(inputPath string, rungs []abrRung, opts encodeRuntimeOpts, watermarkSeed ...string) []string {
	opts.Preset = opts.normalizedPreset()
	seed := ""
	if len(watermarkSeed) > 0 {
		seed = watermarkSeed[0]
	}
	wmFilter, wmTag := watermarkFilterAndTag(seed)
	transcoded := make([]abrRung, 0, len(rungs))
	for _, rung := range rungs {
		if rung.CopyVideo {
			continue
		}
		if isHEVCCodec(rung.Codec) {
			// HEVC rungs use libx265 and are encoded per-rung so failures can
			// be gracefully skipped without blocking H.264 output.
			return nil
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
		fmt.Fprintf(&filter, ";[v%d]scale=-2:%d", i, rung.Height)
		if wmFilter != "" {
			fmt.Fprintf(&filter, ",%s", wmFilter)
		}
		fmt.Fprintf(&filter, "[out%d]", i)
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
		)
		args = appendAlignedVideoEncodeArgsWithOpts(args, "h264", opts, rung.BitrateKbps)
		args = appendAlignedAudioEncodeArgs(args)
		if wmTag != "" {
			args = append(args, "-metadata", "comment=wm:"+wmTag)
		}
		args = append(args,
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

// buildMOTCMAFArgs is the backward-compatible software-encoding wrapper.
func buildMOTCMAFArgs(inputPath string, rungs []abrRung, preset string, watermarkSeed ...string) []string {
	return buildMOTCMAFArgsWithOpts(inputPath, rungs, encodeRuntimeOpts{Preset: preset}, watermarkSeed...)
}

// encodeMOTRungs encodes stream-copy rungs with the single-rung path and runs a
// single MOT split command for two or more transcoded rungs. If the MOT command
// fails, failed rung directories are cleaned up and each rung falls back to an
// independent encodeABRRung for full compatibility.
func encodeMOTRungsWithOpts(ctx context.Context, runner *ffmpegRunner, cmafDir, ffmpegInput string, meta probeMetadata, rungs []abrRung, opts encodeRuntimeOpts, watermarkSeed ...string) error {
	if runner == nil {
		return fmt.Errorf("nil ffmpeg runner")
	}
	seed := ""
	if len(watermarkSeed) > 0 {
		seed = watermarkSeed[0]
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
		if err := encodeABRRungWithOpts(ctx, runner, cmafDir, ffmpegInput, meta, &rungs[idx], opts, seed); err != nil {
			return err
		}
	}
	if len(transcodeIdx) < 2 {
		for _, idx := range transcodeIdx {
			if err := encodeABRRungWithOpts(ctx, runner, cmafDir, ffmpegInput, meta, &rungs[idx], opts, seed); err != nil {
				return err
			}
		}
		return nil
	}

	motRungs := make([]abrRung, 0, len(transcodeIdx))
	for _, idx := range transcodeIdx {
		motRungs = append(motRungs, rungs[idx])
	}
	cleanupMOTRungs := func() {
		for _, idx := range transcodeIdx {
			if cleanErr := runner.RemoveRungDir(ctx, cmafDir, rungs[idx].Quality); cleanErr != nil {
				log.Printf("vod transcode: cleanup MOT rung %s warning: %v", rungs[idx].Quality, cleanErr)
			}
		}
	}
	attemptMOT := func(motOpts encodeRuntimeOpts) (bool, error) {
		motArgs := buildMOTCMAFArgsWithOpts(ffmpegInput, motRungs, motOpts, seed)
		if len(motArgs) == 0 {
			return false, nil
		}
		for _, idx := range transcodeIdx {
			if err := runner.EnsureDir(ctx, cmafDir, rungs[idx].Quality); err != nil {
				return true, fmt.Errorf("prepare rung dir: %w", err)
			}
		}
		_, err := runner.RunInDir(ctx, cmafDir, motArgs...)
		return true, err
	}
	attempted, err := attemptMOT(opts)
	if attempted && err == nil {
		return nil
	}
	if attempted {
		if opts.UseNVENC {
			log.Printf("vod transcode: NVENC MOT split encode failed, cleaning partial output and falling back to CPU software encoding (threads=%d): %v",
				opts.Threads, err)
		} else {
			log.Printf("vod transcode: MOT split encode failed, falling back to per-rung encode: %v", err)
		}
		cleanupMOTRungs()
		if opts.UseNVENC {
			fallbackOpts := opts
			fallbackOpts.UseNVENC = false
			retried, retryErr := attemptMOT(fallbackOpts)
			if retried && retryErr == nil {
				return nil
			}
			if retried {
				log.Printf("vod transcode: CPU software MOT split encode failed, falling back to per-rung encode: %v", retryErr)
				cleanupMOTRungs()
			}
		}
	}
	perRungOpts := opts
	perRungOpts.UseNVENC = false
	for _, idx := range transcodeIdx {
		if err := encodeABRRungWithOpts(ctx, runner, cmafDir, ffmpegInput, meta, &rungs[idx], perRungOpts, seed); err != nil {
			return err
		}
	}
	return nil
}

// encodeMOTRungs is the backward-compatible software-encoding wrapper.
func encodeMOTRungs(ctx context.Context, runner *ffmpegRunner, cmafDir, ffmpegInput string, meta probeMetadata, rungs []abrRung, preset string, watermarkSeed ...string) error {
	return encodeMOTRungsWithOpts(ctx, runner, cmafDir, ffmpegInput, meta, rungs, encodeRuntimeOpts{Preset: preset}, watermarkSeed...)
}

func normalizeABRCodec(codec, quality string) string {
	lower := strings.ToLower(strings.TrimSpace(codec))
	switch {
	case isHEVCCodec(lower) || strings.Contains(lower, "hvc1") || strings.Contains(lower, "hev1"):
		return "h265"
	case isH264Codec(lower) || strings.Contains(lower, "avc1"):
		return "h264"
	case lower == "av1" || strings.Contains(lower, "av01"):
		return "av1"
	case lower == "vp9" || strings.Contains(lower, "vp09"):
		return "vp9"
	}
	lowerQuality := strings.ToLower(strings.TrimSpace(quality))
	switch {
	case strings.HasSuffix(lowerQuality, "_hevc") || strings.HasSuffix(lowerQuality, "-hevc"):
		return "h265"
	case strings.HasSuffix(lowerQuality, "_av1") || strings.HasSuffix(lowerQuality, "-av1"):
		return "av1"
	default:
		return "h264"
	}
}

func abrRungCodecs(rung abrRung) string {
	codec := normalizeABRCodec(rung.Codec, rung.Quality)
	switch codec {
	case "h265":
		if rung.Height >= 1080 {
			return "hvc1.1.6.L120.90"
		}
		return "hvc1.1.6.L93.B0"
	case "h264":
		switch {
		case rung.Height >= 1080:
			return "avc1.640028"
		case rung.Height >= 720:
			return "avc1.64001f"
		default:
			return "avc1.4d401e"
		}
	case "av1":
		return "av01.0.08M.08"
	case "vp9":
		return "vp09.00.40.08"
	default:
		return ""
	}
}

func parseHLSAttributeList(raw string) map[string]string {
	attrs := make(map[string]string)
	for i := 0; i < len(raw); {
		for i < len(raw) && (raw[i] == ',' || raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= len(raw) {
			break
		}
		keyStart := i
		for i < len(raw) && raw[i] != '=' {
			i++
		}
		if i >= len(raw) {
			break
		}
		key := strings.ToUpper(strings.TrimSpace(raw[keyStart:i]))
		i++ // skip '='
		var value string
		if i < len(raw) && raw[i] == '"' {
			i++
			valueStart := i
			for i < len(raw) && raw[i] != '"' {
				i++
			}
			value = raw[valueStart:i]
			if i < len(raw) {
				i++
			}
		} else {
			valueStart := i
			for i < len(raw) && raw[i] != ',' {
				i++
			}
			value = strings.TrimSpace(raw[valueStart:i])
		}
		if key != "" {
			attrs[key] = value
		}
	}
	return attrs
}

func masterQualityFromURI(uri string) string {
	clean := strings.TrimSpace(uri)
	if idx := strings.IndexAny(clean, "?#"); idx >= 0 {
		clean = clean[:idx]
	}
	dir := path.Dir(clean)
	if dir == "." || dir == "/" || dir == "" {
		base := path.Base(clean)
		return strings.TrimSuffix(base, path.Ext(base))
	}
	return path.Base(dir)
}

// parseMasterPlaylistRungs parses an RFC-8216 multi-variant master playlist
// into abrRung entries, preserving NAME, RESOLUTION, BANDWIDTH and CODECS.
func parseMasterPlaylistRungs(content string) []abrRung {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	rungs := make([]abrRung, 0)
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(strings.ToUpper(line), "#EXT-X-STREAM-INF:") {
			continue
		}
		attrs := parseHLSAttributeList(line[len("#EXT-X-STREAM-INF:"):])
		uri := ""
		j := i + 1
		for ; j < len(lines); j++ {
			candidate := strings.TrimSpace(lines[j])
			if candidate == "" || strings.HasPrefix(candidate, "#") {
				continue
			}
			uri = candidate
			break
		}
		if uri == "" {
			break
		}
		i = j
		rung := abrRung{}
		if resolution := attrs["RESOLUTION"]; resolution != "" {
			parts := strings.SplitN(strings.ToLower(resolution), "x", 2)
			if len(parts) == 2 {
				if w, err := strconv.ParseInt(parts[0], 10, 32); err == nil {
					rung.Width = int32(w)
				}
				if h, err := strconv.ParseInt(parts[1], 10, 32); err == nil {
					rung.Height = int32(h)
				}
			}
		}
		if bandwidth := attrs["BANDWIDTH"]; bandwidth != "" {
			if bw, err := strconv.ParseInt(bandwidth, 10, 64); err == nil && bw > 0 {
				kbps := int32(bw/1000) - 128
				if kbps <= 0 {
					kbps = int32(bw / 1000)
				}
				if kbps <= 0 {
					kbps = 1
				}
				rung.BitrateKbps = kbps
			}
		}
		rung.Quality = strings.TrimSpace(attrs["NAME"])
		if rung.Quality == "" {
			rung.Quality = masterQualityFromURI(uri)
		}
		if rung.Quality == "" {
			if rung.Height > 0 {
				rung.Quality = qualityLabel(rung.Height)
			} else {
				continue
			}
		}
		rung.Codec = normalizeABRCodec(attrs["CODECS"], rung.Quality)
		rungs = append(rungs, rung)
	}
	return rungs
}

// mergeABRLadders combines existing and newly encoded rungs, de-duplicating by
// quality+codec (new entries win) and sorting high-to-low by resolution/bitrate.
func mergeABRLadders(existing, added []abrRung) []abrRung {
	merged := make([]abrRung, 0, len(existing)+len(added))
	index := make(map[string]int, len(existing)+len(added))
	add := func(rung abrRung) {
		quality := strings.TrimSpace(rung.Quality)
		if quality == "" {
			return
		}
		rung.Quality = quality
		rung.Codec = normalizeABRCodec(rung.Codec, rung.Quality)
		key := strings.ToLower(quality) + "|" + rung.Codec
		if pos, ok := index[key]; ok {
			merged[pos] = rung
			return
		}
		index[key] = len(merged)
		merged = append(merged, rung)
	}
	for _, rung := range existing {
		add(rung)
	}
	for _, rung := range added {
		add(rung)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		if merged[i].Height != merged[j].Height {
			return merged[i].Height > merged[j].Height
		}
		if merged[i].BitrateKbps != merged[j].BitrateKbps {
			return merged[i].BitrateKbps > merged[j].BitrateKbps
		}
		if merged[i].Width != merged[j].Width {
			return merged[i].Width > merged[j].Width
		}
		return merged[i].Quality < merged[j].Quality
	})
	return merged
}

// renderMasterPlaylist produces an RFC-8216 multi-variant master playlist with
// CODECS attributes, sorted high-to-low and de-duplicated.
func renderMasterPlaylist(rungs []abrRung) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:7\n")
	b.WriteString("#EXT-X-INDEPENDENT-SEGMENTS\n")
	for _, rung := range mergeABRLadders(nil, rungs) {
		bandwidth := int64(rung.BitrateKbps+128) * 1000
		line := fmt.Sprintf("#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d,NAME=%q",
			bandwidth, rung.Width, rung.Height, rung.Quality)
		if codecs := abrRungCodecs(rung); codecs != "" {
			line += fmt.Sprintf(",CODECS=%q", codecs)
		}
		b.WriteString(line)
		b.WriteByte('\n')
		fmt.Fprintf(&b, "%s/index.m3u8\n", rung.Quality)
	}
	return b.String()
}

const (
	abrMaxSegmentDurationDriftSec = 0.5
	abrMaxTotalDurationDriftSec   = 1.0
)

var hlsEXTINFRe = regexp.MustCompile(`(?m)^\s*#EXTINF:\s*([0-9]+(?:\.[0-9]+)?)`)

type abrRenditionTimeline struct {
	quality   string
	durations []float64
	total     float64
}

func parseABRRenditionTimeline(cmafDir string, rung abrRung) (abrRenditionTimeline, error) {
	playlistPath := filepath.Join(cmafDir, filepath.FromSlash(rung.Quality), "index.m3u8")
	data, err := os.ReadFile(playlistPath)
	if err != nil {
		return abrRenditionTimeline{}, fmt.Errorf("vod transcode: read rung %s playlist for alignment check: %w", rung.Quality, err)
	}
	matches := hlsEXTINFRe.FindAllStringSubmatch(string(data), -1)
	if len(matches) == 0 {
		return abrRenditionTimeline{}, fmt.Errorf("vod transcode: rung %s playlist has no #EXTINF segments", rung.Quality)
	}
	timeline := abrRenditionTimeline{
		quality:   rung.Quality,
		durations: make([]float64, 0, len(matches)),
	}
	for _, match := range matches {
		duration, parseErr := strconv.ParseFloat(strings.TrimSpace(match[1]), 64)
		if parseErr != nil || duration <= 0 {
			return abrRenditionTimeline{}, fmt.Errorf("vod transcode: rung %s playlist has invalid #EXTINF %q", rung.Quality, match[1])
		}
		timeline.durations = append(timeline.durations, duration)
		timeline.total += duration
	}
	return timeline, nil
}

// ValidateABRRenditionAlignment verifies that every ABR rendition's media
// playlist shares the same segment count and aligned per-segment/total
// durations so hls.js can switch levels without gaps or timeline jumps.
func ValidateABRRenditionAlignment(cmafDir string, rungs []abrRung) error {
	if len(rungs) <= 1 {
		if len(rungs) == 1 {
			if _, err := parseABRRenditionTimeline(cmafDir, rungs[0]); err != nil {
				return err
			}
		}
		return nil
	}
	baseline, err := parseABRRenditionTimeline(cmafDir, rungs[0])
	if err != nil {
		return err
	}
	for _, rung := range rungs[1:] {
		current, parseErr := parseABRRenditionTimeline(cmafDir, rung)
		if parseErr != nil {
			return parseErr
		}
		if len(current.durations) != len(baseline.durations) {
			return fmt.Errorf("vod transcode: ABR alignment mismatch: rung %s has %d segments, rung %s has %d",
				current.quality, len(current.durations), baseline.quality, len(baseline.durations))
		}
		for i := range baseline.durations {
			drift := math.Abs(current.durations[i] - baseline.durations[i])
			if drift > abrMaxSegmentDurationDriftSec {
				return fmt.Errorf("vod transcode: ABR alignment mismatch at segment %d: rung %s duration %.3fs drifts %.3fs from rung %s duration %.3fs (max %.3fs)",
					i, current.quality, current.durations[i], drift, baseline.quality, baseline.durations[i], abrMaxSegmentDurationDriftSec)
			}
		}
		totalDrift := math.Abs(current.total - baseline.total)
		if totalDrift > abrMaxTotalDurationDriftSec {
			return fmt.Errorf("vod transcode: ABR alignment mismatch: rung %s total duration %.3fs drifts %.3fs from rung %s total duration %.3fs (max %.3fs)",
				current.quality, current.total, totalDrift, baseline.quality, baseline.total, abrMaxTotalDurationDriftSec)
		}
	}
	return nil
}

func validateTranscodeOutputs(outDir string, rungs []abrRung, skipThumbnails ...bool) error {
	checkFile := func(rel string) error {
		stat, err := os.Stat(filepath.Join(outDir, filepath.FromSlash(rel)))
		if err != nil || stat.IsDir() || stat.Size() == 0 {
			return fmt.Errorf("vod transcode: required output %s is missing or empty", rel)
		}
		return nil
	}
	required := []string{"cover.jpg", "sprite.jpg", "master.m3u8"}
	if len(skipThumbnails) > 0 && skipThumbnails[0] {
		required = []string{"master.m3u8"}
	}
	for _, rel := range required {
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

func validateHQOutputs(outDir string, rungs []abrRung) error {
	checkFile := func(rel string) error {
		stat, err := os.Stat(filepath.Join(outDir, filepath.FromSlash(rel)))
		if err != nil || stat.IsDir() || stat.Size() == 0 {
			return fmt.Errorf("vod heat upgrade: required output %s is missing or empty", rel)
		}
		return nil
	}
	for _, rung := range rungs {
		entries, err := os.ReadDir(filepath.Join(outDir, rung.Quality))
		if err != nil {
			return fmt.Errorf("vod heat upgrade: read rung %s output: %w", rung.Quality, err)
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
			return fmt.Errorf("vod heat upgrade: rung %s produced no CMAF segments", rung.Quality)
		}
	}
	return nil
}

func validateUploadedHQOutputs(uploaded map[string]struct{}, rungs []abrRung) error {
	for _, rung := range rungs {
		prefix := rung.Quality + "/"
		for _, rel := range []string{prefix + "index.m3u8", prefix + "init.mp4"} {
			if _, ok := uploaded[rel]; !ok {
				return fmt.Errorf("vod heat upgrade: required output %s was not uploaded", rel)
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
			return fmt.Errorf("vod heat upgrade: rung %s has no uploaded CMAF segments", rung.Quality)
		}
	}
	return nil
}

func validateUploadedOutputs(uploaded map[string]struct{}, rungs []abrRung) error {
	return validateUploadedOutputsWithSkip(uploaded, rungs, false)
}

func validateUploadedOutputsWithSkip(uploaded map[string]struct{}, rungs []abrRung, skipThumbnails bool) error {
	required := []string{"cover.jpg", "sprite.jpg", "master.m3u8"}
	if skipThumbnails {
		required = []string{"master.m3u8"}
	}
	for _, rel := range required {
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

func validateUploadedShakaOutputs(uploaded map[string]struct{}, hlsRel, dashRel string, skipThumbnails ...bool) error {
	required := []string{"cover.jpg", "sprite.jpg", strings.TrimSpace(hlsRel), strings.TrimSpace(dashRel)}
	if len(skipThumbnails) > 0 && skipThumbnails[0] {
		required = []string{strings.TrimSpace(hlsRel), strings.TrimSpace(dashRel)}
	}
	for _, rel := range required {
		if rel == "" {
			return fmt.Errorf("vod transcode: shaka packaging manifest path is empty")
		}
		if _, ok := uploaded[rel]; !ok {
			return fmt.Errorf("vod transcode: required output %s was not uploaded", rel)
		}
	}
	hasSegment := false
	for name := range uploaded {
		if strings.HasPrefix(name, "cmaf/") && strings.HasSuffix(name, ".m4s") {
			hasSegment = true
			break
		}
	}
	if !hasSegment {
		return fmt.Errorf("vod transcode: shaka packaging produced no uploaded CMAF segments")
	}
	return nil
}

type uploadItem struct {
	RelKey    string
	LocalPath string
	ObjectKey string
}

func isManifestUploadKey(relKey string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(relKey))) {
	case ".m3u8", ".mpd":
		return true
	default:
		return false
	}
}

// uploadFilesConcurrently uploads segment/static artifacts with a bounded
// worker pool first, then uploads manifests only after every data artifact
// succeeded. This preserves atomic playlist visibility so a player can never
// observe a manifest that references segments not yet in MinIO.
func uploadFilesConcurrently(ctx context.Context, items []uploadItem, concurrency int, uploadFn func(ctx context.Context, item uploadItem) error) error {
	if len(items) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if concurrency <= 0 {
		concurrency = defaultUploadConcurrency
	}
	if uploadFn == nil {
		return fmt.Errorf("upload function is nil")
	}
	dataItems := make([]uploadItem, 0, len(items))
	manifestItems := make([]uploadItem, 0)
	for _, item := range items {
		if isManifestUploadKey(item.RelKey) {
			manifestItems = append(manifestItems, item)
		} else {
			dataItems = append(dataItems, item)
		}
	}
	if err := uploadBatchConcurrently(ctx, dataItems, concurrency, uploadFn); err != nil {
		return err
	}
	return uploadBatchConcurrently(ctx, manifestItems, concurrency, uploadFn)
}

func uploadBatchConcurrently(ctx context.Context, items []uploadItem, concurrency int, uploadFn func(ctx context.Context, item uploadItem) error) error {
	if len(items) == 0 {
		return nil
	}
	if concurrency > len(items) {
		concurrency = len(items)
	}
	if concurrency < 1 {
		concurrency = 1
	}
	batchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan uploadItem)
	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		once.Do(func() {
			firstErr = err
			cancel()
		})
	}
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				if batchCtx.Err() != nil {
					return
				}
				if err := uploadFn(batchCtx, item); err != nil {
					recordErr(err)
					return
				}
			}
		}()
	}
dispatch:
	for _, item := range items {
		select {
		case <-batchCtx.Done():
			break dispatch
		case jobs <- item:
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return batchCtx.Err()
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
	for i, rung := range rungs {
		codec := commonv1.VideoCodec_VIDEO_CODEC_H264
		if isHEVCCodec(rung.Codec) {
			codec = commonv1.VideoCodec_VIDEO_CODEC_H265
		}
		playlistPath := base + "/" + rung.Quality + "/index.m3u8"
		if result.ShakaPackaged {
			playlistPath = fmt.Sprintf("%s/cmaf/v%d.m3u8", base, i)
		}
		profiles = append(profiles, &commonv1.MediaProfile{
			Quality:      rung.Quality,
			Width:        rung.Width,
			Height:       rung.Height,
			BitrateKbps:  rung.BitrateKbps,
			Codec:        codec,
			PlaylistPath: playlistPath,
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
	runFn      func(ctx context.Context, ffmpegArgs ...string) ([]byte, error)
	runInDirFn func(ctx context.Context, workDir string, ffmpegArgs ...string) ([]byte, error)
}

func (r *ffmpegRunner) Run(ctx context.Context, ffmpegArgs ...string) ([]byte, error) {
	if r.runFn != nil {
		return r.runFn(ctx, ffmpegArgs...)
	}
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
	FrameRate  float64
	// Audio stream metadata parsed from the first ffprobe audio stream, used
	// to decide whether the separated audio.mp4 can be stream-copied.
	AudioCodec       string
	AudioSampleRate  int
	AudioChannels    int
	AudioBitrateKbps int
	// ProbeDegraded is true when real duration or resolution could not be
	// parsed from ffprobe JSON / ffmpeg stderr. Callers must not fabricate
	// placeholder metadata (e.g. 60000ms) when this flag is set.
	ProbeDegraded bool
}

var (
	probeDurationRe = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)
	probeVideoRe    = regexp.MustCompile(`Video:\s*([a-zA-Z0-9_]+).*?,\s*(\d{2,5})x(\d{2,5})`)
	probeAudioRe    = regexp.MustCompile(`Audio:\s*[a-zA-Z0-9_]+`)
	probeFPSRe      = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*fps`)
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
	if m := probeFPSRe.FindStringSubmatch(output); len(m) == 2 {
		if fps, err := strconv.ParseFloat(m[1], 64); err == nil && fps > 0 {
			meta.FrameRate = fps
		}
	}
	meta.ProbeDegraded = meta.DurationMs <= 0 || meta.Width <= 0 || meta.Height <= 0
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
