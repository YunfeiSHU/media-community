package data

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// VODPipelineConfig configures the real MinIO + FFmpeg transcode activity.
type VODPipelineConfig struct {
	Endpoint                   string
	AccessKey                  string
	SecretKey                  string
	Region                     string
	RawBucket                  string
	VodBucket                  string
	WorkDir                    string
	ScratchTTL                 time.Duration
	DockerContainer            string
	FFmpegBin                  string
	FFmpegPreset               string
	UseDocker                  bool
	VODGRPCAddr                string
	MinFreeScratchBytes        uint64
	MaxScratchUsageRatio       float64
	ScratchReapInterval        time.Duration
	RawRetentionDays           int
	RawTranscodedRetentionDays int
	HQEnableHEVC               bool
	TmpChunksBucket            string
	TmpChunksRetentionDays     int
	UseNVENC                   bool
	FFmpegThreads              int
	UploadConcurrency          int
	DistributedMinDurationSec  float64
	DistributedMinSizeBytes    int64
	GOPChunkTargetSec          float64
	MapMaxConcurrency          int
	FFprobeBin                 string
	PackagerBin                string
	// EnableClearKey controls whether Shaka Packager embeds the W3C Common
	// System PSSH and emits ClearKey HLS key tags for local EME playback.
	EnableClearKey bool
}

const (
	defaultMinFreeScratchBytes        uint64 = 4 << 30
	defaultMaxScratchUsageRatio              = 0.85
	defaultScratchReapInterval               = 10 * time.Minute
	defaultRawRetentionDays                  = 7
	defaultRawTranscodedRetentionDays        = 1
	defaultHQEnableHEVC                      = true
	defaultTmpChunksBucket                   = "tmp-chunks"
	defaultTmpChunksRetentionDays            = 1
	defaultDistributedMinDurationSec         = 900.0
	defaultDistributedMinSizeBytes    int64  = 500 << 20
	defaultGOPChunkTargetSec                 = 45.0
	defaultMapMaxConcurrency                 = 8
	defaultFFprobeBin                        = "ffprobe"
	defaultPackagerBin                       = "packager"
	defaultUploadConcurrency                 = 8
	defaultEnableClearKey                    = true
)

const (
	minioInsecureDevDefaultsEnv = "MINIO_INSECURE_DEV_DEFAULTS"
	defaultMinioDevAccessKey    = "minioadmin"
	defaultMinioDevSecretKey    = "minioadmin"
)

// MinioInsecureDevDefaultsEnabled reports whether local-development fallback
// MinIO credentials (minioadmin/minioadmin) are explicitly allowed.
func MinioInsecureDevDefaultsEnabled() bool {
	raw := strings.TrimSpace(os.Getenv(minioInsecureDevDefaultsEnv))
	return strings.EqualFold(raw, "true") || raw == "1"
}

// ResolveMinioCredentialsFromEnv reads MinIO credentials from the environment,
// applying the minioadmin fallback only when MINIO_INSECURE_DEV_DEFAULTS is
// explicitly enabled. Otherwise missing variables resolve to empty strings.
func ResolveMinioCredentialsFromEnv() (accessKey, secretKey string) {
	accessKey = strings.TrimSpace(os.Getenv("MINIO_ACCESS_KEY"))
	secretKey = strings.TrimSpace(os.Getenv("MINIO_SECRET_KEY"))
	if MinioInsecureDevDefaultsEnabled() {
		if accessKey == "" {
			accessKey = defaultMinioDevAccessKey
		}
		if secretKey == "" {
			secretKey = defaultMinioDevSecretKey
		}
	}
	return accessKey, secretKey
}

