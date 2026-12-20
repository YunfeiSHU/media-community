package data

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/grpc"
)

func TestParseFFprobeKeyframePackets(t *testing.T) {
	sample := strings.Join([]string{
		"0.000000,48,K__",
		"0.041667,1024,__",
		"6.000000,2048,K__",
		"N/A,0,K__",
		"9.0,abc,K__",
		`12.500000,"4096","K"`,
		"",
	}, "\r\n")
	packets := ParseFFprobeKeyframePackets(sample)
	if len(packets) != 3 {
		t.Fatalf("keyframe count = %d, want 3: %+v", len(packets), packets)
	}
	wantPTS := []float64{0, 6, 12.5}
	wantPos := []int64{48, 2048, 4096}
	for i, pkt := range packets {
		if pkt.PTSSec != wantPTS[i] || pkt.Pos != wantPos[i] || !pkt.IsKey {
			t.Fatalf("packet[%d] = %+v, want pts=%v pos=%d key=true", i, pkt, wantPTS[i], wantPos[i])
		}
	}
	if got := ParseFFprobeKeyframePackets(""); len(got) != 0 {
		t.Fatalf("empty csv should produce no packets: %+v", got)
	}
	if got := ParseFFprobeKeyframePackets("1.0,10,__\n"); len(got) != 0 {
		t.Fatalf("non-keyframe packets should be filtered: %+v", got)
	}
}

func TestBuildGOPChunks(t *testing.T) {
	keyframes := make([]KeyframePacket, 0, 25)
	for pts := 0.0; pts <= 120.0; pts += 6 {
		keyframes = append(keyframes, KeyframePacket{PTSSec: pts, Pos: int64(pts * 1024), IsKey: true})
	}
	chunks := BuildGOPChunks(keyframes, 120, 45)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %+v", chunks)
	}
	if chunks[0].Index != 0 || chunks[0].StartSec != 0 {
		t.Fatalf("first chunk must start at 0: %+v", chunks[0])
	}
	keySet := make(map[float64]bool, len(keyframes))
	for _, kf := range keyframes {
		keySet[kf.PTSSec] = true
	}
	for i, chunk := range chunks {
		if chunk.Index != i {
			t.Fatalf("chunk[%d] index = %d", i, chunk.Index)
		}
		if chunk.DurationSec <= 0 {
			t.Fatalf("chunk[%d] duration must be positive: %+v", i, chunk)
		}
		if i > 0 {
			prev := chunks[i-1]
			if prev.StartSec+prev.DurationSec != chunk.StartSec {
				t.Fatalf("chunk %d not contiguous: prev=%+v next=%+v", i, prev, chunk)
			}
			if !keySet[chunk.StartSec] {
				t.Fatalf("chunk %d start %v is not a keyframe boundary", i, chunk.StartSec)
			}
		}
	}
	last := chunks[len(chunks)-1]
	if math.Abs(last.StartSec+last.DurationSec-120) > 1e-6 {
		t.Fatalf("last chunk end = %v, want 120", last.StartSec+last.DurationSec)
	}
	for i := 1; i < len(chunks); i++ {
		if chunks[i].StartSec < 45-1e-6 {
			t.Fatalf("chunk boundary too early: %+v", chunks)
		}
	}

	t.Run("unsorted keyframes are sorted before splitting", func(t *testing.T) {
		unsorted := []KeyframePacket{
			{PTSSec: 60}, {PTSSec: 0}, {PTSSec: 30}, {PTSSec: 10},
		}
		got := BuildGOPChunks(unsorted, 70, 20)
		if len(got) != 3 {
			t.Fatalf("chunks = %d, want 3: %+v", len(got), got)
		}
		wantStarts := []float64{0, 30, 60}
		for i, start := range wantStarts {
			if math.Abs(got[i].StartSec-start) > 1e-9 {
				t.Fatalf("chunk[%d] start = %v, want %v", i, got[i].StartSec, start)
			}
		}
		if math.Abs(got[2].StartSec+got[2].DurationSec-70) > 1e-9 {
			t.Fatalf("last chunk does not cover full duration: %+v", got)
		}
	})

	t.Run("no keyframes falls back to equal duration split", func(t *testing.T) {
		got := BuildGOPChunks(nil, 120, 45)
		if len(got) != 3 {
			t.Fatalf("equal split chunks = %d, want 3: %+v", len(got), got)
		}
		for i, chunk := range got {
			if math.Abs(chunk.DurationSec-40) > 1e-6 {
				t.Fatalf("chunk[%d] duration = %v, want 40", i, chunk.DurationSec)
			}
			if i > 0 && got[i-1].StartSec+got[i-1].DurationSec != chunk.StartSec {
				t.Fatalf("equal split not contiguous: %+v", got)
			}
		}
		if math.Abs(got[2].StartSec+got[2].DurationSec-120) > 1e-6 {
			t.Fatalf("equal split does not cover full duration: %+v", got)
		}
	})

	t.Run("default target and zero inputs", func(t *testing.T) {
		got := BuildGOPChunks(nil, 90, 0)
		if len(got) != 2 {
			t.Fatalf("default target chunks = %d, want 2: %+v", len(got), got)
		}
		if math.Abs(got[0].DurationSec-45) > 1e-9 || math.Abs(got[1].DurationSec-45) > 1e-9 {
			t.Fatalf("default 45s target not applied: %+v", got)
		}
		if got := BuildGOPChunks(nil, 0, 45); got != nil {
			t.Fatalf("zero duration should return nil, got %+v", got)
		}
	})
}

func TestShouldUseDistributedTranscode(t *testing.T) {
	cfg := VODPipelineConfig{}
	if !ShouldUseDistributedTranscode(901, 1024, cfg) {
		t.Fatal("long duration should trigger distributed transcode")
	}
	if !ShouldUseDistributedTranscode(120, 600<<20, cfg) {
		t.Fatal("large size should trigger distributed transcode")
	}
	if ShouldUseDistributedTranscode(120, 100<<20, cfg) {
		t.Fatal("short small video should not trigger distributed transcode")
	}
	custom := VODPipelineConfig{
		DistributedMinDurationSec: 60,
		DistributedMinSizeBytes:   1000,
	}
	if !ShouldUseDistributedTranscode(60, 10, custom) {
		t.Fatal("custom duration threshold should trigger")
	}
	if !ShouldUseDistributedTranscode(10, 1000, custom) {
		t.Fatal("custom size threshold should trigger")
	}
	if ShouldUseDistributedTranscode(59, 999, custom) {
		t.Fatal("below custom thresholds should not trigger")
	}
}

