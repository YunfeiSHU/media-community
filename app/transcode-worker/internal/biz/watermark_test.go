package biz_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/app/transcode-worker/internal/data"
)

func TestEncodeAndVerifyForensicTag(t *testing.T) {
	seed := "seed-tenant-001"
	batchID := "batch-2026-03-01"

	tag := biz.EncodeForensicTag(seed, batchID)
	if tag == "" {
		t.Fatal("expected non-empty forensic tag")
	}
	if tag != strings.ToLower(tag) {
		t.Fatalf("expected lowercase hex tag, got %q", tag)
	}
	if len(tag)%2 != 0 {
		t.Fatalf("expected even-length hex tag, got %q", tag)
	}
	if tag != biz.EncodeForensicTag(seed, batchID) {
		t.Fatal("EncodeForensicTag must be deterministic")
	}
	if tag == biz.EncodeForensicTag(seed, "other-batch") {
		t.Fatal("different batchID must produce a different tag")
	}
	if tag == biz.EncodeForensicTag("other-seed", batchID) {
		t.Fatal("different seed must produce a different tag")
	}

	gotSeed, gotBatch, ok := biz.VerifyForensicTag(tag)
	if !ok {
		t.Fatalf("VerifyForensicTag rejected valid tag %q", tag)
	}
	if gotSeed != seed || gotBatch != batchID {
		t.Fatalf("roundtrip mismatch: seed=%q batch=%q", gotSeed, gotBatch)
	}

	payload, ok := biz.DecodeBlindWatermarkPayload(tag)
	if !ok {
		t.Fatal("DecodeBlindWatermarkPayload rejected valid tag")
	}
	if payload.Version != biz.ForensicTagVersion {
		t.Fatalf("unexpected tag version %d", payload.Version)
	}
	if payload.TraceID == 0 {
		t.Fatal("expected non-zero 64-bit trace ID")
	}
	if payload.Checksum == 0 {
		t.Fatal("expected non-zero CRC32 checksum")
	}

	upperSeed, upperBatch, ok := biz.VerifyForensicTag(strings.ToUpper(tag))
	if !ok || upperSeed != seed || upperBatch != batchID {
		t.Fatalf("uppercase hex tag should still verify, ok=%v seed=%q batch=%q", ok, upperSeed, upperBatch)
	}

	emptySeedTag := biz.EncodeForensicTag("", "")
	emptySeed, emptyBatch, ok := biz.VerifyForensicTag(emptySeedTag)
	if !ok || emptySeed != "" || emptyBatch != "" {
		t.Fatalf("empty seed/batch roundtrip failed: ok=%v seed=%q batch=%q", ok, emptySeed, emptyBatch)
	}

	unicodeTag := biz.EncodeForensicTag("种子-用户", "批次-一")
	unicodeSeed, unicodeBatch, ok := biz.VerifyForensicTag(unicodeTag)
	if !ok || unicodeSeed != "种子-用户" || unicodeBatch != "批次-一" {
		t.Fatalf("unicode roundtrip failed: ok=%v seed=%q batch=%q", ok, unicodeSeed, unicodeBatch)
	}
}

func TestVerifyForensicTagDetectsTampering(t *testing.T) {
	tag := biz.EncodeForensicTag("seed-tamper", "batch-tamper")

	for i := range len(tag) {
		replacement := byte('0')
		if tag[i] == '0' {
			replacement = '1'
		}
		tampered := tag[:i] + string(replacement) + tag[i+1:]
		if _, _, ok := biz.VerifyForensicTag(tampered); ok {
			t.Fatalf("tampered tag at index %d unexpectedly verified: %q", i, tampered)
		}
	}

	invalidTags := []string{
		"",
		"not-hex",
		tag[:len(tag)-1],
		tag + "00",
		"00" + tag,
		"02" + tag[2:],
		strings.Repeat("00", 64),
	}
	for _, candidate := range invalidTags {
		if _, _, ok := biz.VerifyForensicTag(candidate); ok {
			t.Fatalf("invalid/tampered tag unexpectedly verified: %q", candidate)
		}
	}

	checksumTampered := tag[:len(tag)-8] + "00000000"
	if checksumTampered == tag {
		checksumTampered = tag[:len(tag)-8] + "ffffffff"
	}
	if _, _, ok := biz.VerifyForensicTag(checksumTampered); ok {
		t.Fatalf("checksum-tampered tag unexpectedly verified: %q", checksumTampered)
	}
}

