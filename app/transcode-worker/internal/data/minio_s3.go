package data

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// VODPipelineConfig configures the real MinIO + FFmpeg transcode activity.
type VODPipelineConfig struct {
	Endpoint        string
	AccessKey       string
	SecretKey       string
	Region          string
	RawBucket       string
	VodBucket       string
	WorkDir         string
	ScratchTTL      time.Duration
	DockerContainer string
	FFmpegBin       string
	FFmpegPreset    string
	UseDocker       bool
	VODGRPCAddr     string
}

// LoadVODPipelineConfigFromEnv reads the real pipeline configuration with
// local-development defaults. It prefers native local ffmpeg execution (Option A
// on host or Option B inside transcode-worker's own container) whenever ffmpeg
// is available on PATH or VOD_FFMPEG_MODE=host|local is set, avoiding docker cp
// pollution of the SRS container. Set VOD_FFMPEG_MODE=docker only as fallback.
func LoadVODPipelineConfigFromEnv() VODPipelineConfig {
	endpoint := strings.TrimRight(envOrDefault("MINIO_ENDPOINT", "http://127.0.0.1:9000"), "/")
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("VOD_FFMPEG_MODE")))
	ffmpegBin := strings.TrimSpace(os.Getenv("VOD_FFMPEG_BIN"))

	container := "local-infra-srs-1"
	forceNoDocker := false
	if raw, ok := os.LookupEnv("VOD_FFMPEG_DOCKER_CONTAINER"); ok {
		trimmed := strings.TrimSpace(raw)
		switch strings.ToLower(trimmed) {
		case "", "host", "local", "none":
			forceNoDocker = true
		default:
			container = trimmed
		}
	}

	var useDocker bool
	switch {
	case forceNoDocker || mode == "host" || mode == "local":
		useDocker = false
	case mode == "docker":
		_, err := exec.LookPath("docker")
		useDocker = err == nil
	default:
		// Auto-select host/container-local ffmpeg when installed; only fall back
		// to docker exec when local ffmpeg is unavailable and docker exists.
		localProbe := ffmpegBin
		if localProbe == "" || localProbe == "/usr/local/srs/objs/ffmpeg/bin/ffmpeg" {
			localProbe = "ffmpeg"
		}
		if _, err := exec.LookPath(localProbe); err == nil {
			useDocker = false
		} else if _, dockerErr := exec.LookPath("docker"); dockerErr == nil {
			useDocker = true
		}
	}

	if ffmpegBin == "" {
		if useDocker {
			ffmpegBin = "/usr/local/srs/objs/ffmpeg/bin/ffmpeg"
		} else {
			ffmpegBin = "ffmpeg"
		}
	}
	if !useDocker && ffmpegBin == "/usr/local/srs/objs/ffmpeg/bin/ffmpeg" {
		ffmpegBin = "ffmpeg"
	}

	scratchTTL := 2 * time.Hour
	if rawTTL := strings.TrimSpace(os.Getenv("VOD_SCRATCH_TTL")); rawTTL != "" {
		if parsed, err := time.ParseDuration(rawTTL); err == nil && parsed > 0 {
			scratchTTL = parsed
		}
	}

	return VODPipelineConfig{
		Endpoint:        endpoint,
		AccessKey:       envOrDefault("MINIO_ACCESS_KEY", "minioadmin"),
		SecretKey:       envOrDefault("MINIO_SECRET_KEY", "minioadmin"),
		Region:          envOrDefault("MINIO_REGION", "us-east-1"),
		RawBucket:       envOrDefault("MINIO_RAW_BUCKET", "raw-upload"),
		VodBucket:       envOrDefault("MINIO_VOD_BUCKET", "vod-media"),
		WorkDir:         strings.TrimSpace(os.Getenv("VOD_WORK_DIR")),
		ScratchTTL:      scratchTTL,
		DockerContainer: container,
		FFmpegBin:       ffmpegBin,
		FFmpegPreset:    envOrDefault("VOD_FFMPEG_PRESET", "superfast"),
		UseDocker:       useDocker,
		VODGRPCAddr:     strings.TrimSpace(envOrDefault("VOD_GRPC_ADDR", "127.0.0.1:9001")),
	}
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// S3MinioClient performs presigned streaming GET/PUT operations against MinIO.
type S3MinioClient struct {
	cfg        VODPipelineConfig
	httpClient *http.Client
}

// NewS3MinioClient constructs a MinIO client from pipeline config.
func NewS3MinioClient(cfg VODPipelineConfig) *S3MinioClient {
	return &S3MinioClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 20 * time.Minute},
	}
}