func TestBuildChunkEncodeArgs(t *testing.T) {
	chunk := biz.GOPChunkSpec{Index: 1, StartSec: 10.5, DurationSec: 45}
	h264Rung := biz.DistributedRungSpec{
		Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264",
	}
	args := BuildChunkEncodeArgs("https://minio.local/raw-upload/raw/x.mp4?X-Amz-Signature=abc",
		"/scratch/chunk_0001.mp4", chunk, h264Rung, "superfast", false)
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"-y", "-hide_banner", "-loglevel error",
		"-ss 10.5", "-t 45", "-i https://minio.local/raw-upload/raw/x.mp4?X-Amz-Signature=abc",
		"-map 0:v:0", "-map 0:a:0?",
		"-c:v libx264", "-preset superfast",
		"-flags +cgop", "-x264-params open-gop=0",
		"-vf scale=-2:720", "-b:v 2500k", "-maxrate 2875k", "-bufsize 5000k",
		"-g 48", "-keyint_min 48", "-sc_threshold 0",
		"-avoid_negative_ts make_zero", "-movflags +faststart",
		"/scratch/chunk_0001.mp4",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("software H.264 chunk args missing %q:\n%s", needle, joined)
		}
	}
	if args[len(args)-1] != "/scratch/chunk_0001.mp4" {
		t.Fatalf("output path must be last arg: %v", args)
	}
	ssIdx, tIdx, iIdx := -1, -1, -1
	for i, arg := range args {
		switch arg {
		case "-ss":
			ssIdx = i
		case "-t":
			tIdx = i
		case "-i":
			iIdx = i
		}
	}
	if ssIdx < 0 || ssIdx >= tIdx || tIdx >= iIdx {
		t.Fatalf("-ss/-t must precede -i: %v", args)
	}

	nvencH264 := strings.Join(BuildChunkEncodeArgs("url", "out.mp4", chunk, h264Rung, "superfast", true), " ")
	for _, needle := range []string{
		"-c:v h264_nvenc -preset p4",
		"-flags +cgop",
		"-g 48 -keyint_min 48 -sc_threshold 0",
		"-avoid_negative_ts make_zero -movflags +faststart",
	} {
		if !strings.Contains(nvencH264, needle) {
			t.Fatalf("NVENC H.264 args missing %q:\n%s", needle, nvencH264)
		}
	}
	if strings.Contains(nvencH264, "libx264") {
		t.Fatalf("NVENC H.264 args must not use libx264: %s", nvencH264)
	}
	if strings.Contains(nvencH264, "-x264-params") {
		t.Fatalf("NVENC H.264 args must stay NVENC-compatible without x264-params: %s", nvencH264)
	}

	hevcRung := biz.DistributedRungSpec{
		Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265",
	}
	nvencHEVC := strings.Join(BuildChunkEncodeArgs("url", "out.mp4", chunk, hevcRung, "", true), " ")
	for _, needle := range []string{
		"-c:v hevc_nvenc -preset p4 -tag:v hvc1",
		"-flags +cgop",
		"-vf scale=-2:1080", "-b:v 3500k",
		"-avoid_negative_ts make_zero",
	} {
		if !strings.Contains(nvencHEVC, needle) {
			t.Fatalf("NVENC HEVC args missing %q:\n%s", needle, nvencHEVC)
		}
	}
	if strings.Contains(nvencHEVC, "-x265-params") {
		t.Fatalf("NVENC HEVC args must stay NVENC-compatible without x265-params: %s", nvencHEVC)
	}
	softwareHEVC := strings.Join(BuildChunkEncodeArgs("url", "out.mp4", chunk, hevcRung, "fast", false), " ")
	for _, needle := range []string{
		"-c:v libx265 -preset fast -tag:v hvc1",
		"-flags +cgop", "-x265-params open-gop=0",
		"-g 48", "-avoid_negative_ts make_zero", "-movflags +faststart",
	} {
		if !strings.Contains(softwareHEVC, needle) {
			t.Fatalf("software HEVC args missing %q:\n%s", needle, softwareHEVC)
		}
	}
}

func TestBuildConcatCMAFArgs(t *testing.T) {
	rung := biz.DistributedRungSpec{Quality: "720p", Codec: "h264"}
	args := BuildConcatCMAFArgs("/scratch/parts/concatenated.txt", rung)
	joined := strings.Join(args, " ")
	want := "-f concat -safe 0 -i /scratch/parts/concatenated.txt -c copy -avoid_negative_ts make_zero -f hls -hls_time 6 -hls_list_size 0 " +
		"-hls_segment_type fmp4 -hls_fmp4_init_filename init.mp4 -hls_flags independent_segments " +
		"-hls_segment_filename 720p/seg_%03d.m4s 720p/index.m3u8"
	if !strings.Contains(joined, want) {
		t.Fatalf("concat CMAF args mismatch:\n got: %s\nwant substring: %s", joined, want)
	}
	hevc := strings.Join(BuildConcatCMAFArgs("concat.txt", biz.DistributedRungSpec{Quality: "1080p_hevc", Codec: "h265"}), " ")
	if !strings.Contains(hevc, "-c copy -avoid_negative_ts make_zero -f hls") || !strings.Contains(hevc, "-tag:v hvc1") {
		t.Fatalf("HEVC concat args missing hvc1 tag: %s", hevc)
	}
}

func TestParseChunkBoundaryTimingFromFFprobeJSON(t *testing.T) {
	sample := `{
		"streams": [
			{"codec_type": "video", "start_time": "0.000000", "duration": "45.000000"},
			{"codec_type": "audio", "start_time": "0.000000", "duration": "45.010000"}
		],
		"format": {"start_time": "0.000000", "duration": "45.010000"}
	}`
	timing, err := ParseChunkBoundaryTimingFromFFprobeJSON(sample, 3)
	if err != nil {
		t.Fatalf("ParseChunkBoundaryTimingFromFFprobeJSON failed: %v", err)
	}
	if timing.Index != 3 {
		t.Fatalf("Index = %d, want 3", timing.Index)
	}
	if math.Abs(timing.VideoStartMs) > 1e-6 || math.Abs(timing.VideoEndMs-45000) > 1e-6 {
		t.Fatalf("unexpected video interval: %+v", timing)
	}
	if math.Abs(timing.AudioStartMs) > 1e-6 || math.Abs(timing.AudioEndMs-45010) > 1e-6 {
		t.Fatalf("unexpected audio interval: %+v", timing)
	}
	if math.Abs(timing.ContainerDurationMs-45010) > 1e-6 {
		t.Fatalf("ContainerDurationMs = %v, want 45010", timing.ContainerDurationMs)
	}

	t.Run("video only without audio", func(t *testing.T) {
		videoOnly := `{"streams":[{"codec_type":"video","start_time":"0","duration":"10"}],"format":{"duration":"10"}}`
		got, err := ParseChunkBoundaryTimingFromFFprobeJSON(videoOnly, 0)
		if err != nil {
			t.Fatalf("video-only parse failed: %v", err)
		}
		if got.HasAudio() || math.Abs(got.VideoEndMs-10000) > 1e-6 {
			t.Fatalf("unexpected video-only timing: %+v", got)
		}
	})

	t.Run("invalid inputs are rejected", func(t *testing.T) {
		if _, err := ParseChunkBoundaryTimingFromFFprobeJSON("not-json", 0); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
		if _, err := ParseChunkBoundaryTimingFromFFprobeJSON(`{"streams":[{"codec_type":"audio","duration":"1"}]}`, 0); err == nil {
			t.Fatal("expected error when no video stream exists")
		}
		if _, err := ParseChunkBoundaryTimingFromFFprobeJSON(`{"streams":[{"codec_type":"video"}]}`, 0); err == nil {
			t.Fatal("expected error when video duration is missing")
		}
	})
}

