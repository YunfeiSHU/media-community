package data

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
)

const (
	// MaxConcatAVDriftMs is the maximum tolerated audio/video drift at a
	// distributed GOP concatenation boundary. The NFR requires drift strictly
	// below this threshold.
	MaxConcatAVDriftMs = 20.0

	concatBoundaryEpsilonMs = 1e-6
)

// ChunkBoundaryTiming captures the video/audio timeline intervals of one GOP
// chunk (or a completed concatenated rendition) probed from ffprobe JSON.
// Timestamps are in milliseconds. For multi-chunk validation each chunk should
// be placed on the assembled timeline (see WithOffset) so adjacency/overlap and
// cumulative A/V drift can be verified.
type ChunkBoundaryTiming struct {
	Index               int     `json:"index"`
	VideoStartMs        float64 `json:"video_start_ms"`
	VideoEndMs          float64 `json:"video_end_ms"`
	AudioStartMs        float64 `json:"audio_start_ms"`
	AudioEndMs          float64 `json:"audio_end_ms"`
	ContainerDurationMs float64 `json:"container_duration_ms,omitempty"`
}

// VideoDurationMs returns the chunk video duration in milliseconds.
func (c ChunkBoundaryTiming) VideoDurationMs() float64 {
	return c.VideoEndMs - c.VideoStartMs
}

// AudioDurationMs returns the chunk audio duration in milliseconds.
func (c ChunkBoundaryTiming) AudioDurationMs() float64 {
	return c.AudioEndMs - c.AudioStartMs
}

// HasAudio reports whether the timing carries an audio stream interval.
func (c ChunkBoundaryTiming) HasAudio() bool {
	return c.AudioStartMs != 0 || c.AudioEndMs != 0
}

// WithOffset returns a copy of the timing shifted by offsetMs on both streams.
// Absent audio intervals stay absent.
func (c ChunkBoundaryTiming) WithOffset(offsetMs float64) ChunkBoundaryTiming {
	out := c
	out.VideoStartMs += offsetMs
	out.VideoEndMs += offsetMs
	if c.HasAudio() {
		out.AudioStartMs += offsetMs
		out.AudioEndMs += offsetMs
	}
	return out
}

type ffprobeTimingSeconds struct {
	Value float64
	Set   bool
}

func (v *ffprobeTimingSeconds) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		return nil
	}
	if strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		raw = strings.Trim(raw, `"`)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "N/A") {
		return nil
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fmt.Errorf("invalid ffprobe timing %q: %w", raw, err)
	}
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return fmt.Errorf("non-finite ffprobe timing %q", raw)
	}
	v.Value = seconds
	v.Set = true
	return nil
}

type ffprobeStreamTimingJSON struct {
	CodecType string               `json:"codec_type"`
	StartTime ffprobeTimingSeconds `json:"start_time"`
	Duration  ffprobeTimingSeconds `json:"duration"`
}

type ffprobeChunkTimingJSON struct {
	Streams []ffprobeStreamTimingJSON `json:"streams"`
	Format  struct {
		StartTime ffprobeTimingSeconds `json:"start_time"`
		Duration  ffprobeTimingSeconds `json:"duration"`
	} `json:"format"`
}

// ParseChunkBoundaryTimingFromFFprobeJSON parses the JSON output of
//
//	ffprobe -v error -show_entries \
//	  stream=codec_type,start_time,duration:format=start_time,duration \
//	  -of json <media>
//
// into a ChunkBoundaryTiming expressed in milliseconds. The returned timestamps
// are local to the probed media; callers append chunks and shift them with
// WithOffset to validate a concatenated timeline.
func ParseChunkBoundaryTimingFromFFprobeJSON(output string, index int) (ChunkBoundaryTiming, error) {
	var parsed ffprobeChunkTimingJSON
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &parsed); err != nil {
		return ChunkBoundaryTiming{}, fmt.Errorf("parse ffprobe timing json: %w", err)
	}

	var videoStream, audioStream *ffprobeStreamTimingJSON
	for i := range parsed.Streams {
		stream := &parsed.Streams[i]
		switch strings.ToLower(strings.TrimSpace(stream.CodecType)) {
		case "video":
			if videoStream == nil {
				videoStream = stream
			}
		case "audio":
			if audioStream == nil {
				audioStream = stream
			}
		}
	}
	if videoStream == nil {
		return ChunkBoundaryTiming{}, fmt.Errorf("parse ffprobe timing json: no video stream found")
	}

	resolveStart := func(stream *ffprobeStreamTimingJSON) float64 {
		if stream.StartTime.Set {
			return stream.StartTime.Value
		}
		if parsed.Format.StartTime.Set {
			return parsed.Format.StartTime.Value
		}
		return 0
	}
	resolveDuration := func(stream *ffprobeStreamTimingJSON) float64 {
		if stream.Duration.Set && stream.Duration.Value > 0 {
			return stream.Duration.Value
		}
		if parsed.Format.Duration.Set && parsed.Format.Duration.Value > 0 {
			return parsed.Format.Duration.Value
		}
		return 0
	}

	videoStartSec := resolveStart(videoStream)
	videoDurationSec := resolveDuration(videoStream)
	if videoDurationSec <= 0 {
		return ChunkBoundaryTiming{}, fmt.Errorf("parse ffprobe timing json: video stream has no positive duration")
	}

	timing := ChunkBoundaryTiming{
		Index:        index,
		VideoStartMs: videoStartSec * 1000,
		VideoEndMs:   (videoStartSec + videoDurationSec) * 1000,
	}
	if audioStream != nil {
		audioStartSec := resolveStart(audioStream)
		audioDurationSec := resolveDuration(audioStream)
		if audioDurationSec <= 0 {
			return ChunkBoundaryTiming{}, fmt.Errorf("parse ffprobe timing json: audio stream has no positive duration")
		}
		timing.AudioStartMs = audioStartSec * 1000
		timing.AudioEndMs = (audioStartSec + audioDurationSec) * 1000
	}

	if parsed.Format.Duration.Set && parsed.Format.Duration.Value > 0 {
		timing.ContainerDurationMs = parsed.Format.Duration.Value * 1000
	} else {
		containerEnd := math.Max(timing.VideoEndMs, timing.AudioEndMs)
		containerStart := math.Min(timing.VideoStartMs, timing.AudioStartMs)
		if timing.ContainerDurationMs <= 0 {
			timing.ContainerDurationMs = math.Max(0, containerEnd-containerStart)
		}
	}
	return timing, nil
}

