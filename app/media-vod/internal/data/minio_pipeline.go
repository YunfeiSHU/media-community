package data

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

// MinioConfig configures real MinIO S3 presigning and ffmpeg-to-vod-media packaging.
type MinioConfig struct {
	Endpoint            string
	PublicEndpoint      string
	InternalEndpoint    string
	AccessKey           string
	SecretKey           string
	Region              string
	RawBucket           string
	VodBucket           string
	RealPipelineEnabled bool
	DockerContainer     string
	FFmpegBin           string
}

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

// LoadMinioConfigFromEnv builds MinioConfig with local-infra defaults.
func LoadMinioConfigFromEnv() MinioConfig {
	endpoint := strings.TrimRight(envOr("MINIO_ENDPOINT", "http://127.0.0.1:9000"), "/")
	pub := strings.TrimRight(envOr("MINIO_PUBLIC_ENDPOINT", endpoint), "/")
	internal := strings.TrimRight(envOr("MINIO_INTERNAL_ENDPOINT", "http://minio:9000"), "/")
	accessKey, secretKey := ResolveMinioCredentialsFromEnv()
	return MinioConfig{
		Endpoint:            endpoint,
		PublicEndpoint:      pub,
		InternalEndpoint:    internal,
		AccessKey:           accessKey,
		SecretKey:           secretKey,
		Region:              envOr("MINIO_REGION", "us-east-1"),
		RawBucket:           envOr("MINIO_RAW_BUCKET", "raw-upload"),
		VodBucket:           envOr("MINIO_VOD_BUCKET", "vod-media"),
		RealPipelineEnabled: strings.EqualFold(os.Getenv("MINIO_REAL_PIPELINE"), "true") || os.Getenv("MINIO_REAL_PIPELINE") == "1",
		DockerContainer:     envOr("VOD_FFMPEG_DOCKER_CONTAINER", "local-infra-srs-1"),
		FFmpegBin:           envOr("VOD_FFMPEG_BIN", "/usr/local/srs/objs/ffmpeg/bin/ffmpeg"),
	}
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// PresignS3URL generates an AWS Signature Version 4 presigned URL for MinIO/S3.
func PresignS3URL(method, baseEndpoint, accessKey, secretKey, region, bucket, objectKey string, expires time.Duration, now time.Time) (string, error) {
	return PresignS3URLWithQuery(method, baseEndpoint, accessKey, secretKey, region, bucket, objectKey, nil, expires, now)
}

// UploadFileToMinio streams a local file to MinIO using an AWS SigV4 presigned PUT URL.
func UploadFileToMinio(ctx context.Context, client *http.Client, cfg MinioConfig, bucket, objectKey, filePath, contentType string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	putURL, err := PresignS3URL(http.MethodPut, cfg.Endpoint, cfg.AccessKey, cfg.SecretKey, cfg.Region, bucket, objectKey, 15*time.Minute, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, f)
	if err != nil {
		return err
	}
	req.ContentLength = stat.Size()
	if contentType == "" {
		contentType = detectContentType(filePath)
	}
	req.Header.Set("Content-Type", contentType)

	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("minio put %s/%s failed (%d): %s", bucket, objectKey, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func detectContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m3u8":
		return "application/vnd.apple.mpegurl"
	case ".m4s":
		return "video/iso.segment"
	case ".ts":
		return "video/mp2t"
	case ".mp4":
		return "video/mp4"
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
	kDate := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sha256HexString(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// LocalTemporalClient simulates Temporal workflow submission in local dev and tests,
// and optionally executes the real MinIO + ffmpeg HLS packaging pipeline.
type LocalTemporalClient struct {
	mu          syncWrapper
	Submitted   []string
	HQSubmitted []string
	repo        *MemoryVodRepo
	minioCfg    MinioConfig
}

type syncWrapper struct {
	ch chan struct{}
}

func (s *syncWrapper) lock() {
	if s.ch == nil {
		s.ch = make(chan struct{}, 1)
	}
	s.ch <- struct{}{}
}

func (s *syncWrapper) unlock() {
	<-s.ch
}

// NewLocalTemporalClient constructs a LocalTemporalClient.
func NewLocalTemporalClient() *LocalTemporalClient {
	return &LocalTemporalClient{
		mu:       syncWrapper{ch: make(chan struct{}, 1)},
		minioCfg: LoadMinioConfigFromEnv(),
	}
}

// AttachRepo attaches MemoryVodRepo so real MinIO transcode pipelines can report completion.
func (c *LocalTemporalClient) AttachRepo(repo *MemoryVodRepo) {
	c.repo = repo
}

func (c *LocalTemporalClient) StartVodTranscodeDAG(_ context.Context, videoID, rawObjectKey string, enableDRM bool) (string, error) {
	c.mu.lock()
	wfID := "wf-vod-" + videoID
	c.Submitted = append(c.Submitted, wfID)
	c.mu.unlock()

	if c.minioCfg.RealPipelineEnabled && c.repo != nil {
		go c.runRealMinioPipeline(videoID, rawObjectKey, enableDRM)
	}
	return wfID, nil
}

// StartVodHeatUpgradeDAG records the local stage-2 heat upgrade workflow
// submission and returns its deterministic workflow id.
func (c *LocalTemporalClient) StartVodHeatUpgradeDAG(_ context.Context, videoID, _ string, _ bool, _ int64) (string, error) {
	c.mu.lock()
	wfID := "wf-vod-hq-" + videoID
	c.HQSubmitted = append(c.HQSubmitted, wfID)
	c.mu.unlock()
	return wfID, nil
}

func (c *LocalTemporalClient) runRealMinioPipeline(videoID, rawObjectKey string, enableDRM bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	cfg := c.minioCfg
	inputURL, err := PresignS3URL(http.MethodGet, cfg.InternalEndpoint, cfg.AccessKey, cfg.SecretKey, cfg.Region, cfg.RawBucket, rawObjectKey, 30*time.Minute, time.Now())
	if err != nil {
		c.failVideo(ctx, videoID, err)
		return
	}

	hostDir, err := os.MkdirTemp("", "vod-minio-"+videoID+"-")
	if err != nil {
		c.failVideo(ctx, videoID, err)
		return
	}
	defer func() { _ = os.RemoveAll(hostDir) }()

	containerDir := "/tmp/vod_" + videoID
	if err := c.runDockerFFmpeg(ctx, inputURL, containerDir, hostDir); err != nil {
		c.failVideo(ctx, videoID, err)
		return
	}

	probeMeta := parseFFmpegProbeOutput(filepath.Join(hostDir, "probe.log"))
	_ = os.Remove(filepath.Join(hostDir, "probe.log"))

	entries, err := os.ReadDir(hostDir)
	if err != nil {
		c.failVideo(ctx, videoID, err)
		return
	}
	httpClient := &http.Client{Timeout: 5 * time.Minute}
	var hasCover bool
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "cover.jpg" {
			hasCover = true
		}
		localFile := filepath.Join(hostDir, name)
		objKey := videoID + "/" + name
		if err := UploadFileToMinio(ctx, httpClient, cfg, cfg.VodBucket, objKey, localFile, ""); err != nil {
			c.failVideo(ctx, videoID, err)
			return
		}
	}

	coverPath := ""
	if hasCover {
		coverPath = fmt.Sprintf("/%s/%s/cover.jpg", cfg.VodBucket, videoID)
	}
	hlsPath := fmt.Sprintf("/%s/%s/master.m3u8", cfg.VodBucket, videoID)
	width := probeMeta.width
	height := probeMeta.height
	if width <= 0 || height <= 0 {
		width, height = 1920, 1080
	}
	codec := commonv1.VideoCodec_VIDEO_CODEC_H264
	if strings.Contains(strings.ToLower(probeMeta.codec), "hevc") || strings.Contains(strings.ToLower(probeMeta.codec), "265") {
		codec = commonv1.VideoCodec_VIDEO_CODEC_H265
	}
	durMs := probeMeta.durationMs
	if durMs <= 0 {
		durMs = 60000
	}

	_, err = c.repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:          videoID,
		Success:          true,
		DurationMs:       durMs,
		CoverPath:        coverPath,
		DashManifestPath: hlsPath,
		HlsManifestPath:  hlsPath,
		DrmEnabled:       enableDRM,
		Profiles: []*commonv1.MediaProfile{
			{Quality: "1080p", Width: width, Height: height, BitrateKbps: 3500, Codec: codec},
		},
	})
	if err != nil {
		c.failVideo(ctx, videoID, err)
		return
	}
	if err := c.repo.UpdateAuditStatus(ctx, videoID, commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED, vodv1.VideoStatus_VIDEO_STATUS_READY); err != nil {
		c.failVideo(ctx, videoID, err)
		return
	}
	log.Printf("minio pipeline ready: video=%s hls=%s duration_ms=%d", videoID, hlsPath, durMs)
}

func (c *LocalTemporalClient) failVideo(ctx context.Context, videoID string, err error) {
	log.Printf("minio pipeline failed for %s: %v", videoID, err)
	_, _ = c.repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:      videoID,
		Success:      false,
		ErrorMessage: err.Error(),
	})
}