func TestValidateConcatBoundarySync(t *testing.T) {
	valid := []ChunkBoundaryTiming{
		{Index: 0, VideoStartMs: 0, VideoEndMs: 45000, AudioStartMs: 0, AudioEndMs: 45005, ContainerDurationMs: 45005},
		{Index: 1, VideoStartMs: 45005, VideoEndMs: 90005, AudioStartMs: 45005, AudioEndMs: 90010, ContainerDurationMs: 45005},
	}
	if err := ValidateConcatBoundarySync(valid, MaxConcatAVDriftMs); err != nil {
		t.Fatalf("valid boundaries should pass: %v", err)
	}
	if err := ValidateConcatBoundarySync(valid[:1], 0); err != nil {
		t.Fatalf("single valid chunk should pass with default threshold: %v", err)
	}

	t.Run("A/V drift at boundary >= 20ms is rejected", func(t *testing.T) {
		drifted := []ChunkBoundaryTiming{
			{Index: 0, VideoStartMs: 0, VideoEndMs: 45000, AudioStartMs: 0, AudioEndMs: 45020, ContainerDurationMs: 45020},
		}
		err := ValidateConcatBoundarySync(drifted, MaxConcatAVDriftMs)
		if err == nil || !strings.Contains(err.Error(), "drift") || !strings.Contains(err.Error(), "20.000ms") {
			t.Fatalf("expected clear drift error for >=20ms, got %v", err)
		}
	})

	t.Run("cumulative A/V drift >= 20ms is rejected", func(t *testing.T) {
		accumulated := []ChunkBoundaryTiming{
			{Index: 0, VideoStartMs: 0, VideoEndMs: 45000, AudioStartMs: 0, AudioEndMs: 45012, ContainerDurationMs: 45012},
			{Index: 1, VideoStartMs: 45012, VideoEndMs: 90012, AudioStartMs: 45012, AudioEndMs: 90024, ContainerDurationMs: 45012},
		}
		err := ValidateConcatBoundarySync(accumulated, MaxConcatAVDriftMs)
		if err == nil || !strings.Contains(err.Error(), "cumulative") {
			t.Fatalf("expected cumulative drift error, got %v", err)
		}
	})

	t.Run("non-monotonic or negative intervals are rejected", func(t *testing.T) {
		negativeDuration := []ChunkBoundaryTiming{
			{Index: 0, VideoStartMs: 1000, VideoEndMs: 1000, AudioStartMs: 0, AudioEndMs: 1000},
		}
		if err := ValidateConcatBoundarySync(negativeDuration, MaxConcatAVDriftMs); err == nil {
			t.Fatal("expected error for zero/non-monotonic video interval")
		}
		negativeStart := []ChunkBoundaryTiming{
			{Index: 0, VideoStartMs: -10, VideoEndMs: 1000, AudioStartMs: 0, AudioEndMs: 1000},
		}
		if err := ValidateConcatBoundarySync(negativeStart, MaxConcatAVDriftMs); err == nil {
			t.Fatal("expected error for negative start PTS")
		}
		overlap := []ChunkBoundaryTiming{
			{Index: 0, VideoStartMs: 0, VideoEndMs: 45000, AudioStartMs: 0, AudioEndMs: 45000},
			{Index: 1, VideoStartMs: 44990, VideoEndMs: 90000, AudioStartMs: 45000, AudioEndMs: 90000},
		}
		if err := ValidateConcatBoundarySync(overlap, MaxConcatAVDriftMs); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Fatalf("expected overlap error, got %v", err)
		}
		largeGap := []ChunkBoundaryTiming{
			{Index: 0, VideoStartMs: 0, VideoEndMs: 45000, AudioStartMs: 0, AudioEndMs: 45000},
			{Index: 1, VideoStartMs: 45200, VideoEndMs: 90200, AudioStartMs: 45200, AudioEndMs: 90200},
		}
		if err := ValidateConcatBoundarySync(largeGap, MaxConcatAVDriftMs); err == nil || !strings.Contains(err.Error(), "gap") {
			t.Fatalf("expected large gap error, got %v", err)
		}
	})

	t.Run("empty chunk list is rejected", func(t *testing.T) {
		if err := ValidateConcatBoundarySync(nil, MaxConcatAVDriftMs); err == nil {
			t.Fatal("expected error for empty chunk timing list")
		}
	})
}

const syntheticChunkTimingJSON = `{
	"streams": [
		{"codec_type": "video", "start_time": "0.000000", "duration": "45.000000"},
		{"codec_type": "audio", "start_time": "0.000000", "duration": "45.000000"}
	],
	"format": {"start_time": "0.000000", "duration": "45.000000"}
}`

type phaseCS3Server struct {
	mu              sync.Mutex
	objects         map[string][]byte
	headSizes       map[string]int64
	requests        []string
	lifecycleBodies map[string]string
	tagRequests     []string
	server          *httptest.Server
}

func newPhaseCS3Server(t *testing.T) *phaseCS3Server {
	t.Helper()
	h := &phaseCS3Server{
		objects:         make(map[string][]byte),
		headSizes:       make(map[string]int64),
		lifecycleBodies: make(map[string]string),
	}
	h.server = httptest.NewServer(http.HandlerFunc(h.handle))
	t.Cleanup(h.server.Close)
	return h
}

func (h *phaseCS3Server) handle(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.requests = append(h.requests, r.Method+" "+r.URL.Path)
	h.mu.Unlock()

	switch r.Method {
	case http.MethodHead:
		h.mu.Lock()
		size, ok := h.headSizes[r.URL.Path]
		if !ok {
			if data, exists := h.objects[r.URL.Path]; exists {
				size, ok = int64(len(data)), true
			}
		}
		h.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		h.mu.Lock()
		data, ok := h.objects[r.URL.Path]
		h.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		query := r.URL.RawQuery
		h.mu.Lock()
		switch {
		case strings.Contains(query, "tagging="):
			h.tagRequests = append(h.tagRequests, r.Method+" "+r.URL.Path+"?"+query)
		case strings.Contains(query, "lifecycle="):
			h.lifecycleBodies[r.URL.Path] = string(body)
		default:
			h.objects[r.URL.Path] = body
		}
		h.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *phaseCS3Server) seed(path string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.objects[path] = append([]byte(nil), data...)
}

func (h *phaseCS3Server) setHeadSize(path string, size int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.headSizes[path] = size
}

func (h *phaseCS3Server) object(path string) ([]byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, ok := h.objects[path]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), data...), true
}

func (h *phaseCS3Server) requestMethodsAndPaths() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.requests...)
}

func (h *phaseCS3Server) tags() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.tagRequests...)
}

func phaseCTestConfig(endpoint, grpcAddr, workDir string) VODPipelineConfig {
	return VODPipelineConfig{
		Endpoint:                  endpoint,
		AccessKey:                 "minioadmin",
		SecretKey:                 "minioadmin",
		Region:                    "us-east-1",
		RawBucket:                 "raw-upload",
		VodBucket:                 "vod-media",
		TmpChunksBucket:           "tmp-chunks",
		TmpChunksRetentionDays:    1,
		WorkDir:                   workDir,
		FFmpegBin:                 "ffmpeg",
		FFprobeBin:                "ffprobe",
		FFmpegPreset:              "superfast",
		UseDocker:                 false,
		VODGRPCAddr:               grpcAddr,
		MinFreeScratchBytes:       1,
		MaxScratchUsageRatio:      0.99,
		GOPChunkTargetSec:         45,
		DistributedMinDurationSec: 900,
		DistributedMinSizeBytes:   500 << 20,
	}
}

func enoughScratchGuard(cfg VODPipelineConfig) *ScratchAdmissionGuard {
	return NewScratchAdmissionGuard(cfg).
		WithStatFn(func(string) (DiskSpaceStats, error) {
			return DiskSpaceStats{FreeBytes: 10000, TotalBytes: 10000}, nil
		}).
		WithReapFn(func(string, time.Duration, time.Time) (int, error) { return 0, nil })
}

func lowScratchGuard(cfg VODPipelineConfig) *ScratchAdmissionGuard {
	return NewScratchAdmissionGuard(cfg).
		WithStatFn(func(string) (DiskSpaceStats, error) {
			return DiskSpaceStats{FreeBytes: 10, TotalBytes: 10000}, nil
		}).
		WithReapFn(func(string, time.Duration, time.Time) (int, error) { return 0, nil })
}

func startFakeVodGRPC(t *testing.T) (*fakeVodService, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gsrv := grpc.NewServer()
	fake := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	t.Cleanup(func() {
		gsrv.Stop()
		_ = lis.Close()
	})
	return fake, lis.Addr().String()
}

func TestHeadObjectSize(t *testing.T) {
	server := newPhaseCS3Server(t)
	server.setHeadSize("/raw-upload/raw/guest/vid.mp4", 123456789)
	cfg := phaseCTestConfig(server.server.URL, "", t.TempDir())
	client := NewS3MinioClient(cfg)

	size, err := client.HeadObjectSize(context.Background(), "raw-upload", "raw/guest/vid.mp4")
	if err != nil {
		t.Fatalf("HeadObjectSize failed: %v", err)
	}
	if size != 123456789 {
		t.Fatalf("HeadObjectSize = %d, want 123456789", size)
	}
	methods := server.requestMethodsAndPaths()
	foundHead := false
	for _, request := range methods {
		if request == "HEAD /raw-upload/raw/guest/vid.mp4" {
			foundHead = true
		}
	}
	if !foundHead {
		t.Fatalf("expected HEAD request, got %v", methods)
	}

	if _, err := client.HeadObjectSize(context.Background(), "raw-upload", "raw/guest/missing.mp4"); !errors.Is(err, ErrMinioObjectNotFound) {
		t.Fatalf("missing object error = %v, want ErrMinioObjectNotFound", err)
	}
	if _, err := client.HeadObjectSize(context.Background(), "", "raw/x.mp4"); err == nil {
		t.Fatal("expected error for empty bucket")
	}
	if _, err := client.HeadObjectSize(context.Background(), "raw-upload", ""); err == nil {
		t.Fatal("expected error for empty key")
	}
	var nilClient *S3MinioClient
	if _, err := nilClient.HeadObjectSize(context.Background(), "raw-upload", "raw/x.mp4"); err == nil {
		t.Fatal("expected error for nil client")
	}
}