// ValidateConcatBoundarySync verifies that the provided chunk boundaries have
// monotonic, non-overlapping video/audio PTS without large gaps, and that both
// per-boundary A/V duration drift and cumulative A/V sync drift stay strictly
// below maxDriftMs. When maxDriftMs is non-positive it defaults to
// MaxConcatAVDriftMs.
func ValidateConcatBoundarySync(chunks []ChunkBoundaryTiming, maxDriftMs float64) error {
	if len(chunks) == 0 {
		return fmt.Errorf("concat boundary sync: at least one chunk timing is required")
	}
	if math.IsNaN(maxDriftMs) || math.IsInf(maxDriftMs, 0) || maxDriftMs <= 0 {
		maxDriftMs = MaxConcatAVDriftMs
	}

	audioPresence := -1
	for i, chunk := range chunks {
		for _, field := range []struct {
			name  string
			value float64
		}{
			{"video_start_ms", chunk.VideoStartMs},
			{"video_end_ms", chunk.VideoEndMs},
			{"audio_start_ms", chunk.AudioStartMs},
			{"audio_end_ms", chunk.AudioEndMs},
		} {
			if math.IsNaN(field.value) || math.IsInf(field.value, 0) {
				return fmt.Errorf("concat boundary sync: chunk[%d] %s is not finite", i, field.name)
			}
		}
		if chunk.VideoStartMs < 0 {
			return fmt.Errorf("concat boundary sync: chunk[%d] has negative video PTS %.3fms", i, chunk.VideoStartMs)
		}
		if chunk.VideoEndMs <= chunk.VideoStartMs {
			return fmt.Errorf("concat boundary sync: chunk[%d] has non-monotonic/negative video interval [%.3fms, %.3fms]",
				i, chunk.VideoStartMs, chunk.VideoEndMs)
		}
		hasAudio := chunk.HasAudio()
		if hasAudio {
			if chunk.AudioStartMs < 0 {
				return fmt.Errorf("concat boundary sync: chunk[%d] has negative audio PTS %.3fms", i, chunk.AudioStartMs)
			}
			if chunk.AudioEndMs <= chunk.AudioStartMs {
				return fmt.Errorf("concat boundary sync: chunk[%d] has non-monotonic/negative audio interval [%.3fms, %.3fms]",
					i, chunk.AudioStartMs, chunk.AudioEndMs)
			}
		}
		presence := 0
		if hasAudio {
			presence = 1
		}
		if audioPresence == -1 {
			audioPresence = presence
		} else if audioPresence != presence {
			return fmt.Errorf("concat boundary sync: chunk[%d] audio presence is inconsistent with previous chunks", i)
		}
	}
	audioPresent := audioPresence == 1

	var prevVideoEndMs, prevAudioEndMs, cumulativeDriftMs float64
	for i, chunk := range chunks {
		videoDurationMs := chunk.VideoDurationMs()
		if i > 0 {
			if chunk.VideoStartMs < prevVideoEndMs-concatBoundaryEpsilonMs {
				return fmt.Errorf("concat boundary sync: chunk[%d] video PTS overlaps or regresses: start %.3fms < previous end %.3fms",
					i, chunk.VideoStartMs, prevVideoEndMs)
			}
			if gapMs := chunk.VideoStartMs - prevVideoEndMs; gapMs >= maxDriftMs {
				return fmt.Errorf("concat boundary sync: chunk[%d] video PTS gap %.3fms exceeds threshold %.3fms",
					i, gapMs, maxDriftMs)
			}
		}
		if audioPresent {
			audioDurationMs := chunk.AudioDurationMs()
			if i > 0 {
				if chunk.AudioStartMs < prevAudioEndMs-concatBoundaryEpsilonMs {
					return fmt.Errorf("concat boundary sync: chunk[%d] audio PTS overlaps or regresses: start %.3fms < previous end %.3fms",
						i, chunk.AudioStartMs, prevAudioEndMs)
				}
				if gapMs := chunk.AudioStartMs - prevAudioEndMs; gapMs >= maxDriftMs {
					return fmt.Errorf("concat boundary sync: chunk[%d] audio PTS gap %.3fms exceeds threshold %.3fms",
						i, gapMs, maxDriftMs)
				}
			}
			boundaryDriftMs := math.Abs(videoDurationMs - audioDurationMs)
			if boundaryDriftMs >= maxDriftMs {
				return fmt.Errorf("concat boundary sync: chunk[%d] A/V duration drift %.3fms at boundary must be < %.3fms",
					i, boundaryDriftMs, maxDriftMs)
			}
			cumulativeDriftMs += videoDurationMs - audioDurationMs
			if math.Abs(cumulativeDriftMs) >= maxDriftMs {
				return fmt.Errorf("concat boundary sync: chunk[%d] cumulative A/V drift %.3fms must be < %.3fms",
					i, cumulativeDriftMs, maxDriftMs)
			}
			endDriftMs := math.Abs(chunk.VideoEndMs - chunk.AudioEndMs)
			if endDriftMs >= maxDriftMs {
				return fmt.Errorf("concat boundary sync: chunk[%d] A/V end PTS drift %.3fms must be < %.3fms",
					i, endDriftMs, maxDriftMs)
			}
		}
		prevVideoEndMs = chunk.VideoEndMs
		if audioPresent {
			prevAudioEndMs = chunk.AudioEndMs
		}
	}
	return nil
}

// KeyframePacket represents one video packet returned by ffprobe when probing
// the GOP index of a source video.
type KeyframePacket struct {
	PTSSec float64
	Pos    int64
	IsKey  bool
}