// ValidateMinioCredentials fails closed when credentials are missing and the
// insecure local-development default switch is not enabled.
func ValidateMinioCredentials(accessKey, secretKey string, allowInsecureDefaults bool) error {
	var missing []string
	if strings.TrimSpace(accessKey) == "" {
		missing = append(missing, "MINIO_ACCESS_KEY")
	}
	if strings.TrimSpace(secretKey) == "" {
		missing = append(missing, "MINIO_SECRET_KEY")
	}
	if len(missing) == 0 || allowInsecureDefaults {
		return nil
	}
	return fmt.Errorf("minio credentials are required: missing %s (set MINIO_ACCESS_KEY and MINIO_SECRET_KEY, or set %s=true for local development)",
		strings.Join(missing, ", "), minioInsecureDevDefaultsEnv)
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

	accessKey, secretKey := ResolveMinioCredentialsFromEnv()
	return VODPipelineConfig{
		Endpoint:                   endpoint,
		AccessKey:                  accessKey,
		SecretKey:                  secretKey,
		Region:                     envOrDefault("MINIO_REGION", "us-east-1"),
		RawBucket:                  envOrDefault("MINIO_RAW_BUCKET", "raw-upload"),
		VodBucket:                  envOrDefault("MINIO_VOD_BUCKET", "vod-media"),
		WorkDir:                    strings.TrimSpace(os.Getenv("VOD_WORK_DIR")),
		ScratchTTL:                 scratchTTL,
		DockerContainer:            container,
		FFmpegBin:                  ffmpegBin,
		FFmpegPreset:               envOrDefault("VOD_FFMPEG_PRESET", "superfast"),
		UseDocker:                  useDocker,
		VODGRPCAddr:                strings.TrimSpace(envOrDefault("VOD_GRPC_ADDR", "127.0.0.1:9001")),
		MinFreeScratchBytes:        envUint64OrDefault("VOD_MIN_FREE_BYTES", defaultMinFreeScratchBytes),
		MaxScratchUsageRatio:       envFloat64OrDefault("VOD_MAX_SCRATCH_USAGE_RATIO", defaultMaxScratchUsageRatio),
		ScratchReapInterval:        envDurationOrDefault("VOD_SCRATCH_REAP_INTERVAL", defaultScratchReapInterval),
		RawRetentionDays:           envPositiveIntOrDefault("RAW_RETENTION_DAYS", defaultRawRetentionDays),
		RawTranscodedRetentionDays: envPositiveIntOrDefault("RAW_TRANSCODED_RETENTION_DAYS", defaultRawTranscodedRetentionDays),
		HQEnableHEVC:               envBoolOrDefault("VOD_HQ_ENABLE_HEVC", defaultHQEnableHEVC),
		TmpChunksBucket:            envOrDefault("TMP_CHUNKS_BUCKET", defaultTmpChunksBucket),
		TmpChunksRetentionDays:     envPositiveIntOrDefault("TMP_CHUNKS_RETENTION_DAYS", defaultTmpChunksRetentionDays),
		UseNVENC:                   envBoolAnyOrDefault([]string{"VOD_USE_NVENC", "USE_NVENC"}, false),
		FFmpegThreads:              envPositiveIntOrDefault("VOD_FFMPEG_THREADS", autoFFmpegThreads()),
		UploadConcurrency:          envPositiveIntOrDefault("VOD_UPLOAD_CONCURRENCY", defaultUploadConcurrency),
		DistributedMinDurationSec:  envPositiveFloat64OrDefault("VOD_DISTRIBUTED_MIN_DURATION_SEC", defaultDistributedMinDurationSec),
		DistributedMinSizeBytes:    envPositiveInt64OrDefault("VOD_DISTRIBUTED_MIN_SIZE_BYTES", defaultDistributedMinSizeBytes),
		GOPChunkTargetSec:          envPositiveFloat64OrDefault("VOD_GOP_CHUNK_TARGET_SEC", defaultGOPChunkTargetSec),
		MapMaxConcurrency:          envPositiveIntOrDefault("VOD_MAP_MAX_CONCURRENCY", defaultMapMaxConcurrency),
		FFprobeBin:                 envOrDefault("VOD_FFPROBE_BIN", defaultFFprobeBin),
		PackagerBin:                envOrDefault("VOD_PACKAGER_BIN", defaultPackagerBin),
		EnableClearKey:             envBoolOrDefault("VOD_DRM_ENABLE_CLEARKEY", defaultEnableClearKey),
	}
}

// autoFFmpegThreads bounds CPU software encoding threads to roughly half of
// the host cores, at least 2 and at most 4, so a long single-node transcode
// cannot starve the host machine.
func autoFFmpegThreads() int {
	threads := runtime.NumCPU() / 2
	if threads < 2 {
		return 2
	}
	if threads > 4 {
		return 4
	}
	return threads
}