func TestBuildBlindWatermarkFilter(t *testing.T) {
	if got := biz.BuildBlindWatermarkFilter("   "); got != "" {
		t.Fatalf("expected empty filter for blank tag, got %q", got)
	}

	tag := biz.EncodeForensicTag("seed-filter", "batch-filter")
	filter := biz.BuildBlindWatermarkFilter(tag)
	if filter == "" {
		t.Fatal("expected non-empty blind watermark filter")
	}
	if !strings.Contains(filter, "drawtext=") {
		t.Fatalf("expected drawtext filter, got %q", filter)
	}
	if strings.Count(filter, "text='"+tag+"'") != 2 {
		t.Fatalf("expected forensic tag embedded twice in filter chain, got %q", filter)
	}
	if !strings.Contains(filter, "fontcolor=white@0.04") ||
		!strings.Contains(filter, "fontcolor=black@0.03") {
		t.Fatalf("expected low-visibility alpha values in filter, got %q", filter)
	}
	if !strings.Contains(filter, ",") {
		t.Fatalf("expected a filter chain, got %q", filter)
	}

	escaped := biz.BuildBlindWatermarkFilter(`ab:cd'ef`)
	if !strings.Contains(escaped, `text='ab\:cd\'ef'`) {
		t.Fatalf("expected drawtext special chars escaped, got %q", escaped)
	}
}

func TestBuildTranscodeArgs_BlindWatermarkMetadata(t *testing.T) {
	spec := biz.ProfileSpec{
		Quality:     "360p",
		Width:       640,
		Height:      360,
		BitrateKbps: 800,
		Codec:       commonv1.VideoCodec_VIDEO_CODEC_H264,
	}
	seed := "seed-args-001"
	args := data.BuildTranscodeArgs("in.mp4", "out.mp4", spec, seed)
	joined := strings.Join(args, " ")

	tag := biz.EncodeForensicTag(seed, biz.DefaultForensicBatchID)
	commentArg := "comment=wm:" + tag
	metadataIndex := -1
	for i, arg := range args {
		if arg == "-metadata" {
			metadataIndex = i
			break
		}
	}
	if metadataIndex < 0 || metadataIndex+1 >= len(args) {
		t.Fatalf("expected -metadata comment argument, got args: %s", joined)
	}
	if args[metadataIndex+1] != commentArg {
		t.Fatalf("unexpected metadata comment: got %q want %q", args[metadataIndex+1], commentArg)
	}
	if !strings.Contains(joined, "drawtext=") || !strings.Contains(joined, "text='"+tag+"'") {
		t.Fatalf("expected encoded forensic tag in video filter: %s", joined)
	}
	gotSeed, gotBatch, ok := biz.VerifyForensicTag(tag)
	if !ok || gotSeed != seed || gotBatch != biz.DefaultForensicBatchID {
		t.Fatalf("metadata tag failed verification: ok=%v seed=%q batch=%q", ok, gotSeed, gotBatch)
	}

	argsNoWatermark := data.BuildTranscodeArgs("in.mp4", "out.mp4", spec, "")
	for _, arg := range argsNoWatermark {
		if arg == "-metadata" || strings.Contains(arg, "comment=wm:") {
			t.Fatalf("unexpected watermark metadata without seed: %v", argsNoWatermark)
		}
	}
}

func TestRealFFmpegBlindWatermarkMetadataRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	tmp := t.TempDir()
	rawMP4 := filepath.Join(tmp, "source.mp4")
	genCmd := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=320x180:rate=12",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", rawMP4,
	)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("synthesize source clip failed: %v: %s", err, string(out))
	}

	outMP4 := filepath.Join(tmp, "watermarked.mp4")
	seed := "seed-real-ffmpeg-001"
	spec := biz.ProfileSpec{
		Quality:     "360p",
		Width:       320,
		Height:      180,
		BitrateKbps: 300,
		Codec:       commonv1.VideoCodec_VIDEO_CODEC_H264,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	runner := data.NewExecMediaRunner()
	if err := runner.TranscodeProfile(ctx, rawMP4, outMP4, spec, seed); err != nil {
		t.Fatalf("ffmpeg blind watermark transcode failed: %v", err)
	}
	st, err := os.Stat(outMP4)
	if err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty watermarked output, stat=%v err=%v", st, err)
	}

	probeCmd := exec.CommandContext(ctx, "ffprobe",
		"-v", "error", "-print_format", "json", "-show_format", outMP4,
	)
	probeOut, err := probeCmd.Output()
	if err != nil {
		t.Fatalf("ffprobe failed: %v", err)
	}
	var parsed struct {
		Format struct {
			Tags map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(probeOut, &parsed); err != nil {
		t.Fatalf("parse ffprobe json: %v: %s", err, string(probeOut))
	}
	comment := parsed.Format.Tags["comment"]
	if !strings.HasPrefix(comment, "wm:") {
		t.Fatalf("expected wm: metadata comment, got %q (tags=%v)", comment, parsed.Format.Tags)
	}
	tag := strings.TrimPrefix(comment, "wm:")
	gotSeed, gotBatch, ok := biz.VerifyForensicTag(tag)
	if !ok {
		t.Fatalf("ffprobe-extracted tag failed verification: %q", tag)
	}
	if gotSeed != seed || gotBatch != biz.DefaultForensicBatchID {
		t.Fatalf("unexpected extracted attribution: seed=%q batch=%q", gotSeed, gotBatch)
	}
}
