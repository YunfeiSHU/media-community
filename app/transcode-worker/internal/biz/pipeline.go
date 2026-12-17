package biz

import (
	"context"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sync"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"golang.org/x/sync/errgroup"
)

// ProbeInfo captures ffprobe metadata.
type ProbeInfo struct {
	DurationMs int64
	Width      int32
	Height     int32
	VideoCodec string
	HasAudio   bool
}

// ProfileSpec defines one transcode rendition.
type ProfileSpec struct {
	Quality     string
	Width       int32
	Height      int32
	BitrateKbps int32
	Codec       commonv1.VideoCodec
	// UseNVENC enables NVIDIA hardware encoding (h264_nvenc / hevc_nvenc)
	// with automatic software fallback when no GPU is available.
	UseNVENC bool
}

// TranscodeTask describes a single Temporal DAG job.
type TranscodeTask struct {
	VideoID       string
	InputPath     string
	OutputDir     string
	EnableDRM     bool
	EnableHEVC    bool
	UseNVENC      bool
	WatermarkSeed string
	KeyIDHex      string
	ContentKeyHex string
}

// MediaRunner abstracts ffprobe, ffmpeg, and Shaka Packager invocations.
type MediaRunner interface {
	Probe(ctx context.Context, inputPath string) (ProbeInfo, error)
	TranscodeProfile(ctx context.Context, inputPath, outMP4 string, spec ProfileSpec, watermarkSeed string) error
	ExtractCoverAndSprite(ctx context.Context, inputPath, coverOut, spriteOut string) error
	PackageCMAF(ctx context.Context, inputMP4s []string, outDir string, enableDRM bool, keyIDHex, contentKeyHex string) (dashPath, hlsPath string, err error)
}

// ResultReporter reports transcode completion back to media-vod (never direct DB writes).
type ResultReporter interface {
	ReportTranscodeResult(ctx context.Context, req *vodv1.UpdateTranscodeResultRequest) error
}

// DRMKeyProvider provides deterministic 16-byte hex DRM key material for CMAF packaging.
type DRMKeyProvider interface {
	GetContentKey(ctx context.Context, videoID string) (keyIDHex string, contentKeyHex string, err error)
}

// DefaultProfiles returns the baseline adaptive bitrate ladder.
func DefaultProfiles(enableHEVC bool) []ProfileSpec {
	ladder := []ProfileSpec{
		{Quality: "360p", Width: 640, Height: 360, BitrateKbps: 800, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
		{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
	}
	if enableHEVC {
		ladder = append(ladder, ProfileSpec{
			Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3200, Codec: commonv1.VideoCodec_VIDEO_CODEC_H265,
		})
	}
	return ladder
}

// PipelineUsecase orchestrates the VOD Temporal DAG activities.
type PipelineUsecase struct {
	runner      MediaRunner
	reporter    ResultReporter
	keyProvider DRMKeyProvider
}

// NewPipelineUsecase constructs PipelineUsecase.
func NewPipelineUsecase(runner MediaRunner, reporter ResultReporter) *PipelineUsecase {
	return &PipelineUsecase{runner: runner, reporter: reporter}
}

// WithKeyProvider attaches an optional DRM key provider for encrypted CMAF packaging.
func (p *PipelineUsecase) WithKeyProvider(provider DRMKeyProvider) *PipelineUsecase {
	p.keyProvider = provider
	return p
}

// Process executes probe -> parallel transcode -> cover/sprite -> CMAF packaging -> callback.
func (p *PipelineUsecase) Process(ctx context.Context, task TranscodeTask, specs []ProfileSpec) error {
	if task.VideoID == "" || task.InputPath == "" || task.OutputDir == "" {
		return fmt.Errorf("video_id, input_path and output_dir are required")
	}
	if len(specs) == 0 {
		specs = DefaultProfiles(task.EnableHEVC)
	}

	probe, err := p.runner.Probe(ctx, task.InputPath)
	if err != nil {
		_ = p.reportFailure(ctx, task.VideoID, err)
		return err
	}

	keyIDHex, contentKeyHex, err := p.resolveDRMKeys(ctx, task)
	if err != nil {
		_ = p.reportFailure(ctx, task.VideoID, err)
		return err
	}

	mp4Paths := make([]string, len(specs))
	profiles := make([]*commonv1.MediaProfile, len(specs))

	g, gctx := errgroup.WithContext(ctx)
	for i, spec := range specs {
		idx := i
		s := spec
		if task.UseNVENC {
			s.UseNVENC = true
		}
		outMP4 := filepath.Join(task.OutputDir, fmt.Sprintf("%s_%s.mp4", task.VideoID, s.Quality))
		mp4Paths[idx] = outMP4
		profiles[idx] = &commonv1.MediaProfile{
			Quality:     s.Quality,
			Width:       s.Width,
			Height:      s.Height,
			BitrateKbps: s.BitrateKbps,
			Codec:       s.Codec,
		}
		g.Go(func() error {
			return p.runner.TranscodeProfile(gctx, task.InputPath, outMP4, s, task.WatermarkSeed)
		})
	}

	coverPath := filepath.Join(task.OutputDir, "cover.jpg")
	spritePath := filepath.Join(task.OutputDir, "sprite.jpg")
	g.Go(func() error {
		return p.runner.ExtractCoverAndSprite(gctx, task.InputPath, coverPath, spritePath)
	})

	if err := g.Wait(); err != nil {
		_ = p.reportFailure(ctx, task.VideoID, err)
		return err
	}

	dashPath, hlsPath, err := p.runner.PackageCMAF(ctx, mp4Paths, task.OutputDir, task.EnableDRM, keyIDHex, contentKeyHex)
	if err != nil {
		_ = p.reportFailure(ctx, task.VideoID, err)
		return err
	}

	if p.reporter != nil {
		return p.reporter.ReportTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
			VideoId:          task.VideoID,
			Success:          true,
			DurationMs:       probe.DurationMs,
			CoverPath:        coverPath,
			SpritePath:       spritePath,
			DashManifestPath: dashPath,
			HlsManifestPath:  hlsPath,
			DrmEnabled:       task.EnableDRM,
			WatermarkSeed:    task.WatermarkSeed,
			Profiles:         profiles,
		})
	}
	return nil
}