func TestEnsureTmpChunksLifecycle(t *testing.T) {
	body, err := BuildTmpChunksLifecycleXML(1)
	if err != nil {
		t.Fatalf("BuildTmpChunksLifecycleXML failed: %v", err)
	}
	text := string(body)
	for _, needle := range []string{
		`xmlns="http://s3.amazonaws.com/doc/2006-03-01/"`,
		"<ID>expire-tmp-chunks-after-1d</ID>",
		"<Status>Enabled</Status>",
		"<Days>1</Days>",
	} {
		if !strings.Contains(text, needle) {
			t.Fatalf("tmp chunks lifecycle XML missing %q:\n%s", needle, text)
		}
	}
	if _, err := BuildTmpChunksLifecycleXML(0); err == nil {
		t.Fatal("expected error for non-positive retention days")
	}

	server := newPhaseCS3Server(t)
	cfg := phaseCTestConfig(server.server.URL, "", t.TempDir())
	client := NewS3MinioClient(cfg)
	if err := client.EnsureTmpChunksLifecycle(context.Background(), "", 0); err != nil {
		t.Fatalf("EnsureTmpChunksLifecycle failed: %v", err)
	}
	server.mu.Lock()
	lifecycleBody := server.lifecycleBodies["/tmp-chunks"]
	server.mu.Unlock()
	if !strings.Contains(lifecycleBody, "<Days>1</Days>") {
		t.Fatalf("tmp-chunks lifecycle body missing 1d expiration: %q", lifecycleBody)
	}

	if err := client.EnsureTmpChunksLifecycle(context.Background(), "custom-tmp", 2); err != nil {
		t.Fatalf("EnsureTmpChunksLifecycle custom failed: %v", err)
	}
	server.mu.Lock()
	customBody := server.lifecycleBodies["/custom-tmp"]
	server.mu.Unlock()
	if !strings.Contains(customBody, "<Days>2</Days>") {
		t.Fatalf("custom tmp lifecycle body missing 2d expiration: %q", customBody)
	}

	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(failServer.Close)
	failClient := NewS3MinioClient(phaseCTestConfig(failServer.URL, "", t.TempDir()))
	if err := failClient.EnsureTmpChunksLifecycle(context.Background(), "tmp-chunks", 1); err == nil {
		t.Fatal("expected error for non-2xx lifecycle response")
	}
}

func TestEncodeChunk_NVENCFallbackToSoftware(t *testing.T) {
	server := newPhaseCS3Server(t)
	cfg := phaseCTestConfig(server.server.URL, "", t.TempDir())
	newActivity := func(runFn func(context.Context, ...string) ([]byte, error), guard *ScratchAdmissionGuard) *DistributedTranscodeActivities {
		act := NewDistributedTranscodeActivitiesWithConfig(cfg)
		act.guard = guard
		act.runner = &ffmpegRunner{cfg: cfg, runFn: runFn}
		return act
	}
	chunk := biz.GOPChunkSpec{Index: 2, StartSec: 90, DurationSec: 45}
	rung := biz.DistributedRungSpec{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}
	input := biz.EncodeChunkInput{
		VideoID: "vid_chunk", RawObjectKey: "raw/guest/vid_chunk.mp4",
		Chunk: chunk, Rung: rung, UseNVENC: true,
	}

	t.Run("nvenc failure falls back to software", func(t *testing.T) {
		var mu sync.Mutex
		var calls []string
		act := newActivity(func(_ context.Context, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			mu.Lock()
			calls = append(calls, joined)
			mu.Unlock()
			if strings.Contains(joined, "_nvenc") {
				return nil, fmt.Errorf("simulated nvenc failure")
			}
			outPath := args[len(args)-1]
			if err := os.WriteFile(outPath, []byte("encoded-chunk"), 0o644); err != nil {
				return nil, err
			}
			return []byte("ok"), nil
		}, enoughScratchGuard(cfg))

		out, err := act.EncodeChunk(context.Background(), input)
		if err != nil {
			t.Fatalf("EncodeChunk failed: %v", err)
		}
		if out.UsedNVENC {
			t.Fatal("UsedNVENC must be false after software fallback")
		}
		if out.Index != 2 || out.Quality != "720p" || out.DurationSec != 45 ||
			out.ChunkObjectKey != "vid_chunk/720p/chunk_0002.mp4" {
			t.Fatalf("unexpected EncodeChunkOutput: %+v", out)
		}
		mu.Lock()
		gotCalls := append([]string(nil), calls...)
		mu.Unlock()
		if len(gotCalls) != 2 {
			t.Fatalf("runner calls = %d, want 2 (nvenc + software fallback): %v", len(gotCalls), gotCalls)
		}
		if !strings.Contains(gotCalls[0], "h264_nvenc") {
			t.Fatalf("first attempt should use h264_nvenc: %s", gotCalls[0])
		}
		if !strings.Contains(gotCalls[1], "libx264") || strings.Contains(gotCalls[1], "_nvenc") {
			t.Fatalf("second attempt should use libx264: %s", gotCalls[1])
		}
		for _, call := range gotCalls {
			if !strings.Contains(call, "/raw-upload/raw/guest/vid_chunk.mp4") || !strings.Contains(call, "X-Amz-Signature") {
				t.Fatalf("chunk encode must use presigned GET URL: %s", call)
			}
		}
		data, ok := server.object("/tmp-chunks/vid_chunk/720p/chunk_0002.mp4")
		if !ok || string(data) != "encoded-chunk" {
			t.Fatalf("uploaded chunk mismatch: ok=%v data=%q", ok, string(data))
		}
		entries, readErr := os.ReadDir(cfg.WorkDir)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("scratch workdir must be cleaned up: entries=%v err=%v", entries, readErr)
		}
	})

	t.Run("nvenc success reports UsedNVENC true", func(t *testing.T) {
		calls := 0
		act := newActivity(func(_ context.Context, args ...string) ([]byte, error) {
			calls++
			if err := os.WriteFile(args[len(args)-1], []byte("nvenc-chunk"), 0o644); err != nil {
				return nil, err
			}
			return []byte("ok"), nil
		}, enoughScratchGuard(cfg))
		out, err := act.EncodeChunk(context.Background(), input)
		if err != nil {
			t.Fatalf("EncodeChunk failed: %v", err)
		}
		if !out.UsedNVENC {
			t.Fatal("UsedNVENC should be true when NVENC succeeds")
		}
		if calls != 1 {
			t.Fatalf("runner calls = %d, want 1", calls)
		}
	})

	t.Run("software mode never tries nvenc", func(t *testing.T) {
		var calls []string
		act := newActivity(func(_ context.Context, args ...string) ([]byte, error) {
			calls = append(calls, strings.Join(args, " "))
			if err := os.WriteFile(args[len(args)-1], []byte("software-chunk"), 0o644); err != nil {
				return nil, err
			}
			return []byte("ok"), nil
		}, enoughScratchGuard(cfg))
		softwareInput := input
		softwareInput.UseNVENC = false
		out, err := act.EncodeChunk(context.Background(), softwareInput)
		if err != nil {
			t.Fatalf("EncodeChunk failed: %v", err)
		}
		if out.UsedNVENC || len(calls) != 1 || strings.Contains(calls[0], "_nvenc") {
			t.Fatalf("software mode mismatch: out=%+v calls=%v", out, calls)
		}
	})

	t.Run("scratch pressure rejects before running ffmpeg", func(t *testing.T) {
		calls := 0
		act := newActivity(func(_ context.Context, args ...string) ([]byte, error) {
			calls++
			return nil, nil
		}, lowScratchGuard(cfg))
		_, err := act.EncodeChunk(context.Background(), input)
		if !IsScratchDiskPressureError(err) {
			t.Fatalf("expected ScratchDiskPressure error, got %v", err)
		}
		if calls != 0 {
			t.Fatalf("runner should not be called under disk pressure, calls=%d", calls)
		}
	})

	t.Run("both nvenc and software failures return error", func(t *testing.T) {
		act := newActivity(func(_ context.Context, args ...string) ([]byte, error) {
			return nil, fmt.Errorf("simulated encode failure")
		}, enoughScratchGuard(cfg))
		if _, err := act.EncodeChunk(context.Background(), input); err == nil {
			t.Fatal("expected error when both NVENC and software encoding fail")
		}
	})
}