func (c *LocalTemporalClient) runDockerFFmpeg(ctx context.Context, inputURL, containerDir, hostDir string) error {
	probeOut, _ := exec.CommandContext(ctx, "docker", "exec", c.minioCfg.DockerContainer,
		c.minioCfg.FFmpegBin, "-hide_banner", "-i", inputURL,
	).CombinedOutput()
	_ = os.WriteFile(filepath.Join(hostDir, "probe.log"), probeOut, 0o600)
	meta := parseFFmpegProbeOutput(filepath.Join(hostDir, "probe.log"))

	// Use fast stream copy when source is H.264/HEVC+AAC, otherwise transcode to H.264+AAC.
	vcodecArgs := []string{"-c:v", "copy"}
	if strings.Contains(strings.ToLower(meta.codec), "hevc") || strings.Contains(strings.ToLower(meta.codec), "265") {
		vcodecArgs = []string{"-c:v", "copy", "-tag:v", "hvc1"}
	} else if meta.codec != "" && !strings.Contains(strings.ToLower(meta.codec), "h264") {
		vcodecArgs = []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "23"}
	}

	args := []string{
		c.minioCfg.FFmpegBin, "-y", "-hide_banner", "-loglevel", "error",
		"-i", inputURL,
		"-frames:v", "1", "-q:v", "2", containerDir + "/cover.jpg",
	}
	// Make directory in container using a quick trick: ffmpeg cannot mkdir, so copy empty dir first.
	emptyDir := filepath.Join(hostDir, "_init")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "docker", "cp", emptyDir, c.minioCfg.DockerContainer+":"+containerDir).CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp init dir failed: %w: %s", err, string(out))
	}
	_ = os.RemoveAll(emptyDir)

	// Cover frame
	if out, err := exec.CommandContext(ctx, "docker", append([]string{"exec", c.minioCfg.DockerContainer}, args...)...).CombinedOutput(); err != nil {
		log.Printf("cover extraction warning for %s: %v (%s)", containerDir, err, string(out))
	}

	// HLS packaging
	hlsArgs := []string{
		"exec", c.minioCfg.DockerContainer,
		c.minioCfg.FFmpegBin, "-y", "-hide_banner", "-loglevel", "error",
		"-i", inputURL,
		"-map", "0:v:0", "-map", "0:a:0?",
	}
	hlsArgs = append(hlsArgs, vcodecArgs...)
	hlsArgs = append(hlsArgs,
		"-c:a", "aac", "-b:a", "128k", "-ac", "2",
		"-f", "hls",
		"-hls_time", "6",
		"-hls_list_size", "0",
		"-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_flags", "independent_segments",
		"-hls_segment_filename", containerDir+"/seg_%03d.m4s",
		containerDir+"/master.m3u8",
	)
	if out, err := exec.CommandContext(ctx, "docker", hlsArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg hls failed: %w: %s", err, string(out))
	}

	copyOutDir := filepath.Join(hostDir, "out")
	if out, err := exec.CommandContext(ctx, "docker", "cp", c.minioCfg.DockerContainer+":"+containerDir, copyOutDir).CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp out failed: %w: %s", err, string(out))
	}
	// Flatten copied directory into hostDir
	copiedEntries, err := os.ReadDir(copyOutDir)
	if err != nil {
		return err
	}
	for _, e := range copiedEntries {
		if e.IsDir() {
			continue
		}
		_ = os.Rename(filepath.Join(copyOutDir, e.Name()), filepath.Join(hostDir, e.Name()))
	}
	_ = os.RemoveAll(copyOutDir)
	return nil
}

type probedMeta struct {
	durationMs int64
	width      int32
	height     int32
	codec      string
}

var (
	durationRe = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)
	videoRe    = regexp.MustCompile(`Video:\s*([a-zA-Z0-9_]+).*?,\s*(\d{2,5})x(\d{2,5})`)
)

func parseFFmpegProbeOutput(logPath string) probedMeta {
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return probedMeta{}
	}
	txt := string(raw)
	var meta probedMeta
	if m := durationRe.FindStringSubmatch(txt); len(m) == 4 {
		h, _ := strconv.ParseFloat(m[1], 64)
		mi, _ := strconv.ParseFloat(m[2], 64)
		s, _ := strconv.ParseFloat(m[3], 64)
		meta.durationMs = int64((h*3600 + mi*60 + s) * 1000)
	}
	if m := videoRe.FindStringSubmatch(txt); len(m) == 4 {
		meta.codec = m[1]
		w, _ := strconv.ParseInt(m[2], 10, 32)
		h, _ := strconv.ParseInt(m[3], 10, 32)
		meta.width = int32(w)
		meta.height = int32(h)
	}
	return meta
}