func (p *PipelineUsecase) resolveDRMKeys(ctx context.Context, task TranscodeTask) (string, string, error) {
	if !task.EnableDRM {
		return task.KeyIDHex, task.ContentKeyHex, nil
	}
	keyIDHex, contentKeyHex := task.KeyIDHex, task.ContentKeyHex
	if keyIDHex == "" || contentKeyHex == "" {
		if p.keyProvider == nil {
			return "", "", fmt.Errorf("drm key provider is required when enable_drm is true and keys are not supplied")
		}
		var err error
		keyIDHex, contentKeyHex, err = p.keyProvider.GetContentKey(ctx, task.VideoID)
		if err != nil {
			return "", "", fmt.Errorf("fetch drm content key: %w", err)
		}
	}
	if !isHex16Bytes(keyIDHex) || !isHex16Bytes(contentKeyHex) {
		return "", "", fmt.Errorf("drm key_id and content_key must be 16-byte hex strings")
	}
	return keyIDHex, contentKeyHex, nil
}

func isHex16Bytes(v string) bool {
	if len(v) != 32 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

func (p *PipelineUsecase) reportFailure(ctx context.Context, videoID string, err error) error {
	if p.reporter == nil {
		return nil
	}
	return p.reporter.ReportTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:      videoID,
		Success:      false,
		ErrorMessage: err.Error(),
	})
}

// WorkerServer implements Kratos transport.Server with graceful draining of in-flight jobs.
type WorkerServer struct {
	pipeline *PipelineUsecase
	queue    chan TranscodeTask
	wg       sync.WaitGroup
	mu       sync.Mutex
	stopped  bool
}

// NewWorkerServer creates a WorkerServer.
func NewWorkerServer(pipeline *PipelineUsecase, bufferSize int) *WorkerServer {
	if bufferSize <= 0 {
		bufferSize = 64
	}
	return &WorkerServer{
		pipeline: pipeline,
		queue:    make(chan TranscodeTask, bufferSize),
	}
}

// Submit enqueues a transcode task unless the worker is shutting down.
func (w *WorkerServer) Submit(task TranscodeTask) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return fmt.Errorf("worker is stopping")
	}
	w.wg.Add(1)
	select {
	case w.queue <- task:
		return nil
	default:
		w.wg.Done()
		return fmt.Errorf("worker queue full")
	}
}

// Start processes queued transcode tasks until ctx is cancelled.
func (w *WorkerServer) Start(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case task, ok := <-w.queue:
			if !ok {
				return nil
			}
			_ = w.pipeline.Process(ctx, task, nil)
			w.wg.Done()
		}
	}
}

// Stop prevents new tasks from entering and waits for in-flight transcodes to finish.
func (w *WorkerServer) Stop(ctx context.Context) error {
	w.mu.Lock()
	if !w.stopped {
		w.stopped = true
		close(w.queue)
	}
	w.mu.Unlock()

	done := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