func TestAssembleCMAF_NonHQPipeline(t *testing.T) {
	server := newPhaseCS3Server(t)
	server.seed("/raw-upload/raw/guest/vid_dist.mp4", []byte("raw-source-bytes"))
	for _, quality := range []string{"720p", "480p"} {
		server.seed(fmt.Sprintf("/tmp-chunks/vid_dist/%s/chunk_0000.mp4", quality), []byte("chunk0-"+quality))
		server.seed(fmt.Sprintf("/tmp-chunks/vid_dist/%s/chunk_0001.mp4", quality), []byte("chunk1-"+quality))
	}
	fakeVod, grpcAddr := startFakeVodGRPC(t)
	cfg := phaseCTestConfig(server.server.URL, grpcAddr, t.TempDir())

	var mu sync.Mutex
	var runCalls []string
	var concatFiles []string
	runner := &ffmpegRunner{cfg: cfg}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		mu.Lock()
		runCalls = append(runCalls, strings.Join(args, " "))
		mu.Unlock()
		outPath := args[len(args)-1]
		if strings.HasSuffix(outPath, ".jpg") {
			if err := os.WriteFile(outPath, []byte("jpg-bytes-"+filepath.Base(outPath)), 0o644); err != nil {
				return nil, err
			}
		}
		return []byte("ok"), nil
	}
	runner.runInDirFn = func(_ context.Context, workDir string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		quality := ""
		concatPath := ""
		for i, arg := range args {
			if arg == "-i" && i+1 < len(args) {
				concatPath = args[i+1]
			}
			if strings.HasSuffix(arg, "/index.m3u8") {
				quality = strings.TrimSuffix(arg, "/index.m3u8")
			}
		}
		if !strings.Contains(joined, "-f concat") || quality == "" || concatPath == "" {
			return nil, fmt.Errorf("unexpected concat args: %s", joined)
		}
		concatData, err := os.ReadFile(concatPath)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		concatFiles = append(concatFiles, string(concatData))
		mu.Unlock()
		dir := filepath.Join(workDir, filepath.FromSlash(quality))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte("#EXTM3U\n"+quality+"\n"), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "init.mp4"), []byte("init-"+quality), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "seg_000.m4s"), []byte("seg-"+quality), 0o644); err != nil {
			return nil, err
		}
		return []byte("ok"), nil
	}
	act := NewDistributedTranscodeActivitiesWithConfig(cfg)
	act.guard = enoughScratchGuard(cfg)
	act.runner = runner
	act.probeFn = func(_ context.Context, _ ...string) ([]byte, error) {
		return []byte(syntheticChunkTimingJSON), nil
	}

	rungs := []biz.DistributedRungSpec{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	chunks := []biz.EncodeChunkOutput{
		{Index: 1, Quality: "720p", ChunkObjectKey: "vid_dist/720p/chunk_0001.mp4"},
		{Index: 0, Quality: "480p", ChunkObjectKey: "vid_dist/480p/chunk_0000.mp4"},
		{Index: 0, Quality: "720p", ChunkObjectKey: "tmp-chunks/vid_dist/720p/chunk_0000.mp4"},
		{Index: 1, Quality: "480p", ChunkObjectKey: "vid_dist/480p/chunk_0001.mp4"},
	}
	err := act.AssembleCMAF(context.Background(), biz.AssembleCMAFInput{
		VideoID: "vid_dist", RawObjectKey: "raw/guest/vid_dist.mp4",
		DurationMs: 120000, Width: 1920, Height: 1080, Codec: "h264",
		Rungs: rungs, Chunks: chunks,
	})
	if err != nil {
		t.Fatalf("AssembleCMAF failed: %v", err)
	}

	for _, key := range []string{
		"/vod-media/vid_dist/720p/index.m3u8",
		"/vod-media/vid_dist/720p/init.mp4",
		"/vod-media/vid_dist/720p/seg_000.m4s",
		"/vod-media/vid_dist/480p/index.m3u8",
		"/vod-media/vid_dist/480p/init.mp4",
		"/vod-media/vid_dist/480p/seg_000.m4s",
		"/vod-media/vid_dist/cover.jpg",
		"/vod-media/vid_dist/sprite.jpg",
		"/vod-media/vid_dist/master.m3u8",
	} {
		if data, ok := server.object(key); !ok || len(data) == 0 {
			t.Fatalf("missing or empty uploaded object %s", key)
		}
	}
	masterBytes, _ := server.object("/vod-media/vid_dist/master.m3u8")
	master := string(masterBytes)
	for _, needle := range []string{
		"#EXTM3U",
		`NAME="720p"`, "720p/index.m3u8",
		`NAME="480p"`, "480p/index.m3u8",
	} {
		if !strings.Contains(master, needle) {
			t.Fatalf("master playlist missing %q:\n%s", needle, master)
		}
	}
	if strings.Index(master, "720p/index.m3u8") > strings.Index(master, "480p/index.m3u8") {
		t.Fatalf("master playlist not sorted high-to-low:\n%s", master)
	}

	mu.Lock()
	gotRunCalls := append([]string(nil), runCalls...)
	gotConcat := append([]string(nil), concatFiles...)
	mu.Unlock()
	if len(gotConcat) != 2 {
		t.Fatalf("concat runs = %d, want 2", len(gotConcat))
	}
	for _, content := range gotConcat {
		idx0 := strings.Index(content, "chunk_0000.mp4")
		idx1 := strings.Index(content, "chunk_0001.mp4")
		if idx0 < 0 || idx1 < 0 || idx0 > idx1 {
			t.Fatalf("chunks were not ordered by Index in concat list:\n%s", content)
		}
	}
	coverCalled := false
	spriteCalled := false
	for _, call := range gotRunCalls {
		if strings.Contains(call, "cover.jpg") {
			coverCalled = true
			if !strings.Contains(call, "-ss 10") || !strings.Contains(call, "/raw-upload/raw/guest/vid_dist.mp4") ||
				!strings.Contains(call, "X-Amz-Signature") {
				t.Fatalf("cover extraction must use presigned URL: %s", call)
			}
		}
		if strings.Contains(call, "sprite.jpg") {
			spriteCalled = true
			if !strings.Contains(call, "tile=10x6") || !strings.Contains(call, "/raw-upload/raw/guest/vid_dist.mp4") ||
				!strings.Contains(call, "X-Amz-Signature") {
				t.Fatalf("sprite extraction must use presigned URL: %s", call)
			}
		}
	}
	if !coverCalled || !spriteCalled {
		t.Fatalf("expected cover+sprite extraction calls, got %v", gotRunCalls)
	}

	fakeVod.mu.Lock()
	transcode := fakeVod.transcode
	audit := fakeVod.audit
	fakeVod.mu.Unlock()
	if transcode == nil || !transcode.GetSuccess() || transcode.GetVideoId() != "vid_dist" {
		t.Fatalf("unexpected UpdateTranscodeResult callback: %+v", transcode)
	}
	if audit != nil || len(transcode.GetProfiles()) != 2 {
		t.Fatalf("assemble must not hardcode auto-approval (audit=%+v) and must report profiles=%+v", audit, transcode.GetProfiles())
	}
	if transcode.GetHlsManifestPath() != "/vod-media/vid_dist/master.m3u8" {
		t.Fatalf("unexpected hls manifest path: %q", transcode.GetHlsManifestPath())
	}
	if tags := server.tags(); len(tags) != 1 {
		t.Fatalf("raw object tag requests = %v, want 1", tags)
	}
	entries, readErr := os.ReadDir(cfg.WorkDir)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("assemble workdir must be cleaned up: entries=%v err=%v", entries, readErr)
	}
}