// ParseFFprobeKeyframePackets parses the CSV output of
//
//	ffprobe -select_streams v:0 -show_packets \
//	  -show_entries packet=pts_time,pos,flags -of csv=p=0
//
// and keeps only packets flagged with K (keyframes). Malformed lines, N/A
// values, and non-keyframe packets are ignored.
func ParseFFprobeKeyframePackets(csvOutput string) []KeyframePacket {
	normalized := strings.ReplaceAll(csvOutput, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	packets := make([]KeyframePacket, 0)
	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) < 3 {
			continue
		}
		ptsRaw := strings.TrimSpace(strings.Trim(fields[0], `"'`))
		posRaw := strings.TrimSpace(strings.Trim(fields[1], `"'`))
		flags := strings.TrimSpace(strings.Trim(fields[2], `"'`))
		if ptsRaw == "" || posRaw == "" || flags == "" {
			continue
		}
		if strings.EqualFold(ptsRaw, "N/A") || strings.EqualFold(posRaw, "N/A") {
			continue
		}
		pts, err := strconv.ParseFloat(ptsRaw, 64)
		if err != nil || math.IsNaN(pts) || math.IsInf(pts, 0) {
			continue
		}
		pos, err := strconv.ParseInt(posRaw, 10, 64)
		if err != nil {
			continue
		}
		isKey := strings.Contains(strings.ToUpper(flags), "K")
		if !isKey {
			continue
		}
		packets = append(packets, KeyframePacket{PTSSec: pts, Pos: pos, IsKey: true})
	}
	return packets
}

// BuildGOPChunks splits a video into keyframe-aligned GOP chunks whose target
// size is targetChunkSec (default 45s). The first chunk always starts at 0,
// adjacent chunks are contiguous without overlap or gaps, and the last chunk
// ends exactly at totalDurationSec. When no usable keyframes are available it
// gracefully degrades to an equal-duration split.
func BuildGOPChunks(keyframes []KeyframePacket, totalDurationSec, targetChunkSec float64) []biz.GOPChunkSpec {
	if math.IsNaN(totalDurationSec) || math.IsInf(totalDurationSec, 0) || totalDurationSec <= 0 {
		return nil
	}
	if math.IsNaN(targetChunkSec) || math.IsInf(targetChunkSec, 0) || targetChunkSec <= 0 {
		targetChunkSec = defaultGOPChunkTargetSec
	}

	candidates := make([]float64, 0, len(keyframes))
	for _, kf := range keyframes {
		if math.IsNaN(kf.PTSSec) || math.IsInf(kf.PTSSec, 0) {
			continue
		}
		if kf.PTSSec <= 0 || kf.PTSSec >= totalDurationSec {
			continue
		}
		candidates = append(candidates, kf.PTSSec)
	}
	sort.Float64s(candidates)
	unique := candidates[:0]
	for _, pts := range candidates {
		if len(unique) > 0 && pts-unique[len(unique)-1] <= 1e-9 {
			continue
		}
		unique = append(unique, pts)
	}
	if len(unique) == 0 {
		return buildEqualDurationChunks(totalDurationSec, targetChunkSec)
	}

	chunks := make([]biz.GOPChunkSpec, 0, len(unique)+1)
	start := 0.0
	for _, pts := range unique {
		if pts-start < targetChunkSec-1e-9 {
			continue
		}
		chunks = append(chunks, biz.GOPChunkSpec{
			Index:       len(chunks),
			StartSec:    start,
			DurationSec: pts - start,
		})
		start = pts
	}
	if totalDurationSec-start > 1e-9 {
		chunks = append(chunks, biz.GOPChunkSpec{
			Index:       len(chunks),
			StartSec:    start,
			DurationSec: totalDurationSec - start,
		})
	}
	if len(chunks) == 0 {
		return buildEqualDurationChunks(totalDurationSec, targetChunkSec)
	}
	return chunks
}

func buildEqualDurationChunks(totalDurationSec, targetChunkSec float64) []biz.GOPChunkSpec {
	count := int(math.Ceil(totalDurationSec / targetChunkSec))
	if count < 1 {
		count = 1
	}
	chunkDuration := totalDurationSec / float64(count)
	chunks := make([]biz.GOPChunkSpec, 0, count)
	start := 0.0
	for i := 0; i < count; i++ {
		duration := chunkDuration
		if i == count-1 {
			duration = totalDurationSec - start
		}
		if duration <= 0 {
			break
		}
		chunks = append(chunks, biz.GOPChunkSpec{
			Index:       len(chunks),
			StartSec:    start,
			DurationSec: duration,
		})
		start += duration
	}
	return chunks
}

// ShouldUseDistributedTranscode reports whether a source exceeds either the
// duration or size threshold configured for GOP-distributed transcoding.
func ShouldUseDistributedTranscode(durationSec float64, sizeBytes int64, cfg VODPipelineConfig) bool {
	minDurationSec := cfg.DistributedMinDurationSec
	if minDurationSec <= 0 {
		minDurationSec = defaultDistributedMinDurationSec
	}
	minSizeBytes := cfg.DistributedMinSizeBytes
	if minSizeBytes <= 0 {
		minSizeBytes = defaultDistributedMinSizeBytes
	}
	if !math.IsNaN(durationSec) && !math.IsInf(durationSec, 0) &&
		durationSec >= minDurationSec {
		return true
	}
	return sizeBytes >= minSizeBytes
}

func formatChunkSeconds(seconds float64) string {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return "0"
	}
	return strconv.FormatFloat(seconds, 'f', -1, 64)
}