// effectiveFFmpegThreads resolves the software encoder thread limit from
// config, falling back to the host-derived default when unset.
func effectiveFFmpegThreads(cfg VODPipelineConfig) int {
	if cfg.FFmpegThreads > 0 {
		return cfg.FFmpegThreads
	}
	return autoFFmpegThreads()
}

// effectiveUploadConcurrency resolves the bounded MinIO upload pool size.
func effectiveUploadConcurrency(cfg VODPipelineConfig) int {
	if cfg.UploadConcurrency > 0 {
		return cfg.UploadConcurrency
	}
	return defaultUploadConcurrency
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envUint64OrDefault(key string, def uint64) uint64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	parsed, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return def
	}
	return parsed
}

func envFloat64OrDefault(key string, def float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	parsed, err := strconv.ParseFloat(raw, 64)
	if err != nil || parsed <= 0 || parsed > 1 {
		return def
	}
	return parsed
}

func envDurationOrDefault(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		return def
	}
	return parsed
}

func envPositiveIntOrDefault(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed <= 0 {
		return def
	}
	return parsed
}

func envBoolOrDefault(key string, def bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return def
	}
	return parsed
}

func envBoolAnyOrDefault(keys []string, def bool) bool {
	for _, key := range keys {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			if parsed, err := strconv.ParseBool(raw); err == nil {
				return parsed
			}
		}
	}
	return def
}

func envPositiveFloat64OrDefault(key string, def float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	parsed, err := strconv.ParseFloat(raw, 64)
	if err != nil || parsed <= 0 {
		return def
	}
	return parsed
}

func envPositiveInt64OrDefault(key string, def int64) int64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed <= 0 {
		return def
	}
	return parsed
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

const (
	s3XMLNamespace = "http://s3.amazonaws.com/doc/2006-03-01/"
)

type s3LifecycleConfiguration struct {
	XMLName xml.Name          `xml:"LifecycleConfiguration"`
	Xmlns   string            `xml:"xmlns,attr"`
	Rules   []s3LifecycleRule `xml:"Rule"`
}

type s3LifecycleRule struct {
	ID                             string                     `xml:"ID"`
	Status                         string                     `xml:"Status"`
	Filter                         s3LifecycleFilter          `xml:"Filter"`
	Expiration                     *s3LifecycleExpiration     `xml:"Expiration,omitempty"`
	AbortIncompleteMultipartUpload *s3LifecycleAbortMultipart `xml:"AbortIncompleteMultipartUpload,omitempty"`
}

type s3LifecycleFilter struct {
	Prefix string          `xml:"Prefix,omitempty"`
	And    *s3LifecycleAnd `xml:"And,omitempty"`
}

type s3LifecycleAnd struct {
	Prefix string           `xml:"Prefix"`
	Tags   []s3LifecycleTag `xml:"Tag"`
}

type s3LifecycleTag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

type s3LifecycleExpiration struct {
	Days int `xml:"Days"`
}

type s3LifecycleAbortMultipart struct {
	DaysAfterInitiation int `xml:"DaysAfterInitiation"`
}

type s3ObjectTagging struct {
	XMLName xml.Name       `xml:"Tagging"`
	Xmlns   string         `xml:"xmlns,attr"`
	TagSet  s3ObjectTagSet `xml:"TagSet"`
}

type s3ObjectTagSet struct {
	Tags []s3LifecycleTag `xml:"Tag"`
}