func TestAssembleCMAF_HQMergeAndFailureSemantics(t *testing.T) {
	existingMaster := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		`#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,NAME="720p"`,
		"720p/index.m3u8",
		`#EXT-X-STREAM-INF:BANDWIDTH=1128000,RESOLUTION=854x480,NAME="480p"`,
		"480p/index.m3u8",
		"",
	}, "\n")

	newHQHarness := func(t *testing.T, failConcat bool) (*phaseCS3Server, *fakeVodService, VODPipelineConfig, *DistributedTranscodeActivities, *sync.Mutex, *[]string) {
		t.Helper()
		server := newPhaseCS3Server(t)
		server.seed("/vod-media/vid_hq/master.m3u8", []byte(existingMaster))
		server.seed("/tmp-chunks/vid_hq/1080p/chunk_0000.mp4", []byte("chunk-1080p"))
		server.seed("/tmp-chunks/vid_hq/1080p_hevc/chunk_0000.mp4", []byte("chunk-1080p-hevc"))
		fakeVod, grpcAddr := startFakeVodGRPC(t)
		cfg := phaseCTestConfig(server.server.URL, grpcAddr, t.TempDir())
		var mu sync.Mutex
		var runCalls []string
		runner := &ffmpegRunner{cfg: cfg}
		runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
			mu.Lock()
			runCalls = append(runCalls, strings.Join(args, " "))
			mu.Unlock()
			return nil, fmt.Errorf("HQ assembly must not extract cover/sprite")
		}
		runner.runInDirFn = func(_ context.Context, workDir string, args ...string) ([]byte, error) {
			quality := ""
			for _, arg := range args {
				if strings.HasSuffix(arg, "/index.m3u8") {
					quality = strings.TrimSuffix(arg, "/index.m3u8")
				}
			}
			if failConcat {
				return nil, fmt.Errorf("simulated concat failure")
			}
			dir := filepath.Join(workDir, filepath.FromSlash(quality))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte("#EXTM3U\n"+quality+"\n"), 0o644); err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(dir, "init.mp4"), []byte("init-"+quality), 0o644); err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(dir, "seg_000.m4s"), []byte("seg-"+quality), 0o644); err != nil {
				return nil, err
			}
			return []byte("ok"), nil
		}
		act := NewDistributedTranscodeActivitiesWithConfig(cfg)
		act.guard = enoughScratchGuard(cfg)
		act.runner = runner
		act.probeFn = func(_ context.Context, _ ...string) ([]byte, error) {
			return []byte(syntheticChunkTimingJSON), nil
		}
		return server, fakeVod, cfg, act, &mu, &runCalls
	}
	hqInput := func() biz.AssembleCMAFInput {
		return biz.AssembleCMAFInput{
			VideoID: "vid_hq", RawObjectKey: "raw/guest/vid_hq.mp4", Tier: "hq", EnableDRM: true,
			DurationMs: 120000, Width: 1920, Height: 1080, Codec: "h264",
			Rungs: []biz.DistributedRungSpec{
				{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, Codec: "h264", CopyVideo: true},
				{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: "h265"},
			},
			Chunks: []biz.EncodeChunkOutput{
				{Index: 0, Quality: "1080p", ChunkObjectKey: "vid_hq/1080p/chunk_0000.mp4"},
				{Index: 0, Quality: "1080p_hevc", ChunkObjectKey: "vid_hq/1080p_hevc/chunk_0000.mp4"},
			},
		}
	}

	t.Run("hq merges master without touching cover/sprite and skips moderation", func(t *testing.T) {
		server, fakeVod, cfg, act, mu, runCalls := newHQHarness(t, false)
		if err := act.AssembleCMAF(context.Background(), hqInput()); err != nil {
			t.Fatalf("HQ AssembleCMAF failed: %v", err)
		}
		mu.Lock()
		gotRunCalls := append([]string(nil), (*runCalls)...)
		mu.Unlock()
		if len(gotRunCalls) != 0 {
			t.Fatalf("HQ stage must not extract cover/sprite: %v", gotRunCalls)
		}
		for _, key := range []string{
			"/vod-media/vid_hq/1080p/index.m3u8",
			"/vod-media/vid_hq/1080p/init.mp4",
			"/vod-media/vid_hq/1080p/seg_000.m4s",
			"/vod-media/vid_hq/1080p_hevc/index.m3u8",
			"/vod-media/vid_hq/1080p_hevc/init.mp4",
			"/vod-media/vid_hq/1080p_hevc/seg_000.m4s",
		} {
			if data, ok := server.object(key); !ok || len(data) == 0 {
				t.Fatalf("missing or empty HQ uploaded object %s", key)
			}
		}
		for _, absent := range []string{"/vod-media/vid_hq/cover.jpg", "/vod-media/vid_hq/sprite.jpg"} {
			if _, ok := server.object(absent); ok {
				t.Fatalf("HQ stage must not upload %s", absent)
			}
		}
		masterBytes, _ := server.object("/vod-media/vid_hq/master.m3u8")
		master := string(masterBytes)
		for _, needle := range []string{
			`NAME="720p"`, "720p/index.m3u8",
			`NAME="480p"`, "480p/index.m3u8",
			`NAME="1080p",CODECS="avc1.640028"`, "1080p/index.m3u8",
			`NAME="1080p_hevc",CODECS="hvc1.1.6.L120.90"`, "1080p_hevc/index.m3u8",
		} {
			if !strings.Contains(master, needle) {
				t.Fatalf("merged HQ master missing %q:\n%s", needle, master)
			}
		}
		fakeVod.mu.Lock()
		transcode := fakeVod.transcode
		audit := fakeVod.audit
		fakeVod.mu.Unlock()
		if transcode == nil || !transcode.GetSuccess() || transcode.GetVideoId() != "vid_hq" {
			t.Fatalf("unexpected HQ UpdateTranscodeResult callback: %+v", transcode)
		}
		if len(transcode.GetProfiles()) != 2 {
			t.Fatalf("HQ callback profiles = %d, want 2: %+v", len(transcode.GetProfiles()), transcode.GetProfiles())
		}
		if audit != nil {
			t.Fatalf("HQ stage must not call ApplyModerationResult: %+v", audit)
		}
		if tags := server.tags(); len(tags) != 1 {
			t.Fatalf("HQ raw tag requests = %v, want 1", tags)
		}
		entries, readErr := os.ReadDir(cfg.WorkDir)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("HQ assemble workdir must be cleaned up: entries=%v err=%v", entries, readErr)
		}
	})

	t.Run("hq failure never reports FAILED", func(t *testing.T) {
		_, fakeVod, _, act, _, _ := newHQHarness(t, true)
		if err := act.AssembleCMAF(context.Background(), hqInput()); err == nil {
			t.Fatal("expected error when hq concat fails")
		}
		fakeVod.mu.Lock()
		transcode := fakeVod.transcode
		audit := fakeVod.audit
		fakeVod.mu.Unlock()
		if transcode != nil || audit != nil {
			t.Fatalf("hq failure must not report FAILED or moderation: transcode=%+v audit=%+v", transcode, audit)
		}
	})

	t.Run("scratch disk pressure does not report FAILED", func(t *testing.T) {
		_, fakeVod, cfg, act, _, _ := newHQHarness(t, false)
		act.guard = lowScratchGuard(cfg)
		nonHQ := hqInput()
		nonHQ.Tier = ""
		err := act.AssembleCMAF(context.Background(), nonHQ)
		if !IsScratchDiskPressureError(err) {
			t.Fatalf("expected ScratchDiskPressure error, got %v", err)
		}
		fakeVod.mu.Lock()
		transcode := fakeVod.transcode
		fakeVod.mu.Unlock()
		if transcode != nil {
			t.Fatalf("disk pressure must not report FAILED: %+v", transcode)
		}
	})
}