// BuildChunkEncodeArgs builds the ffmpeg command that streams one GOP chunk
// directly from the presigned source URL (HTTP Range) and encodes it to a
// standalone intermediate MP4 with keyframe-aligned GOP boundaries.
func BuildChunkEncodeArgs(inputURL, outPath string, chunk biz.GOPChunkSpec, rung biz.DistributedRungSpec, preset string, useNVENC bool) []string {
	if strings.TrimSpace(preset) == "" {
		preset = "superfast"
	}
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-ss", formatChunkSeconds(chunk.StartSec),
		"-t", formatChunkSeconds(chunk.DurationSec),
		"-i", inputURL,
		"-map", "0:v:0",
		"-map", "0:a:0?",
	}
	hevc := isHEVCCodec(rung.Codec)
	switch {
	case useNVENC && hevc:
		args = append(args, "-c:v", "hevc_nvenc", "-preset", "p4", "-tag:v", "hvc1")
	case useNVENC:
		args = append(args, "-c:v", "h264_nvenc", "-preset", "p4")
	case hevc:
		args = append(args, "-c:v", "libx265", "-preset", preset, "-tag:v", "hvc1")
	default:
		args = append(args, "-c:v", "libx264", "-preset", preset)
	}
	args = append(args, "-flags", "+cgop")
	if !useNVENC {
		if hevc {
			args = append(args, "-x265-params", "open-gop=0")
		} else {
			args = append(args, "-x264-params", "open-gop=0")
		}
	}
	if rung.Height > 0 {
		args = append(args, "-vf", fmt.Sprintf("scale=-2:%d", rung.Height))
	}
	if rung.BitrateKbps > 0 {
		args = append(args,
			"-b:v", fmt.Sprintf("%dk", rung.BitrateKbps),
			"-maxrate", fmt.Sprintf("%dk", maxRateKbps(rung.BitrateKbps)),
			"-bufsize", fmt.Sprintf("%dk", rung.BitrateKbps*2),
		)
	}
	args = append(args,
		"-pix_fmt", "yuv420p",
		"-g", "48",
		"-keyint_min", "48",
		"-sc_threshold", "0",
		"-avoid_negative_ts", "make_zero",
		"-movflags", "+faststart",
		"-c:a", "aac",
		"-b:a", "128k",
		"-ar", "44100",
		"-ac", "2",
		outPath,
	)
	return args
}

// BuildConcatCMAFArgs builds the ffmpeg concat-demuxer command that repackages
// ordered intermediate chunks (stream copy) into CMAF fMP4 HLS segments.
func BuildConcatCMAFArgs(concatListPath string, rung biz.DistributedRungSpec) []string {
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "concat", "-safe", "0", "-i", concatListPath,
		"-c", "copy",
		"-avoid_negative_ts", "make_zero",
	}
	args = append(args,
		"-f", "hls",
		"-hls_time", "6",
		"-hls_list_size", "0",
		"-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_flags", "independent_segments",
		"-hls_segment_filename", path.Join(rung.Quality, "seg_%03d.m4s"),
	)
	if isHEVCCodec(rung.Codec) {
		args = append(args, "-tag:v", "hvc1")
	}
	args = append(args, path.Join(rung.Quality, "index.m3u8"))
	return args
}

// DistributedTranscodeActivities implements the Split/Map/Reduce activities of
// VodDistributedTranscodeWorkflow.
type DistributedTranscodeActivities struct {
	cfg   VODPipelineConfig
	s3    *S3MinioClient
	guard *ScratchAdmissionGuard
	// runner and probeFn are optional overrides used by unit tests.
	runner  *ffmpegRunner
	probeFn func(ctx context.Context, args ...string) ([]byte, error)
}

// NewDistributedTranscodeActivities constructs distributed activities from
// environment configuration.
func NewDistributedTranscodeActivities() *DistributedTranscodeActivities {
	return NewDistributedTranscodeActivitiesWithConfig(LoadVODPipelineConfigFromEnv())
}

// NewDistributedTranscodeActivitiesWithConfig constructs distributed
// activities with explicit configuration.
func NewDistributedTranscodeActivitiesWithConfig(cfg VODPipelineConfig) *DistributedTranscodeActivities {
	return &DistributedTranscodeActivities{
		cfg:   cfg,
		s3:    NewS3MinioClient(cfg),
		guard: NewScratchAdmissionGuard(cfg),
	}
}

func (a *DistributedTranscodeActivities) s3Client() *S3MinioClient {
	if a != nil && a.s3 != nil {
		return a.s3
	}
	cfg := VODPipelineConfig{}
	if a != nil {
		cfg = a.cfg
	}
	return NewS3MinioClient(cfg)
}

func (a *DistributedTranscodeActivities) newRunner() *ffmpegRunner {
	if a != nil && a.runner != nil {
		return a.runner
	}
	cfg := VODPipelineConfig{}
	if a != nil {
		cfg = a.cfg
	}
	return &ffmpegRunner{cfg: cfg}
}

func (a *DistributedTranscodeActivities) checkScratchAdmission(ctx context.Context) error {
	if a == nil {
		return nil
	}
	if a.guard != nil {
		return a.guard.CheckAdmission(ctx)
	}
	return NewScratchAdmissionGuard(a.cfg).CheckAdmission(ctx)
}

func (a *DistributedTranscodeActivities) runProbe(ctx context.Context, args ...string) ([]byte, error) {
	if a != nil && a.probeFn != nil {
		return a.probeFn(ctx, args...)
	}
	bin := defaultFFprobeBin
	if a != nil && strings.TrimSpace(a.cfg.FFprobeBin) != "" {
		bin = strings.TrimSpace(a.cfg.FFprobeBin)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("ffprobe failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (a *DistributedTranscodeActivities) probeChunkBoundaryTiming(ctx context.Context, mediaPath string, index int) (ChunkBoundaryTiming, error) {
	out, err := a.runProbe(ctx,
		"-v", "error",
		"-show_entries", "stream=codec_type,start_time,duration:format=start_time,duration",
		"-of", "json",
		mediaPath,
	)
	if err != nil {
		return ChunkBoundaryTiming{}, err
	}
	return ParseChunkBoundaryTimingFromFFprobeJSON(string(out), index)
}

func (a *DistributedTranscodeActivities) validateConcatOutputSync(ctx context.Context, playlistPath, quality string) error {
	timing, err := a.probeChunkBoundaryTiming(ctx, playlistPath, 0)
	if err != nil {
		return fmt.Errorf("assemble cmaf: probe rung %s output timing: %w", quality, err)
	}
	if err := ValidateConcatBoundarySync([]ChunkBoundaryTiming{timing}, MaxConcatAVDriftMs); err != nil {
		return fmt.Errorf("assemble cmaf: rung %s post-concat boundary validation: %w", quality, err)
	}
	return nil
}

func effectiveRawBucket(cfg VODPipelineConfig) string {
	bucket := strings.Trim(cfg.RawBucket, "/")
	if bucket == "" {
		return "raw-upload"
	}
	return bucket
}

func effectiveVodBucket(cfg VODPipelineConfig) string {
	bucket := strings.Trim(cfg.VodBucket, "/")
	if bucket == "" {
		return "vod-media"
	}
	return bucket
}

func effectiveTmpChunksBucket(cfg VODPipelineConfig) string {
	bucket := strings.Trim(cfg.TmpChunksBucket, "/")
	if bucket == "" {
		return defaultTmpChunksBucket
	}
	return bucket
}

func parseFFprobeMetadataOutput(output string) probeMetadata {
	meta := parseProbeMetadata(output)
	normalized := strings.ReplaceAll(output, "\r\n", "\n")
	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:idx]))
		val := strings.TrimSpace(strings.Trim(line[idx+1:], `"'`))
		switch key {
		case "width":
			if n, err := strconv.ParseInt(val, 10, 32); err == nil && n > 0 {
				meta.Width = int32(n)
			}
		case "height":
			if n, err := strconv.ParseInt(val, 10, 32); err == nil && n > 0 {
				meta.Height = int32(n)
			}
		case "codec_name":
			if val != "" {
				meta.Codec = strings.ToLower(val)
			}
		case "duration":
			if f, err := strconv.ParseFloat(val, 64); err == nil && f > 0 {
				meta.DurationMs = int64(math.Round(f * 1000))
			}
		}
	}
	return meta
}