// BuildRawLifecycleXML renders the S3 lifecycle configuration for the raw-upload
// bucket: raw/ objects expire after retentionDays, raw/ objects tagged
// transcoded=true expire faster after transcodedDays, and stale incomplete
// multipart uploads are aborted after one day.
func BuildRawLifecycleXML(retentionDays, transcodedDays int) ([]byte, error) {
	if retentionDays <= 0 {
		return nil, fmt.Errorf("minio lifecycle: retentionDays must be positive, got %d", retentionDays)
	}
	if transcodedDays <= 0 {
		return nil, fmt.Errorf("minio lifecycle: transcodedDays must be positive, got %d", transcodedDays)
	}
	config := s3LifecycleConfiguration{
		Xmlns: s3XMLNamespace,
		Rules: []s3LifecycleRule{
			{
				ID:     fmt.Sprintf("expire-raw-after-%dd", retentionDays),
				Status: "Enabled",
				Filter: s3LifecycleFilter{Prefix: "raw/"},
				Expiration: &s3LifecycleExpiration{
					Days: retentionDays,
				},
			},
			{
				ID:     fmt.Sprintf("expire-transcoded-raw-after-%dd", transcodedDays),
				Status: "Enabled",
				Filter: s3LifecycleFilter{
					And: &s3LifecycleAnd{
						Prefix: "raw/",
						Tags: []s3LifecycleTag{{
							Key:   "transcoded",
							Value: "true",
						}},
					},
				},
				Expiration: &s3LifecycleExpiration{
					Days: transcodedDays,
				},
			},
			{
				ID:     "abort-incomplete-multipart-uploads-after-1d",
				Status: "Enabled",
				Filter: s3LifecycleFilter{Prefix: "raw/"},
				AbortIncompleteMultipartUpload: &s3LifecycleAbortMultipart{
					DaysAfterInitiation: 1,
				},
			},
		},
	}
	body, err := xml.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("minio lifecycle: marshal XML: %w", err)
	}
	out := make([]byte, 0, len(xml.Header)+len(body))
	out = append(out, xml.Header...)
	out = append(out, body...)
	out = append(out, '\n')
	return out, nil
}

// BuildObjectTaggingXML renders an S3 PutObjectTagging XML document with
// deterministic tag ordering.
func BuildObjectTaggingXML(tags map[string]string) ([]byte, error) {
	if len(tags) == 0 {
		return nil, fmt.Errorf("minio tagging: at least one tag is required")
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tagList := make([]s3LifecycleTag, 0, len(keys))
	for _, k := range keys {
		tagList = append(tagList, s3LifecycleTag{Key: k, Value: tags[k]})
	}
	doc := s3ObjectTagging{
		Xmlns:  s3XMLNamespace,
		TagSet: s3ObjectTagSet{Tags: tagList},
	}
	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("minio tagging: marshal XML: %w", err)
	}
	out := make([]byte, 0, len(xml.Header)+len(body))
	out = append(out, xml.Header...)
	out = append(out, body...)
	out = append(out, '\n')
	return out, nil
}