func TestSplitGOP(t *testing.T) {
	buildKeyframeCSV := func(duration float64) string {
		var b strings.Builder
		for pts := 0.0; pts < duration; pts += 6 {
			_, _ = fmt.Fprintf(&b, "%.6f,%d,K__\n", pts, int64(pts*100000))
			_, _ = fmt.Fprintf(&b, "%.6f,%d,__\n", pts+0.04, int64(pts*100000)+100)
		}
		return b.String()
	}

	t.Run("long large video is split at keyframe boundaries", func(t *testing.T) {
		server := newPhaseCS3Server(t)
		server.setHeadSize("/raw-upload/raw/guest/vid_long.mp4", 900<<20)
		cfg := phaseCTestConfig(server.server.URL, "", t.TempDir())
		var mu sync.Mutex
		var probeCalls []string
		act := NewDistributedTranscodeActivitiesWithConfig(cfg)
		act.guard = enoughScratchGuard(cfg)
		act.probeFn = func(_ context.Context, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			mu.Lock()
			probeCalls = append(probeCalls, joined)
			mu.Unlock()
			if !strings.Contains(joined, "/raw-upload/raw/guest/vid_long.mp4") || !strings.Contains(joined, "X-Amz-Signature") {
				t.Fatalf("probe must use presigned GET URL: %s", joined)
			}
			if strings.Contains(joined, "-show_packets") {
				return []byte(buildKeyframeCSV(960)), nil
			}
			return []byte("codec_name=h264\nwidth=1920\nheight=1080\nduration=960.000000\n"), nil
		}

		out, err := act.SplitGOP(context.Background(), biz.SplitGOPInput{
			VideoID: "vid_long", RawObjectKey: "raw/guest/vid_long.mp4",
		})
		if err != nil {
			t.Fatalf("SplitGOP failed: %v", err)
		}
		if out.DurationMs != 960000 || out.Width != 1920 || out.Height != 1080 || out.Codec != "h264" {
			t.Fatalf("unexpected SplitGOP metadata: %+v", out)
		}
		if !out.ShouldDistribute {
			t.Fatal("long large video should be distributed")
		}
		if len(out.Rungs) != 3 {
			t.Fatalf("rungs = %d, want 3: %+v", len(out.Rungs), out.Rungs)
		}
		if out.Rungs[0].Quality != "1080p" || out.Rungs[1].Quality != "720p" || out.Rungs[2].Quality != "480p" {
			t.Fatalf("unexpected rung ladder: %+v", out.Rungs)
		}
		if len(out.Chunks) < 2 || out.Chunks[0].StartSec != 0 {
			t.Fatalf("unexpected chunks: %+v", out.Chunks)
		}
		last := out.Chunks[len(out.Chunks)-1]
		if math.Abs(last.StartSec+last.DurationSec-960) > 1e-6 {
			t.Fatalf("chunks do not cover full duration: %+v", out.Chunks)
		}
		mu.Lock()
		calls := append([]string(nil), probeCalls...)
		mu.Unlock()
		if len(calls) != 2 {
			t.Fatalf("probe calls = %d, want 2", len(calls))
		}
		if !strings.Contains(calls[1], "-show_packets") ||
			!strings.Contains(calls[1], "packet=pts_time,pos,flags") ||
			!strings.Contains(calls[1], "csv=p=0") {
			t.Fatalf("keyframe probe args mismatch: %s", calls[1])
		}
		foundHead := false
		for _, req := range server.requestMethodsAndPaths() {
			if req == "HEAD /raw-upload/raw/guest/vid_long.mp4" {
				foundHead = true
			}
		}
		if !foundHead {
			t.Fatalf("SplitGOP must call HeadObjectSize: %v", server.requestMethodsAndPaths())
		}
	})

	t.Run("short small video skips distribution and degrades on keyframe probe error", func(t *testing.T) {
		server := newPhaseCS3Server(t)
		server.setHeadSize("/raw-upload/raw/guest/vid_short.mp4", 10<<20)
		cfg := phaseCTestConfig(server.server.URL, "", t.TempDir())
		act := NewDistributedTranscodeActivitiesWithConfig(cfg)
		act.guard = enoughScratchGuard(cfg)
		act.probeFn = func(_ context.Context, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-show_packets") {
				return nil, fmt.Errorf("simulated keyframe probe failure")
			}
			return []byte("codec_name=h264\nwidth=1280\nheight=720\nduration=60.000000\n"), nil
		}
		out, err := act.SplitGOP(context.Background(), biz.SplitGOPInput{
			VideoID: "vid_short", RawObjectKey: "raw/guest/vid_short.mp4",
		})
		if err != nil {
			t.Fatalf("SplitGOP should degrade gracefully on keyframe failure: %v", err)
		}
		if out.ShouldDistribute {
			t.Fatal("short small video should not use distributed transcode")
		}
		if len(out.Chunks) != 2 {
			t.Fatalf("degraded equal chunks = %d, want 2: %+v", len(out.Chunks), out.Chunks)
		}
		for _, chunk := range out.Chunks {
			if math.Abs(chunk.DurationSec-30) > 1e-6 {
				t.Fatalf("degraded chunk duration = %v, want 30", chunk.DurationSec)
			}
		}
		if len(out.Rungs) != 2 || out.Rungs[0].Quality != "720p" || out.Rungs[1].Quality != "480p" {
			t.Fatalf("unexpected short rungs: %+v", out.Rungs)
		}
	})

	t.Run("missing identifiers are rejected", func(t *testing.T) {
		act := NewDistributedTranscodeActivitiesWithConfig(VODPipelineConfig{})
		if _, err := act.SplitGOP(context.Background(), biz.SplitGOPInput{}); err == nil {
			t.Fatal("expected error for empty input")
		}
	})
}

