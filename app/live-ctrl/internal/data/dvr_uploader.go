package data

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

const (
	defaultDVRUploadTimeout = 2 * time.Minute
	dvrContainerHTMLPrefix  = "/usr/local/srs/objs/nginx/html/"
	dvrRelativeHTMLPrefix   = "./objs/nginx/html/"
	dvrShortHTMLPrefix      = "objs/nginx/html/"
)

// DVRFileUploader uploads verified local/shared-volume DVR recording files to
// the presigned MinIO URLs issued by media-vod.
type DVRFileUploader interface {
	UploadSingle(ctx context.Context, uploadURL, localPath string, sizeBytes int64) error
	UploadMultipart(ctx context.Context, client vodv1.VodServiceClient, ownerUID string, sess *vodv1.CreateUploadSessionResponse, localPath string, sizeBytes int64) ([]*vodv1.UploadedPart, error)
}

// PresignedHTTPDVRUploader streams DVR recordings via HTTP PUT to MinIO
// presigned single-shot or multipart URLs.
type PresignedHTTPDVRUploader struct {
	Client *http.Client
}

// NewPresignedHTTPDVRUploader constructs an HTTP uploader with a bounded timeout.
func NewPresignedHTTPDVRUploader(client *http.Client) *PresignedHTTPDVRUploader {
	if client == nil {
		client = &http.Client{Timeout: defaultDVRUploadTimeout}
	}
	return &PresignedHTTPDVRUploader{Client: client}
}

func (u *PresignedHTTPDVRUploader) httpClient() *http.Client {
	if u != nil && u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: defaultDVRUploadTimeout}
}