// PresignS3URL generates an AWS SigV4 presigned URL for MinIO/S3.
func PresignS3URL(method, baseEndpoint, accessKey, secretKey, region, bucket, objectKey string, expires time.Duration, now time.Time) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(baseEndpoint, "/"))
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("minio: invalid endpoint %q", baseEndpoint)
	}
	if accessKey == "" || secretKey == "" {
		return "", fmt.Errorf("minio: access key and secret key are required")
	}
	if region == "" {
		region = "us-east-1"
	}
	sec := int64(expires.Seconds())
	if sec <= 0 {
		sec = 900
	}
	utc := now.UTC()
	amzDate := utc.Format("20060102T150405Z")
	dateStamp := utc.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)

	canonicalURI := encodeS3Path(bucket, objectKey)
	params := []struct{ k, v string }{
		{"X-Amz-Algorithm", "AWS4-HMAC-SHA256"},
		{"X-Amz-Credential", accessKey + "/" + scope},
		{"X-Amz-Date", amzDate},
		{"X-Amz-Expires", strconv.FormatInt(sec, 10)},
		{"X-Amz-SignedHeaders", "host"},
	}
	sort.Slice(params, func(i, j int) bool { return params[i].k < params[j].k })
	queryParts := make([]string, 0, len(params))
	for _, p := range params {
		queryParts = append(queryParts, awsURIEncode(p.k, true)+"="+awsURIEncode(p.v, true))
	}
	canonicalQuery := strings.Join(queryParts, "&")
	canonicalHeaders := "host:" + parsed.Host + "\n"
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method),
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex(canonicalRequest),
	}, "\n")
	signingKey := deriveSigV4Key(secretKey, dateStamp, region, "s3")
	signature := hex.EncodeToString(hmacSHA256Bytes(signingKey, stringToSign))
	return fmt.Sprintf("%s://%s%s?%s&X-Amz-Signature=%s", parsed.Scheme, parsed.Host, canonicalURI, canonicalQuery, signature), nil
}

// DownloadToFile streams a MinIO object into a local file.
func (c *S3MinioClient) DownloadToFile(ctx context.Context, bucket, key, destPath string) error {
	getURL, err := PresignS3URL(http.MethodGet, c.cfg.Endpoint, c.cfg.AccessKey, c.cfg.SecretKey, c.cfg.Region, bucket, key, 30*time.Minute, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, getURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("minio get %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("minio get %s/%s failed (%d): %s", bucket, key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		_ = out.Close()
		return fmt.Errorf("minio stream download %s/%s: %w", bucket, key, err)
	}
	return out.Close()
}

// UploadFile streams a local file to MinIO using an AWS SigV4 presigned PUT URL.
func (c *S3MinioClient) UploadFile(ctx context.Context, bucket, key, filePath, contentType string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	putURL, err := PresignS3URL(http.MethodPut, c.cfg.Endpoint, c.cfg.AccessKey, c.cfg.SecretKey, c.cfg.Region, bucket, key, 30*time.Minute, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, file)
	if err != nil {
		return err
	}
	req.ContentLength = stat.Size()
	if contentType == "" {
		contentType = detectObjectContentType(filePath)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("minio put %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("minio put %s/%s failed (%d): %s", bucket, key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func detectObjectContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m3u8":
		return "application/vnd.apple.mpegurl"
	case ".m4s", ".mp4":
		return "video/mp4"
	case ".ts":
		return "video/mp2t"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	default:
		if ct := mime.TypeByExtension(filepath.Ext(path)); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}

func encodeS3Path(bucket, key string) string {
	cleanBucket := strings.Trim(bucket, "/")
	cleanKey := strings.TrimLeft(key, "/")
	segs := []string{awsURIEncode(cleanBucket, true)}
	for _, s := range strings.Split(cleanKey, "/") {
		if s == "" {
			continue
		}
		segs = append(segs, awsURIEncode(s, true))
	}
	return "/" + strings.Join(segs, "/")
}

func awsURIEncode(s string, encodeSlash bool) string {
	var buf bytes.Buffer
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '~' || c == '.' || (c == '/' && !encodeSlash) {
			buf.WriteByte(c)
		} else {
			_, _ = fmt.Fprintf(&buf, "%%%02X", c)
		}
	}
	return buf.String()
}

func deriveSigV4Key(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256Bytes([]byte("AWS4"+secret), dateStamp)
	kRegion := hmacSHA256Bytes(kDate, region)
	kService := hmacSHA256Bytes(kRegion, service)
	return hmacSHA256Bytes(kService, "aws4_request")
}

func hmacSHA256Bytes(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sha256Hex(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}