func distributedRungsFromLadder(rungs []abrRung) []biz.DistributedRungSpec {
	out := make([]biz.DistributedRungSpec, 0, len(rungs))
	for _, rung := range rungs {
		out = append(out, biz.DistributedRungSpec{
			Quality:     rung.Quality,
			Width:       rung.Width,
			Height:      rung.Height,
			BitrateKbps: rung.BitrateKbps,
			Codec:       rung.Codec,
			CopyVideo:   rung.CopyVideo,
		})
	}
	return out
}

func abrRungsFromDistributed(specs []biz.DistributedRungSpec) []abrRung {
	out := make([]abrRung, 0, len(specs))
	for _, spec := range specs {
		out = append(out, abrRung{
			Quality:     spec.Quality,
			Width:       spec.Width,
			Height:      spec.Height,
			BitrateKbps: spec.BitrateKbps,
			CopyVideo:   spec.CopyVideo,
			Codec:       spec.Codec,
		})
	}
	return out
}

func isHQTier(tier string) bool {
	return strings.EqualFold(strings.TrimSpace(tier), "hq")
}

// SplitGOP probes source metadata and the keyframe index using only lightweight
// HTTP Range-friendly ffprobe requests, then produces GOP chunks, the rung
// ladder and the distribution decision.
func (a *DistributedTranscodeActivities) SplitGOP(ctx context.Context, input biz.SplitGOPInput) (biz.SplitGOPOutput, error) {
	var out biz.SplitGOPOutput
	if a == nil {
		return out, fmt.Errorf("split gop: activity is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	videoID := strings.TrimSpace(input.VideoID)
	rawKey := strings.TrimLeft(strings.TrimSpace(input.RawObjectKey), "/")
	if videoID == "" || rawKey == "" {
		return out, fmt.Errorf("split gop: video_id and raw_object_key are required")
	}
	cfg := a.cfg
	s3 := a.s3Client()
	rawBucket := effectiveRawBucket(cfg)

	sizeBytes, err := s3.HeadObjectSize(ctx, rawBucket, rawKey)
	if err != nil {
		return out, fmt.Errorf("split gop: head raw object: %w", err)
	}
	rawURL, err := PresignS3URL(http.MethodGet, cfg.Endpoint, cfg.AccessKey, cfg.SecretKey, cfg.Region,
		rawBucket, rawKey, 30*time.Minute, time.Now())
	if err != nil {
		return out, fmt.Errorf("split gop: presign raw object: %w", err)
	}

	metaOut, err := a.runProbe(ctx,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=width,height,codec_name:format=duration",
		"-of", "default=noprint_wrappers=1",
		rawURL,
	)
	if err != nil {
		return out, fmt.Errorf("split gop: probe metadata: %w", err)
	}
	meta := parseFFprobeMetadataOutput(string(metaOut))
	if meta.Width <= 0 || meta.Height <= 0 {
		return out, fmt.Errorf("split gop: probe found no video stream for %s", rawKey)
	}
	if meta.DurationMs <= 0 {
		return out, fmt.Errorf("split gop: probe found no duration for %s", rawKey)
	}
	durationSec := float64(meta.DurationMs) / 1000.0

	var keyframes []KeyframePacket
	kfOut, kfErr := a.runProbe(ctx,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_packets",
		"-show_entries", "packet=pts_time,pos,flags",
		"-of", "csv=p=0",
		rawURL,
	)
	if kfErr != nil {
		log.Printf("split gop: keyframe probe warning for %s: %v (falling back to equal chunks)", videoID, kfErr)
	} else {
		keyframes = ParseFFprobeKeyframePackets(string(kfOut))
	}

	targetChunkSec := input.TargetChunkSec
	if targetChunkSec <= 0 {
		targetChunkSec = cfg.GOPChunkTargetSec
	}
	if targetChunkSec <= 0 {
		targetChunkSec = defaultGOPChunkTargetSec
	}
	chunks := BuildGOPChunks(keyframes, durationSec, targetChunkSec)
	rungs := distributedRungsFromLadder(buildABRLadderForTier(meta, input.Tier, input.EnableHEVC))
	if len(rungs) == 0 {
		return out, fmt.Errorf("split gop: could not build distributed rung ladder from %dx%d", meta.Width, meta.Height)
	}
	return biz.SplitGOPOutput{
		DurationMs:       meta.DurationMs,
		Width:            meta.Width,
		Height:           meta.Height,
		Codec:            meta.Codec,
		Chunks:           chunks,
		Rungs:            rungs,
		ShouldDistribute: ShouldUseDistributedTranscode(durationSec, sizeBytes, cfg),
	}, nil
}

// EncodeChunk encodes one GOP chunk of one rung from the presigned source URL
// (streaming HTTP Range), transparently falls back from NVENC to software when
// hardware encoding fails, and uploads the intermediate MP4 to tmp-chunks.
func (a *DistributedTranscodeActivities) EncodeChunk(ctx context.Context, input biz.EncodeChunkInput) (biz.EncodeChunkOutput, error) {
	var out biz.EncodeChunkOutput
	if a == nil {
		return out, fmt.Errorf("encode chunk: activity is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	videoID := strings.TrimSpace(input.VideoID)
	rawKey := strings.TrimLeft(strings.TrimSpace(input.RawObjectKey), "/")
	quality := strings.TrimSpace(input.Rung.Quality)
	if videoID == "" || rawKey == "" || quality == "" {
		return out, fmt.Errorf("encode chunk: video_id, raw_object_key and rung quality are required")
	}
	if input.Chunk.DurationSec <= 0 {
		return out, fmt.Errorf("encode chunk: positive chunk duration is required")
	}
	if err := a.checkScratchAdmission(ctx); err != nil {
		return out, err
	}

	cfg := a.cfg
	s3 := a.s3Client()
	rawBucket := effectiveRawBucket(cfg)
	rawURL, err := PresignS3URL(http.MethodGet, cfg.Endpoint, cfg.AccessKey, cfg.SecretKey, cfg.Region,
		rawBucket, rawKey, 30*time.Minute, time.Now())
	if err != nil {
		return out, fmt.Errorf("encode chunk: presign raw object: %w", err)
	}

	baseWorkDir := strings.TrimSpace(cfg.WorkDir)
	if baseWorkDir != "" {
		if err := os.MkdirAll(baseWorkDir, 0o755); err != nil {
			return out, fmt.Errorf("encode chunk: create scratch root %s: %w", baseWorkDir, err)
		}
	}
	workDir, err := os.MkdirTemp(baseWorkDir, "vod-worker-"+sanitizeID(videoID)+"-chunk-")
	if err != nil {
		return out, fmt.Errorf("encode chunk: create workdir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	outPath := filepath.Join(workDir, fmt.Sprintf("chunk_%04d.mp4", input.Chunk.Index))
	runner := a.newRunner()
	preset := effectiveFFmpegPreset(cfg)
	usedNVENC := false
	if input.UseNVENC {
		if _, nvencErr := runner.Run(ctx, BuildChunkEncodeArgs(rawURL, outPath, input.Chunk, input.Rung, preset, true)...); nvencErr != nil {
			log.Printf("encode chunk: NVENC failed for video=%s quality=%s chunk=%d, falling back to software: %v",
				videoID, quality, input.Chunk.Index, nvencErr)
			_ = os.Remove(outPath)
			if _, retryErr := runner.Run(ctx, BuildChunkEncodeArgs(rawURL, outPath, input.Chunk, input.Rung, preset, false)...); retryErr != nil {
				return out, fmt.Errorf("encode chunk: NVENC failed (%v) and software fallback failed: %w", nvencErr, retryErr)
			}
		} else {
			usedNVENC = true
		}
	} else {
		if _, runErr := runner.Run(ctx, BuildChunkEncodeArgs(rawURL, outPath, input.Chunk, input.Rung, preset, false)...); runErr != nil {
			return out, fmt.Errorf("encode chunk: encode %s chunk %d: %w", quality, input.Chunk.Index, runErr)
		}
	}
	if !runner.FileExistsNonEmpty(ctx, outPath) {
		return out, fmt.Errorf("encode chunk: encoded output %s is missing or empty", outPath)
	}

	tmpBucket := effectiveTmpChunksBucket(cfg)
	objectKey := fmt.Sprintf("%s/%s/chunk_%04d.mp4", strings.Trim(videoID, "/"), quality, input.Chunk.Index)
	if err := s3.UploadFile(ctx, tmpBucket, objectKey, outPath, detectObjectContentType(outPath)); err != nil {
		return out, fmt.Errorf("encode chunk: upload %s/%s: %w", tmpBucket, objectKey, err)
	}
	return biz.EncodeChunkOutput{
		Index:          input.Chunk.Index,
		Quality:        quality,
		ChunkObjectKey: objectKey,
		DurationSec:    input.Chunk.DurationSec,
		UsedNVENC:      usedNVENC,
	}, nil
}

func escapeConcatPath(p string) string {
	return strings.ReplaceAll(p, "'", `'\''`)
}

func resolveChunkObjectKey(chunk biz.EncodeChunkOutput, tmpBucket, videoID, quality string) string {
	key := strings.TrimSpace(chunk.ChunkObjectKey)
	tmpBucket = strings.Trim(tmpBucket, "/")
	if key != "" {
		key = strings.TrimLeft(key, "/")
		if tmpBucket != "" && strings.HasPrefix(key, tmpBucket+"/") {
			key = strings.TrimPrefix(key, tmpBucket+"/")
		}
		return key
	}
	return fmt.Sprintf("%s/%s/chunk_%04d.mp4", strings.Trim(videoID, "/"), quality, chunk.Index)
}

// AssembleCMAF downloads the ordered intermediate chunks per rung, packages
// them into CMAF fMP4 renditions, extracts cover/sprite for non-HQ stages,
// atomically writes/merges master.m3u8, and reports the result to media-vod.
func (a *DistributedTranscodeActivities) AssembleCMAF(ctx context.Context, input biz.AssembleCMAFInput) error {
	if a == nil {
		return fmt.Errorf("assemble cmaf: activity is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	err := a.assembleCMAF(ctx, input)
	if err == nil {
		return nil
	}
	if IsScratchDiskPressureError(err) {
		log.Printf("assemble cmaf: deferring video %s due to scratch disk pressure: %v", input.VideoID, err)
		return err
	}
	if isHQTier(input.Tier) {
		// Stage-2 HQ assembly must never mark an already-READY video as FAILED.
		log.Printf("assemble cmaf: hq video %s failed without marking READY video failed: %v", input.VideoID, err)
		return err
	}
	if strings.TrimSpace(input.VideoID) != "" {
		baseAct := NewVodTranscodeActivityWithConfig(a.cfg)
		baseAct.reportFailure(ctx, input.VideoID, err)
	}
	return err
}

func (a *DistributedTranscodeActivities) assembleCMAF(ctx context.Context, input biz.AssembleCMAFInput) error {
	videoID := strings.TrimSpace(input.VideoID)
	if videoID == "" {
		return fmt.Errorf("assemble cmaf: video_id is required")
	}
	if len(input.Rungs) == 0 {
		return fmt.Errorf("assemble cmaf: at least one rung is required")
	}
	if len(input.Chunks) == 0 {
		return fmt.Errorf("assemble cmaf: at least one encoded chunk is required")
	}
	if err := a.checkScratchAdmission(ctx); err != nil {
		return err
	}

	cfg := a.cfg
	s3 := a.s3Client()
	runner := a.newRunner()
	rawBucket := effectiveRawBucket(cfg)
	vodBucket := effectiveVodBucket(cfg)
	tmpBucket := effectiveTmpChunksBucket(cfg)
	rawKey := strings.TrimLeft(strings.TrimSpace(input.RawObjectKey), "/")
	hq := isHQTier(input.Tier)

	baseWorkDir := strings.TrimSpace(cfg.WorkDir)
	if baseWorkDir != "" {
		if err := os.MkdirAll(baseWorkDir, 0o755); err != nil {
			return fmt.Errorf("assemble cmaf: create scratch root %s: %w", baseWorkDir, err)
		}
	}
	workDir, err := os.MkdirTemp(baseWorkDir, "vod-worker-"+sanitizeID(videoID)+"-assemble-")
	if err != nil {
		return fmt.Errorf("assemble cmaf: create workdir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	outRoot := filepath.Join(workDir, "out")
	partsRoot := filepath.Join(workDir, "parts")
	if err := os.MkdirAll(outRoot, 0o755); err != nil {
		return fmt.Errorf("assemble cmaf: mkdir output root: %w", err)
	}
	if err := os.MkdirAll(partsRoot, 0o755); err != nil {
		return fmt.Errorf("assemble cmaf: mkdir parts root: %w", err)
	}

	chunksByQuality := make(map[string][]biz.EncodeChunkOutput, len(input.Rungs))
	for _, chunk := range input.Chunks {
		quality := strings.TrimSpace(chunk.Quality)
		if quality == "" {
			return fmt.Errorf("assemble cmaf: encoded chunk %d has empty quality", chunk.Index)
		}
		chunksByQuality[quality] = append(chunksByQuality[quality], chunk)
	}
	for quality := range chunksByQuality {
		list := chunksByQuality[quality]
		sort.SliceStable(list, func(i, j int) bool { return list[i].Index < list[j].Index })
		chunksByQuality[quality] = list
	}

	for _, rung := range input.Rungs {
		quality := strings.TrimSpace(rung.Quality)
		if quality == "" {
			return fmt.Errorf("assemble cmaf: rung has empty quality")
		}
		chunks := chunksByQuality[quality]
		if len(chunks) == 0 {
			return fmt.Errorf("assemble cmaf: rung %s has no encoded chunks", quality)
		}
		rungOutDir := filepath.Join(outRoot, filepath.FromSlash(quality))
		if err := os.MkdirAll(rungOutDir, 0o755); err != nil {
			return fmt.Errorf("assemble cmaf: mkdir rung out dir %s: %w", quality, err)
		}
		partDir := filepath.Join(partsRoot, sanitizeID(quality))
		if err := os.MkdirAll(partDir, 0o755); err != nil {
			return fmt.Errorf("assemble cmaf: mkdir rung parts dir %s: %w", quality, err)
		}

		var concat strings.Builder
		chunkTimings := make([]ChunkBoundaryTiming, 0, len(chunks))
		var timelineOffsetMs float64
		for _, chunk := range chunks {
			objectKey := resolveChunkObjectKey(chunk, tmpBucket, videoID, quality)
			destPath := filepath.Join(partDir, fmt.Sprintf("chunk_%04d.mp4", chunk.Index))
			if err := s3.DownloadToFile(ctx, tmpBucket, objectKey, destPath); err != nil {
				return fmt.Errorf("assemble cmaf: download chunk %s/%s: %w", tmpBucket, objectKey, err)
			}
			stat, statErr := os.Stat(destPath)
			if statErr != nil || stat.IsDir() || stat.Size() == 0 {
				return fmt.Errorf("assemble cmaf: downloaded chunk %s/%s is empty", tmpBucket, objectKey)
			}
			localTiming, probeErr := a.probeChunkBoundaryTiming(ctx, destPath, chunk.Index)
			if probeErr != nil {
				return fmt.Errorf("assemble cmaf: probe chunk %s/%s timing: %w", tmpBucket, objectKey, probeErr)
			}
			chunkTimings = append(chunkTimings, localTiming.WithOffset(timelineOffsetMs))
			advanceMs := localTiming.ContainerDurationMs
			if advanceMs <= 0 {
				advanceMs = math.Max(localTiming.VideoEndMs, localTiming.AudioEndMs)
			}
			timelineOffsetMs += advanceMs
			if _, err := fmt.Fprintf(&concat, "file '%s'\n", escapeConcatPath(filepath.ToSlash(destPath))); err != nil {
				return fmt.Errorf("assemble cmaf: write concat entry for %s: %w", quality, err)
			}
		}
		if err := ValidateConcatBoundarySync(chunkTimings, MaxConcatAVDriftMs); err != nil {
			return fmt.Errorf("assemble cmaf: rung %s pre-concat boundary validation: %w", quality, err)
		}
		concatListPath := filepath.Join(partDir, "concat.txt")
		if err := os.WriteFile(concatListPath, []byte(concat.String()), 0o644); err != nil {
			return fmt.Errorf("assemble cmaf: write concat list for %s: %w", quality, err)
		}
		if _, err := runner.RunInDir(ctx, outRoot, BuildConcatCMAFArgs(concatListPath, rung)...); err != nil {
			return fmt.Errorf("assemble cmaf: package rung %s: %w", quality, err)
		}
		if err := a.validateConcatOutputSync(ctx, filepath.Join(rungOutDir, "index.m3u8"), quality); err != nil {
			return err
		}
	}

	if !hq {
		if rawKey == "" {
			return fmt.Errorf("assemble cmaf: raw_object_key is required to extract cover/sprite")
		}
		rawURL, err := PresignS3URL(http.MethodGet, cfg.Endpoint, cfg.AccessKey, cfg.SecretKey, cfg.Region,
			rawBucket, rawKey, 30*time.Minute, time.Now())
		if err != nil {
			return fmt.Errorf("assemble cmaf: presign raw object for cover/sprite: %w", err)
		}
		coverPath := filepath.Join(outRoot, "cover.jpg")
		if _, err := runner.Run(ctx,
			"-y", "-hide_banner", "-loglevel", "error",
			"-ss", "10", "-i", rawURL, "-frames:v", "1", "-q:v", "2", coverPath,
		); err != nil || !runner.FileExistsNonEmpty(ctx, coverPath) {
			if _, fallbackErr := runner.Run(ctx,
				"-y", "-hide_banner", "-loglevel", "error",
				"-i", rawURL, "-frames:v", "1", "-q:v", "2", coverPath,
			); fallbackErr != nil {
				return fmt.Errorf("assemble cmaf: extract cover: %w", fallbackErr)
			}
		}
		durationSec := float64(input.DurationMs) / 1000.0
		if durationSec <= 0 {
			durationSec = 60
		}
		spriteFilter := buildSpriteFilter(durationSec)
		spritePath := filepath.Join(outRoot, "sprite.jpg")
		spriteExtracted := false
		if durationSec >= 120 {
			fastArgs := append([]string{
				"-y", "-hide_banner", "-loglevel", "error",
				"-skip_frame", "nokey",
				"-i", rawURL,
			}, buildSpriteArgs(spriteFilter, spritePath)...)
			if _, fastErr := runner.Run(ctx, fastArgs...); fastErr == nil && runner.FileExistsNonEmpty(ctx, spritePath) {
				spriteExtracted = true
			}
		}
		if !spriteExtracted {
			if _, spriteErr := runner.Run(ctx, append([]string{
				"-y", "-hide_banner", "-loglevel", "error",
				"-i", rawURL,
			}, buildSpriteArgs(spriteFilter, spritePath)...)...); spriteErr != nil {
				return fmt.Errorf("assemble cmaf: extract sprite: %w", spriteErr)
			}
		}
	}

	newRungs := abrRungsFromDistributed(input.Rungs)
	masterKey := videoID + "/master.m3u8"
	var masterContent string
	if hq {
		existingContent := ""
		existing, dlErr := s3.DownloadBytes(ctx, vodBucket, masterKey)
		if dlErr != nil {
			if !errors.Is(dlErr, ErrMinioObjectNotFound) {
				return fmt.Errorf("assemble cmaf: download existing master playlist: %w", dlErr)
			}
		} else {
			existingContent = string(existing)
		}
		merged := mergeABRLadders(parseMasterPlaylistRungs(existingContent), newRungs)
		if len(merged) == 0 {
			return fmt.Errorf("assemble cmaf: merged master playlist has no rungs")
		}
		masterContent = renderMasterPlaylist(merged)
	} else {
		masterContent = renderMasterPlaylist(newRungs)
		if strings.TrimSpace(masterContent) == "" {
			return fmt.Errorf("assemble cmaf: rendered master playlist is empty")
		}
	}
	if err := os.WriteFile(filepath.Join(outRoot, "master.m3u8"), []byte(masterContent), 0o644); err != nil {
		return fmt.Errorf("assemble cmaf: write master playlist: %w", err)
	}

	uploaded := make(map[string]struct{})
	walkErr := filepath.WalkDir(outRoot, func(localPath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		relPath, relErr := filepath.Rel(outRoot, localPath)
		if relErr != nil {
			return relErr
		}
		relKey := filepath.ToSlash(relPath)
		if relKey == "master.m3u8" {
			return nil
		}
		stat, statErr := entry.Info()
		if statErr != nil || stat.Size() == 0 {
			return nil
		}
		objectKey := videoID + "/" + relKey
		if err := s3.UploadFile(ctx, vodBucket, objectKey, localPath, detectObjectContentType(localPath)); err != nil {
			return fmt.Errorf("assemble cmaf: upload %s: %w", objectKey, err)
		}
		uploaded[relKey] = struct{}{}
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	if err := validateUploadedHQOutputs(uploaded, newRungs); err != nil {
		return err
	}
	if !hq {
		for _, required := range []string{"cover.jpg", "sprite.jpg"} {
			if _, ok := uploaded[required]; !ok {
				return fmt.Errorf("assemble cmaf: required output %s was not uploaded", required)
			}
		}
	}
	if err := s3.UploadBytes(ctx, vodBucket, masterKey, []byte(masterContent), detectObjectContentType("master.m3u8")); err != nil {
		return fmt.Errorf("assemble cmaf: upload master playlist: %w", err)
	}
	uploaded["master.m3u8"] = struct{}{}
	if hq {
		if err := validateUploadedHQOutputs(uploaded, newRungs); err != nil {
			return err
		}
	} else if err := validateUploadedOutputs(uploaded, newRungs); err != nil {
		return err
	}

	base := "/" + vodBucket + "/" + videoID
	result := &vodPipelineResult{
		DurationMs:       input.DurationMs,
		Width:            input.Width,
		Height:           input.Height,
		Codec:            input.Codec,
		CoverPath:        base + "/cover.jpg",
		SpritePath:       base + "/sprite.jpg",
		HlsManifestPath:  base + "/master.m3u8",
		DashManifestPath: "",
		Rungs:            newRungs,
	}
	baseAct := NewVodTranscodeActivityWithConfig(cfg)
	vodInput := biz.VodTranscodeInput{
		VideoID:      videoID,
		RawObjectKey: input.RawObjectKey,
		EnableDRM:    input.EnableDRM,
		Tier:         input.Tier,
	}
	if hq {
		if err := baseAct.reportHeatUpgradeSuccess(ctx, vodInput, result); err != nil {
			return err
		}
		baseAct.tagRawTranscoded(ctx, input.RawObjectKey)
		return nil
	}
	return baseAct.reportSuccess(ctx, vodInput, result)
}