// UploadSingle streams localPath to uploadURL via HTTP PUT.
func (u *PresignedHTTPDVRUploader) UploadSingle(ctx context.Context, uploadURL, localPath string, sizeBytes int64) error {
	if strings.TrimSpace(uploadURL) == "" {
		return fmt.Errorf("live dvr upload: empty presigned upload_url")
	}
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("live dvr upload: open %s: %w", localPath, err)
	}
	defer func() { _ = f.Close() }()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, f)
	if err != nil {
		return fmt.Errorf("live dvr upload: build put request: %w", err)
	}
	req.ContentLength = sizeBytes
	req.Header.Set("Content-Type", "video/mp4")

	resp, err := u.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("live dvr upload: put object: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("live dvr upload: put status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// UploadMultipart signs and uploads every part sequentially with ETag tracking.
func (u *PresignedHTTPDVRUploader) UploadMultipart(
	ctx context.Context,
	client vodv1.VodServiceClient,
	ownerUID string,
	sess *vodv1.CreateUploadSessionResponse,
	localPath string,
	sizeBytes int64,
) ([]*vodv1.UploadedPart, error) {
	partSize := sess.GetPartSizeBytes()
	totalParts := int(sess.GetTotalParts())
	if partSize <= 0 || totalParts <= 0 || strings.TrimSpace(sess.GetUploadId()) == "" {
		return nil, fmt.Errorf("live dvr multipart: invalid session metadata")
	}
	partNumbers := make([]int32, 0, totalParts)
	for i := 1; i <= totalParts; i++ {
		partNumbers = append(partNumbers, int32(i))
	}
	signed, err := client.SignUploadParts(ctx, &vodv1.SignUploadPartsRequest{
		VideoId:     sess.GetVideoId(),
		OwnerUid:    ownerUID,
		UploadId:    sess.GetUploadId(),
		PartNumbers: partNumbers,
	})
	if err != nil {
		return nil, fmt.Errorf("live dvr multipart: sign parts: %w", err)
	}
	urlByPart := make(map[int32]string, len(signed.GetParts()))
	for _, p := range signed.GetParts() {
		urlByPart[p.GetPartNumber()] = p.GetUploadUrl()
	}

	f, err := os.Open(localPath)
	if err != nil {
		return nil, fmt.Errorf("live dvr multipart: open %s: %w", localPath, err)
	}
	defer func() { _ = f.Close() }()

	parts := make([]*vodv1.UploadedPart, 0, totalParts)
	for i := 1; i <= totalParts; i++ {
		partNo := int32(i)
		partURL := strings.TrimSpace(urlByPart[partNo])
		if partURL == "" {
			return nil, fmt.Errorf("live dvr multipart: missing presigned url for part %d", partNo)
		}
		offset := int64(i-1) * partSize
		length := partSize
		if offset+length > sizeBytes {
			length = sizeBytes - offset
		}
		buf := make([]byte, length)
		if _, err := io.ReadFull(io.NewSectionReader(f, offset, length), buf); err != nil {
			return nil, fmt.Errorf("live dvr multipart: read part %d: %w", partNo, err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, partURL, bytes.NewReader(buf))
		if err != nil {
			return nil, fmt.Errorf("live dvr multipart: build part %d request: %w", partNo, err)
		}
		req.ContentLength = length
		resp, err := u.httpClient().Do(req)
		if err != nil {
			return nil, fmt.Errorf("live dvr multipart: upload part %d: %w", partNo, err)
		}
		etag := strings.Trim(resp.Header.Get("ETag"), `"`)
		status := resp.StatusCode
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("live dvr multipart: part %d status %d: %s", partNo, status, strings.TrimSpace(string(body)))
		}
		parts = append(parts, &vodv1.UploadedPart{
			PartNumber: partNo,
			Etag:       etag,
			SizeBytes:  length,
		})
	}
	return parts, nil
}

// ResolveDVRFilePath maps an SRS webhook DVR path onto an accessible local or
// shared-volume path under dvrRoot while blocking path traversal escapes.
func ResolveDVRFilePath(dvrRoot, rawPath string) (string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", fmt.Errorf("live dvr: empty file path")
	}
	dvrRoot = strings.TrimSpace(dvrRoot)
	if dvrRoot == "" {
		return filepath.Clean(rawPath), nil
	}
	absRoot, err := filepath.Abs(dvrRoot)
	if err != nil {
		return "", fmt.Errorf("live dvr: resolve root %q: %w", dvrRoot, err)
	}
	normalized := strings.ReplaceAll(rawPath, `\`, "/")
	rel := normalized
	switch {
	case strings.HasPrefix(normalized, dvrContainerHTMLPrefix):
		rel = strings.TrimPrefix(normalized, dvrContainerHTMLPrefix)
	case strings.HasPrefix(normalized, dvrRelativeHTMLPrefix):
		rel = strings.TrimPrefix(normalized, dvrRelativeHTMLPrefix)
	case strings.HasPrefix(normalized, dvrShortHTMLPrefix):
		rel = strings.TrimPrefix(normalized, dvrShortHTMLPrefix)
	default:
		if filepath.IsAbs(rawPath) {
			cleanAbs, err := filepath.Abs(rawPath)
			if err != nil {
				return "", fmt.Errorf("live dvr: resolve path %q: %w", rawPath, err)
			}
			relCheck, err := filepath.Rel(absRoot, cleanAbs)
			if err == nil && relCheck != ".." && !strings.HasPrefix(relCheck, ".."+string(os.PathSeparator)) {
				return cleanAbs, nil
			}
			rel = strings.TrimLeft(normalized, "/")
		}
	}
	joined := filepath.Join(absRoot, filepath.FromSlash(rel))
	relCheck, err := filepath.Rel(absRoot, joined)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("live dvr: path %q escapes dvr root %q", rawPath, dvrRoot)
	}
	return joined, nil
}

// VerifyAndHashDVRFile verifies the recording exists, is non-empty, and returns
// its exact byte size and SHA-256 hex digest.
func VerifyAndHashDVRFile(path string) (sizeBytes int64, sha256Hex string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, "", fmt.Errorf("live dvr: stat %s: %w", path, err)
	}
	if info.IsDir() {
		return 0, "", fmt.Errorf("live dvr: %s is a directory", path)
	}
	if info.Size() <= 0 {
		return 0, "", fmt.Errorf("live dvr: %s is empty (0 bytes)", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", fmt.Errorf("live dvr: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	written, err := io.Copy(h, f)
	if err != nil {
		return 0, "", fmt.Errorf("live dvr: hash %s: %w", path, err)
	}
	if written <= 0 {
		return 0, "", fmt.Errorf("live dvr: %s produced 0 hashed bytes", path)
	}
	return written, hex.EncodeToString(h.Sum(nil)), nil
}