// PutBucketLifecycle installs the raw-upload lifecycle rules using a properly
// SigV4-signed S3 PutBucketLifecycleConfiguration request.
func (c *S3MinioClient) PutBucketLifecycle(ctx context.Context, bucket string, retentionDays, transcodedDays int) error {
	bucket = strings.Trim(bucket, "/")
	if bucket == "" {
		return fmt.Errorf("minio lifecycle: bucket is required")
	}
	body, err := BuildRawLifecycleXML(retentionDays, transcodedDays)
	if err != nil {
		return err
	}
	resp, err := c.doSignedRequest(ctx, http.MethodPut, bucket, "", "lifecycle=", body, map[string]string{
		"Content-Type": "application/xml",
	})
	if err != nil {
		return fmt.Errorf("minio put bucket lifecycle %s: %w", bucket, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("minio put bucket lifecycle %s failed (%d): %s", bucket, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// PutObjectTagging applies S3 object tags to a single object.
func (c *S3MinioClient) PutObjectTagging(ctx context.Context, bucket, key string, tags map[string]string) error {
	bucket = strings.Trim(bucket, "/")
	key = strings.TrimLeft(strings.TrimSpace(key), "/")
	if bucket == "" || key == "" {
		return fmt.Errorf("minio tagging: bucket and key are required")
	}
	body, err := BuildObjectTaggingXML(tags)
	if err != nil {
		return err
	}
	resp, err := c.doSignedRequest(ctx, http.MethodPut, bucket, key, "tagging=", body, map[string]string{
		"Content-Type": "application/xml",
	})
	if err != nil {
		return fmt.Errorf("minio put object tagging %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("minio put object tagging %s/%s failed (%d): %s", bucket, key, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// EnsureRawBucketLifecycle applies the configured lifecycle rules to the
// configured raw bucket. Callers typically invoke this best-effort at startup.
func (c *S3MinioClient) EnsureRawBucketLifecycle(ctx context.Context) error {
	if c == nil {
		return fmt.Errorf("minio lifecycle: client is nil")
	}
	bucket := strings.Trim(c.cfg.RawBucket, "/")
	if bucket == "" {
		bucket = "raw-upload"
	}
	retentionDays := c.cfg.RawRetentionDays
	if retentionDays <= 0 {
		retentionDays = defaultRawRetentionDays
	}
	transcodedDays := c.cfg.RawTranscodedRetentionDays
	if transcodedDays <= 0 {
		transcodedDays = defaultRawTranscodedRetentionDays
	}
	return c.PutBucketLifecycle(ctx, bucket, retentionDays, transcodedDays)
}

// BuildTmpChunksLifecycleXML renders an S3 lifecycle configuration that expires
// all temporary chunk objects after retentionDays.
func BuildTmpChunksLifecycleXML(retentionDays int) ([]byte, error) {
	if retentionDays <= 0 {
		return nil, fmt.Errorf("minio lifecycle: tmp chunks retentionDays must be positive, got %d", retentionDays)
	}
	config := s3LifecycleConfiguration{
		Xmlns: s3XMLNamespace,
		Rules: []s3LifecycleRule{
			{
				ID:         fmt.Sprintf("expire-tmp-chunks-after-%dd", retentionDays),
				Status:     "Enabled",
				Filter:     s3LifecycleFilter{Prefix: ""},
				Expiration: &s3LifecycleExpiration{Days: retentionDays},
			},
		},
	}
	body, err := xml.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("minio lifecycle: marshal tmp chunks XML: %w", err)
	}
	out := make([]byte, 0, len(xml.Header)+len(body))
	out = append(out, xml.Header...)
	out = append(out, body...)
	out = append(out, '\n')
	return out, nil
}

// EnsureTmpChunksLifecycle installs the temporary chunks bucket lifecycle rule
// so intermediate GOP chunk objects are automatically reclaimed.
func (c *S3MinioClient) EnsureTmpChunksLifecycle(ctx context.Context, bucket string, retentionDays int) error {
	if c == nil {
		return fmt.Errorf("minio lifecycle: client is nil")
	}
	bucket = strings.Trim(bucket, "/")
	if bucket == "" {
		bucket = strings.Trim(c.cfg.TmpChunksBucket, "/")
	}
	if bucket == "" {
		bucket = defaultTmpChunksBucket
	}
	if retentionDays <= 0 {
		retentionDays = c.cfg.TmpChunksRetentionDays
	}
	if retentionDays <= 0 {
		retentionDays = defaultTmpChunksRetentionDays
	}
	body, err := BuildTmpChunksLifecycleXML(retentionDays)
	if err != nil {
		return err
	}
	resp, err := c.doSignedRequest(ctx, http.MethodPut, bucket, "", "lifecycle=", body, map[string]string{
		"Content-Type": "application/xml",
	})
	if err != nil {
		return fmt.Errorf("minio put tmp chunks bucket lifecycle %s: %w", bucket, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("minio put tmp chunks bucket lifecycle %s failed (%d): %s", bucket, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// HeadObjectSize returns the byte size of a MinIO object via a SigV4-presigned
// HEAD request without downloading the object body.
func (c *S3MinioClient) HeadObjectSize(ctx context.Context, bucket, key string) (int64, error) {
	if c == nil {
		return 0, fmt.Errorf("minio: client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	bucket = strings.Trim(bucket, "/")
	key = strings.TrimLeft(strings.TrimSpace(key), "/")
	if bucket == "" || key == "" {
		return 0, fmt.Errorf("minio head: bucket and key are required")
	}
	headURL, err := PresignS3URL(http.MethodHead, c.cfg.Endpoint, c.cfg.AccessKey, c.cfg.SecretKey, c.cfg.Region, bucket, key, 15*time.Minute, time.Now())
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, headURL, nil)
	if err != nil {
		return 0, err
	}
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("minio head %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return 0, fmt.Errorf("minio head %s/%s not found: %w", bucket, key, ErrMinioObjectNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("minio head %s/%s failed (%d)", bucket, key, resp.StatusCode)
	}
	if raw := strings.TrimSpace(resp.Header.Get("Content-Length")); raw != "" {
		size, parseErr := strconv.ParseInt(raw, 10, 64)
		if parseErr != nil || size < 0 {
			return 0, fmt.Errorf("minio head %s/%s: invalid Content-Length %q", bucket, key, raw)
		}
		return size, nil
	}
	if resp.ContentLength >= 0 {
		return resp.ContentLength, nil
	}
	return 0, fmt.Errorf("minio head %s/%s: missing Content-Length", bucket, key)
}

func (c *S3MinioClient) doSignedRequest(ctx context.Context, method, bucket, key, canonicalQuery string, body []byte, headers map[string]string) (*http.Response, error) {
	if c == nil {
		return nil, fmt.Errorf("minio: client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := url.Parse(strings.TrimRight(c.cfg.Endpoint, "/"))
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("minio: invalid endpoint %q", c.cfg.Endpoint)
	}
	if c.cfg.AccessKey == "" || c.cfg.SecretKey == "" {
		return nil, fmt.Errorf("minio: access key and secret key are required")
	}
	region := c.cfg.Region
	if region == "" {
		region = "us-east-1"
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	canonicalURI := encodeS3Path(bucket, key)
	payloadHash := sha256Hex(string(body))

	canonicalHeadersMap := make(map[string]string, len(headers)+4)
	for k, v := range headers {
		canonicalHeadersMap[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	canonicalHeadersMap["host"] = parsed.Host
	canonicalHeadersMap["x-amz-content-sha256"] = payloadHash
	canonicalHeadersMap["x-amz-date"] = amzDate
	if len(body) > 0 {
		sum := md5.Sum(body)
		canonicalHeadersMap["content-md5"] = base64.StdEncoding.EncodeToString(sum[:])
	}
	headerNames := make([]string, 0, len(canonicalHeadersMap))
	for name := range canonicalHeadersMap {
		headerNames = append(headerNames, name)
	}
	sort.Strings(headerNames)
	var canonicalHeaders strings.Builder
	for _, name := range headerNames {
		canonicalHeaders.WriteString(name)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(canonicalHeadersMap[name])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(headerNames, ";")
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method),
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex(canonicalRequest),
	}, "\n")
	signingKey := deriveSigV4Key(c.cfg.SecretKey, dateStamp, region, "s3")
	signature := hex.EncodeToString(hmacSHA256Bytes(signingKey, stringToSign))
	authorization := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		c.cfg.AccessKey, scope, signedHeaders, signature)

	requestURL := fmt.Sprintf("%s://%s%s", parsed.Scheme, parsed.Host, canonicalURI)
	if canonicalQuery != "" {
		requestURL += "?" + canonicalQuery
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), requestURL, bodyReader)
	if err != nil {
		return nil, err
	}
	for name, value := range canonicalHeadersMap {
		if name == "host" {
			continue
		}
		req.Header.Set(name, value)
	}
	req.Header.Set("Authorization", authorization)
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	return client.Do(req)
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
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("minio get %s/%s not found: %w", bucket, key, ErrMinioObjectNotFound)
	}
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

// ErrMinioObjectNotFound indicates a missing S3/MinIO object.
var ErrMinioObjectNotFound = errors.New("minio: object not found")

// DownloadBytes fetches a small MinIO object fully into memory (for example an
// existing master.m3u8 master playlist).
func (c *S3MinioClient) DownloadBytes(ctx context.Context, bucket, key string) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("minio: client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	getURL, err := PresignS3URL(http.MethodGet, c.cfg.Endpoint, c.cfg.AccessKey, c.cfg.SecretKey, c.cfg.Region, bucket, key, 15*time.Minute, time.Now())
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, getURL, nil)
	if err != nil {
		return nil, err
	}
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("minio get %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("minio get %s/%s not found: %w", bucket, key, ErrMinioObjectNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("minio get %s/%s failed (%d): %s", bucket, key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("minio read %s/%s: %w", bucket, key, err)
	}
	return data, nil
}

// UploadBytes atomically overwrites a MinIO object with in-memory bytes using
// an AWS SigV4 presigned PUT URL.
func (c *S3MinioClient) UploadBytes(ctx context.Context, bucket, key string, data []byte, contentType string) error {
	if c == nil {
		return fmt.Errorf("minio: client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	putURL, err := PresignS3URL(http.MethodPut, c.cfg.Endpoint, c.cfg.AccessKey, c.cfg.SecretKey, c.cfg.Region, bucket, key, 15*time.Minute, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(data))
	if strings.TrimSpace(contentType) == "" {
		contentType = detectObjectContentType(key)
	}
	req.Header.Set("Content-Type", contentType)
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("minio put %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("minio put %s/%s failed (%d): %s", bucket, key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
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
	case ".vtt":
		return "text/vtt; charset=utf-8"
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