func TestVodDistributedTranscodeWorkflow_LongVideoFanOutFanIn(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(biz.VodDistributedTranscodeWorkflow, workflow.RegisterOptions{
		Name: biz.VodDistributedTranscodeWorkflowName,
	})

	var mu sync.Mutex
	encodeCalls := 0
	assembleCalls := 0
	var assembleInput biz.AssembleCMAFInput

	env.RegisterActivityWithOptions(func(_ context.Context, input biz.SplitGOPInput) (biz.SplitGOPOutput, error) {
		if input.VideoID != "vid_long" || input.RawObjectKey != "raw/long.mp4" {
			return biz.SplitGOPOutput{}, fmt.Errorf("unexpected split input: %+v", input)
		}
		return biz.SplitGOPOutput{
			DurationMs: 900000,
			Width:      1920,
			Height:     1080,
			Codec:      "h264",
			Chunks: []biz.GOPChunkSpec{
				{Index: 0, StartSec: 0, DurationSec: 45},
				{Index: 1, StartSec: 45, DurationSec: 45},
				{Index: 2, StartSec: 90, DurationSec: 45},
			},
			Rungs: []biz.DistributedRungSpec{
				{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
				{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
			},
			ShouldDistribute: true,
		}, nil
	}, activity.RegisterOptions{Name: biz.SplitGOPActivityName})

	env.RegisterActivityWithOptions(func(_ context.Context, input biz.EncodeChunkInput) (biz.EncodeChunkOutput, error) {
		mu.Lock()
		encodeCalls++
		mu.Unlock()
		if !input.UseNVENC {
			return biz.EncodeChunkOutput{}, fmt.Errorf("expected UseNVENC=true to be propagated")
		}
		return biz.EncodeChunkOutput{
			Index:          input.Chunk.Index,
			Quality:        input.Rung.Quality,
			ChunkObjectKey: fmt.Sprintf("%s/%s/chunk_%04d.mp4", input.VideoID, input.Rung.Quality, input.Chunk.Index),
			DurationSec:    input.Chunk.DurationSec,
			UsedNVENC:      true,
		}, nil
	}, activity.RegisterOptions{Name: biz.EncodeChunkActivityName})

	env.RegisterActivityWithOptions(func(_ context.Context, input biz.AssembleCMAFInput) error {
		mu.Lock()
		assembleCalls++
		assembleInput = input
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.AssembleCMAFActivityName})

	env.ExecuteWorkflow(biz.VodDistributedTranscodeWorkflowName, biz.VodTranscodeInput{
		VideoID:          "vid_long",
		RawObjectKey:     "raw/long.mp4",
		UseNVENC:         true,
		MaxConcurrency:   3,
		ForceDistributed: true,
	})
	if !env.IsWorkflowCompleted() {
		t.Fatal("distributed workflow did not complete")
	}
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("distributed workflow failed: %v", err)
	}
	mu.Lock()
	gotEncodeCalls := encodeCalls
	gotAssembleCalls := assembleCalls
	gotAssembleInput := assembleInput
	mu.Unlock()
	if gotEncodeCalls != 6 {
		t.Fatalf("EncodeChunk calls = %d, want 6 (2 rungs x 3 chunks)", gotEncodeCalls)
	}
	if gotAssembleCalls != 1 {
		t.Fatalf("AssembleCMAF calls = %d, want 1", gotAssembleCalls)
	}
	if gotAssembleInput.VideoID != "vid_long" || gotAssembleInput.DurationMs != 900000 ||
		len(gotAssembleInput.Rungs) != 2 || len(gotAssembleInput.Chunks) != 6 {
		t.Fatalf("unexpected assemble input: %+v", gotAssembleInput)
	}
	// Outputs must be sorted deterministically by quality then chunk index.
	for i := 1; i < len(gotAssembleInput.Chunks); i++ {
		prev, cur := gotAssembleInput.Chunks[i-1], gotAssembleInput.Chunks[i]
		if prev.Quality > cur.Quality || (prev.Quality == cur.Quality && prev.Index >= cur.Index) {
			t.Fatalf("assemble chunks not sorted: %+v", gotAssembleInput.Chunks)
		}
	}
}

func TestVodDistributedTranscodeWorkflow_ShortVideoFallback(t *testing.T) {
	t.Run("legacy transcode fallback", func(t *testing.T) {
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(biz.VodDistributedTranscodeWorkflow, workflow.RegisterOptions{
			Name: biz.VodDistributedTranscodeWorkflowName,
		})
		legacyCalls := 0
		var legacyInput biz.VodTranscodeInput
		encodeCalls := 0
		assembleCalls := 0
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.SplitGOPInput) (biz.SplitGOPOutput, error) {
			return biz.SplitGOPOutput{DurationMs: 60000, Width: 1280, Height: 720, Codec: "h264", ShouldDistribute: false}, nil
		}, activity.RegisterOptions{Name: biz.SplitGOPActivityName})
		env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeInput) error {
			legacyCalls++
			legacyInput = input
			return nil
		}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.EncodeChunkInput) (biz.EncodeChunkOutput, error) {
			encodeCalls++
			return biz.EncodeChunkOutput{}, nil
		}, activity.RegisterOptions{Name: biz.EncodeChunkActivityName})
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.AssembleCMAFInput) error {
			assembleCalls++
			return nil
		}, activity.RegisterOptions{Name: biz.AssembleCMAFActivityName})

		env.ExecuteWorkflow(biz.VodDistributedTranscodeWorkflowName, biz.VodTranscodeInput{
			VideoID: "vid_short", RawObjectKey: "raw/short.mp4",
		})
		if !env.IsWorkflowCompleted() {
			t.Fatal("fallback workflow did not complete")
		}
		if err := env.GetWorkflowError(); err != nil {
			t.Fatalf("fallback workflow failed: %v", err)
		}
		if legacyCalls != 1 || legacyInput.VideoID != "vid_short" {
			t.Fatalf("legacy fallback mismatch: calls=%d input=%+v", legacyCalls, legacyInput)
		}
		if encodeCalls != 0 || assembleCalls != 0 {
			t.Fatalf("fallback must not fan out: encode=%d assemble=%d", encodeCalls, assembleCalls)
		}
	})

	t.Run("hq tier fallback uses heat upgrade activity", func(t *testing.T) {
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(biz.VodDistributedTranscodeWorkflow, workflow.RegisterOptions{
			Name: biz.VodDistributedTranscodeWorkflowName,
		})
		heatCalls := 0
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.SplitGOPInput) (biz.SplitGOPOutput, error) {
			return biz.SplitGOPOutput{ShouldDistribute: false}, nil
		}, activity.RegisterOptions{Name: biz.SplitGOPActivityName})
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
			return nil
		}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
			heatCalls++
			return nil
		}, activity.RegisterOptions{Name: biz.VodHeatUpgradeActivityName})

		env.ExecuteWorkflow(biz.VodDistributedTranscodeWorkflowName, biz.VodTranscodeInput{
			VideoID: "vid_hq_short", RawObjectKey: "raw/hq.mp4", Tier: "hq",
		})
		if !env.IsWorkflowCompleted() {
			t.Fatal("hq fallback workflow did not complete")
		}
		if err := env.GetWorkflowError(); err != nil {
			t.Fatalf("hq fallback workflow failed: %v", err)
		}
		if heatCalls != 1 {
			t.Fatalf("heat upgrade fallback calls = %d, want 1", heatCalls)
		}
	})
}

func TestVodDistributedTranscodeWorkflow_ChunkFailurePropagation(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(biz.VodDistributedTranscodeWorkflow, workflow.RegisterOptions{
		Name: biz.VodDistributedTranscodeWorkflowName,
	})
	assembleCalls := 0
	var mu sync.Mutex
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.SplitGOPInput) (biz.SplitGOPOutput, error) {
		return biz.SplitGOPOutput{
			DurationMs: 120000, Width: 1280, Height: 720, Codec: "h264",
			Chunks: []biz.GOPChunkSpec{
				{Index: 0, StartSec: 0, DurationSec: 45},
				{Index: 1, StartSec: 45, DurationSec: 45},
			},
			Rungs: []biz.DistributedRungSpec{
				{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
			},
			ShouldDistribute: true,
		}, nil
	}, activity.RegisterOptions{Name: biz.SplitGOPActivityName})
	env.RegisterActivityWithOptions(func(_ context.Context, input biz.EncodeChunkInput) (biz.EncodeChunkOutput, error) {
		if input.Chunk.Index == 1 {
			return biz.EncodeChunkOutput{}, temporal.NewNonRetryableApplicationError(
				"simulated chunk 1 encode failure", "ChunkEncodeFailed", nil)
		}
		return biz.EncodeChunkOutput{
			Index: input.Chunk.Index, Quality: input.Rung.Quality,
			ChunkObjectKey: "vid_fail/720p/chunk_0000.mp4", DurationSec: input.Chunk.DurationSec,
		}, nil
	}, activity.RegisterOptions{Name: biz.EncodeChunkActivityName})
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.AssembleCMAFInput) error {
		mu.Lock()
		assembleCalls++
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.AssembleCMAFActivityName})

	env.ExecuteWorkflow(biz.VodDistributedTranscodeWorkflowName, biz.VodTranscodeInput{
		VideoID: "vid_fail", RawObjectKey: "raw/fail.mp4", MaxConcurrency: 2,
	})
	if !env.IsWorkflowCompleted() {
		t.Fatal("failure workflow did not complete")
	}
	err := env.GetWorkflowError()
	if err == nil || !strings.Contains(err.Error(), "encode chunk") ||
		!strings.Contains(err.Error(), "simulated chunk 1 encode failure") {
		t.Fatalf("expected chunk failure propagation, got %v", err)
	}
	mu.Lock()
	gotAssembleCalls := assembleCalls
	mu.Unlock()
	if gotAssembleCalls != 0 {
		t.Fatalf("AssembleCMAF must not run after chunk failure, calls=%d", gotAssembleCalls)
	}
}
