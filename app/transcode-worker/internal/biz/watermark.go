package biz

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"os"
	"strings"
	"sync"
)

const (
	// ForensicTagVersion is the binary version prefix of encoded forensic tags.
	ForensicTagVersion byte = 1

	// DefaultForensicBatchID is used by the transcode pipeline when only a
	// watermark seed is supplied (no explicit batch identifier is available).
	DefaultForensicBatchID = "transcode"

	forensicTraceIDSize  = 8
	forensicLengthSize   = 4
	forensicChecksumSize = 4
)

// BlindWatermarkPayload is the traceable payload embedded into a blind
// watermark tag. The 64-bit TraceID is a deterministic FNV-1a fingerprint of
// (Seed, BatchID); Seed and BatchID are stored alongside it so a verified tag
// can recover the original attribution source.
type BlindWatermarkPayload struct {
	Version  byte
	TraceID  uint64
	Seed     string
	BatchID  string
	Checksum uint32
}

func computeForensicTraceID(seed, batchID string) uint64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(seed))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(batchID))
	return hash.Sum64()
}

func encodeForensicPayloadBody(payload BlindWatermarkPayload) []byte {
	seedBytes := []byte(payload.Seed)
	batchBytes := []byte(payload.BatchID)
	body := make([]byte, 0,
		1+forensicTraceIDSize+forensicLengthSize+len(seedBytes)+
			forensicLengthSize+len(batchBytes))
	body = append(body, payload.Version)
	var traceBuf [forensicTraceIDSize]byte
	binary.BigEndian.PutUint64(traceBuf[:], payload.TraceID)
	body = append(body, traceBuf[:]...)
	var lenBuf [forensicLengthSize]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(seedBytes)))
	body = append(body, lenBuf[:]...)
	body = append(body, seedBytes...)
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(batchBytes)))
	body = append(body, lenBuf[:]...)
	body = append(body, batchBytes...)
	return body
}

// EncodeForensicTag encodes seed and batchID into a lowercase hex forensic tag
// protected by a CRC32 (IEEE) checksum. The tag is deterministic for the same
// inputs and safe to embed in FFmpeg drawtext filters and MP4 metadata.
func EncodeForensicTag(seed, batchID string) string {
	payload := BlindWatermarkPayload{
		Version: ForensicTagVersion,
		TraceID: computeForensicTraceID(seed, batchID),
		Seed:    seed,
		BatchID: batchID,
	}
	body := encodeForensicPayloadBody(payload)
	payload.Checksum = crc32.ChecksumIEEE(body)
	var checksumBuf [forensicChecksumSize]byte
	binary.BigEndian.PutUint32(checksumBuf[:], payload.Checksum)
	body = append(body, checksumBuf[:]...)
	return hex.EncodeToString(body)
}

// DecodeBlindWatermarkPayload validates the tag checksum and returns the
// decoded payload. Tampered, truncated, or malformed tags return ok=false.
func DecodeBlindWatermarkPayload(tag string) (BlindWatermarkPayload, bool) {
	var empty BlindWatermarkPayload
	trimmed := strings.TrimSpace(tag)
	if trimmed == "" || len(trimmed)%2 != 0 {
		return empty, false
	}
	body, err := hex.DecodeString(trimmed)
	if err != nil {
		return empty, false
	}
	minSize := 1 + forensicTraceIDSize + forensicLengthSize +
		forensicLengthSize + forensicChecksumSize
	if len(body) < minSize {
		return empty, false
	}
	if body[0] != ForensicTagVersion {
		return empty, false
	}
	data := body[:len(body)-forensicChecksumSize]
	expectedChecksum := binary.BigEndian.Uint32(body[len(body)-forensicChecksumSize:])
	if crc32.ChecksumIEEE(data) != expectedChecksum {
		return empty, false
	}

	offset := 1
	traceID := binary.BigEndian.Uint64(data[offset : offset+forensicTraceIDSize])
	offset += forensicTraceIDSize

	seedLen := int(binary.BigEndian.Uint32(data[offset : offset+forensicLengthSize]))
	offset += forensicLengthSize
	if seedLen < 0 || seedLen > len(data)-offset-forensicLengthSize {
		return empty, false
	}
	seed := string(data[offset : offset+seedLen])
	offset += seedLen

	batchLen := int(binary.BigEndian.Uint32(data[offset : offset+forensicLengthSize]))
	offset += forensicLengthSize
	if batchLen < 0 || batchLen != len(data)-offset {
		return empty, false
	}
	batchID := string(data[offset : offset+batchLen])

	if computeForensicTraceID(seed, batchID) != traceID {
		return empty, false
	}
	return BlindWatermarkPayload{
		Version:  body[0],
		TraceID:  traceID,
		Seed:     seed,
		BatchID:  batchID,
		Checksum: expectedChecksum,
	}, true
}

// VerifyForensicTag verifies the CRC32 checksum and 64-bit trace fingerprint of
// a tag, returning the recovered seed and batchID when the tag is intact.
func VerifyForensicTag(tag string) (seed, batchID string, ok bool) {
	payload, valid := DecodeBlindWatermarkPayload(tag)
	if !valid {
		return "", "", false
	}
	return payload.Seed, payload.BatchID, true
}

var (
	fontFileOnce sync.Once
	fontFilePath string
)

func findDrawtextFontFile() string {
	fontFileOnce.Do(func() {
		candidates := []string{
			`C:\Windows\Fonts\arial.ttf`,
			`C:\Windows\Fonts\segoeui.ttf`,
			`/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf`,
			`/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf`,
			`/usr/share/fonts/truetype/noto/NotoSans-Regular.ttf`,
			`/System/Library/Fonts/Supplemental/Arial.ttf`,
		}
		for _, candidate := range candidates {
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				fontFilePath = candidate
				return
			}
		}
	})
	return fontFilePath
}

var drawtextEscaper = strings.NewReplacer(
	`\`, `\\`,
	`'`, `\'`,
	`:`, `\:`,
	`%`, `\%`,
)

func escapeFFmpegFilterPath(path string) string {
	path = strings.ReplaceAll(path, `\`, `/`)
	return strings.NewReplacer(`:`, `\:`, `'`, `\'`).Replace(path)
}

// BuildBlindWatermarkFilter builds a low-visibility FFmpeg video filter chain
// that burns the forensic tag into two corners at very low opacity. An explicit
// font file is used when available so drawtext also works on environments
// without a system fontconfig configuration. The tag is also written to MP4
// metadata by BuildTranscodeArgs for deterministic ffprobe extraction.
func BuildBlindWatermarkFilter(tag string) string {
	cleanTag := strings.TrimSpace(tag)
	if cleanTag == "" {
		return ""
	}
	safeTag := drawtextEscaper.Replace(cleanTag)
	fontOption := ""
	if fontPath := findDrawtextFontFile(); fontPath != "" {
		fontOption = fmt.Sprintf("fontfile='%s':", escapeFFmpegFilterPath(fontPath))
	}
	primary := fmt.Sprintf(
		"drawtext=%stext='%s':x=8:y=8:fontsize=10:fontcolor=white@0.04",
		fontOption, safeTag,
	)
	secondary := fmt.Sprintf(
		"drawtext=%stext='%s':x=w-tw-8:y=h-th-8:fontsize=8:fontcolor=black@0.03",
		fontOption, safeTag,
	)
	return primary + "," + secondary
}
