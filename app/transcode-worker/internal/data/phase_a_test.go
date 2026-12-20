package data

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
)

func TestBuildRawLifecycleXML_RulesContent(t *testing.T) {
	body, err := BuildRawLifecycleXML(7, 1)
	if err != nil {
		t.Fatalf("BuildRawLifecycleXML failed: %v", err)
	}
	text := string(body)
	for _, needle := range []string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`xmlns="http://s3.amazonaws.com/doc/2006-03-01/"`,
		`<Prefix>raw/</Prefix>`,
		`<Key>transcoded</Key>`,
		`<Value>true</Value>`,
		`<Days>7</Days>`,
		`<Days>1</Days>`,
		`<AbortIncompleteMultipartUpload>`,
		`<DaysAfterInitiation>1</DaysAfterInitiation>`,
	} {
		if !strings.Contains(text, needle) {
			t.Fatalf("lifecycle XML missing %q:\n%s", needle, text)
		}
	}
	if strings.Count(text, "<Rule>") != 3 {
		t.Fatalf("expected 3 lifecycle rules, got %d:\n%s", strings.Count(text, "<Rule>"), text)
	}
	if _, err := BuildRawLifecycleXML(0, 1); err == nil {
		t.Fatalf("expected error for non-positive retention days")
	}
	if _, err := BuildRawLifecycleXML(7, 0); err == nil {
		t.Fatalf("expected error for non-positive transcoded days")
	}
}

func TestPutBucketLifecycle_SigV4HeadersAndXML(t *testing.T) {
	type captured struct {
		method   string
		path     string
		rawQuery string
		headers  http.Header
		body     []byte
	}
	requests := make(chan captured, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- captured{
			method:   r.Method,
			path:     r.URL.Path,
			rawQuery: r.URL.RawQuery,
			headers:  r.Header.Clone(),
			body:     body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := VODPipelineConfig{
		Endpoint:  server.URL,
		AccessKey: "minioadmin",
		SecretKey: "minioadmin",
		Region:    "us-east-1",
		RawBucket: "raw-upload",
	}
	client := NewS3MinioClient(cfg)
	if err := client.PutBucketLifecycle(context.Background(), "raw-upload", 7, 1); err != nil {
		t.Fatalf("PutBucketLifecycle failed: %v", err)
	}
	req := <-requests
	if req.method != http.MethodPut || req.path != "/raw-upload" || req.rawQuery != "lifecycle=" {
		t.Fatalf("unexpected request: method=%s path=%s query=%q", req.method, req.path, req.rawQuery)
	}
	auth := req.headers.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=minioadmin/") ||
		!strings.Contains(auth, "/us-east-1/s3/aws4_request") ||
		!strings.Contains(auth, "SignedHeaders=") || !strings.Contains(auth, "Signature=") {
		t.Fatalf("unexpected Authorization header: %q", auth)
	}
	if !strings.Contains(auth, "content-md5") || !strings.Contains(auth, "x-amz-date") ||
		!strings.Contains(auth, "x-amz-content-sha256") {
		t.Fatalf("SignedHeaders missing required S3 headers: %q", auth)
	}
	amzDate := req.headers.Get("X-Amz-Date")
	if len(amzDate) != 16 || !strings.HasSuffix(amzDate, "Z") {
		t.Fatalf("unexpected X-Amz-Date: %q", amzDate)
	}
	bodySum := sha256.Sum256(req.body)
	if got, want := req.headers.Get("X-Amz-Content-Sha256"), hex.EncodeToString(bodySum[:]); got != want {
		t.Fatalf("X-Amz-Content-Sha256 = %q, want %q", got, want)
	}
	md5Sum := md5.Sum(req.body)
	if got, want := req.headers.Get("Content-MD5"), base64.StdEncoding.EncodeToString(md5Sum[:]); got != want {
		t.Fatalf("Content-MD5 = %q, want %q", got, want)
	}
	if got := req.headers.Get("Content-Type"); got != "application/xml" {
		t.Fatalf("Content-Type = %q, want application/xml", got)
	}
	if !strings.Contains(string(req.body), "<DaysAfterInitiation>1</DaysAfterInitiation>") {
		t.Fatalf("unexpected lifecycle body:\n%s", string(req.body))
	}
}

func TestPutBucketLifecycle_ReturnsErrorOnNon2xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "malformed xml", http.StatusBadRequest)
	}))
	defer server.Close()
	client := NewS3MinioClient(VODPipelineConfig{
		Endpoint:  server.URL,
		AccessKey: "minioadmin",
		SecretKey: "minioadmin",
		Region:    "us-east-1",
	})
	if err := client.PutBucketLifecycle(context.Background(), "raw-upload", 7, 1); err == nil {
		t.Fatalf("expected error for non-2xx lifecycle response")
	}
}

func TestPutObjectTagging_SigV4HeadersAndXML(t *testing.T) {
	type captured struct {
		method   string
		path     string
		rawQuery string
		headers  http.Header
		body     []byte
	}
	requests := make(chan captured, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- captured{
			method:   r.Method,
			path:     r.URL.Path,
			rawQuery: r.URL.RawQuery,
			headers:  r.Header.Clone(),
			body:     body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewS3MinioClient(VODPipelineConfig{
		Endpoint:  server.URL,
		AccessKey: "minioadmin",
		SecretKey: "minioadmin",
		Region:    "us-east-1",
	})
	key := "raw/guest/vid_1.mp4"
	if err := client.PutObjectTagging(context.Background(), "raw-upload", key, map[string]string{"transcoded": "true"}); err != nil {
		t.Fatalf("PutObjectTagging failed: %v", err)
	}
	req := <-requests
	if req.method != http.MethodPut || req.path != "/raw-upload/"+key || req.rawQuery != "tagging=" {
		t.Fatalf("unexpected request: method=%s path=%s query=%q", req.method, req.path, req.rawQuery)
	}
	auth := req.headers.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") || !strings.Contains(auth, "content-md5") {
		t.Fatalf("unexpected Authorization header: %q", auth)
	}
	md5Sum := md5.Sum(req.body)
	if got, want := req.headers.Get("Content-MD5"), base64.StdEncoding.EncodeToString(md5Sum[:]); got != want {
		t.Fatalf("Content-MD5 = %q, want %q", got, want)
	}
	text := string(req.body)
	for _, needle := range []string{"<Tagging", "<TagSet>", "<Key>transcoded</Key>", "<Value>true</Value>"} {
		if !strings.Contains(text, needle) {
			t.Fatalf("tagging XML missing %q:\n%s", needle, text)
		}
	}
}

func TestTagRawTranscoded_BestEffort(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if r.Method != http.MethodPut || r.URL.Path != "/raw-upload/raw/guest/vid_1.mp4" || r.URL.RawQuery != "tagging=" {
			t.Errorf("unexpected tagging request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	act := NewVodTranscodeActivityWithConfig(VODPipelineConfig{
		Endpoint:  server.URL,
		AccessKey: "minioadmin",
		SecretKey: "minioadmin",
		Region:    "us-east-1",
		RawBucket: "raw-upload",
	})
	act.tagRawTranscoded(context.Background(), "/raw/guest/vid_1.mp4")
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("tagRawTranscoded calls = %d, want 1", gotCalls)
	}

	// Failing endpoint must not panic: best-effort tagging only logs.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	act2 := NewVodTranscodeActivityWithConfig(VODPipelineConfig{
		Endpoint:  failSrv.URL,
		AccessKey: "minioadmin",
		SecretKey: "minioadmin",
		Region:    "us-east-1",
		RawBucket: "raw-upload",
	})
	act2.tagRawTranscoded(context.Background(), "raw/guest/vid_2.mp4")
}

func TestReportSuccess_TagsRawObjectAfterCallbacks(t *testing.T) {
	tagRequests := make(chan string, 1)
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		tagRequests <- r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer s3Server.Close()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()
	gsrv := grpc.NewServer()
	fake := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	cfg := VODPipelineConfig{
		Endpoint:    s3Server.URL,
		AccessKey:   "minioadmin",
		SecretKey:   "minioadmin",
		Region:      "us-east-1",
		RawBucket:   "raw-upload",
		VodBucket:   "vod-media",
		VODGRPCAddr: lis.Addr().String(),
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	err = act.reportSuccess(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_tag_after_cb",
		RawObjectKey: "raw/guest/vid_tag_after_cb.mp4",
	}, &vodPipelineResult{
		DurationMs: 1000,
		Width:      1280,
		Height:     720,
		Codec:      "h264",
		CoverPath:  "/vod-media/vid_tag_after_cb/cover.jpg",
		SpritePath: "/vod-media/vid_tag_after_cb/sprite.jpg",
		Rungs:      []abrRung{{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"}},
	})
	if err != nil {
		t.Fatalf("reportSuccess failed: %v", err)
	}
	select {
	case req := <-tagRequests:
		want := "PUT /raw-upload/raw/guest/vid_tag_after_cb.mp4?tagging="
		if req != want {
			t.Fatalf("tagging request = %q, want %q", req, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("expected best-effort transcoded=true tagging after callbacks")
	}
}

func TestLoadVODPipelineConfigFromEnv_PhaseA(t *testing.T) {
	t.Setenv("VOD_FFMPEG_MODE", "host")
	t.Setenv("VOD_FFMPEG_DOCKER_CONTAINER", "")
	t.Setenv("VOD_MIN_FREE_BYTES", "")
	t.Setenv("VOD_MAX_SCRATCH_USAGE_RATIO", "")
	t.Setenv("VOD_SCRATCH_REAP_INTERVAL", "")
	t.Setenv("RAW_RETENTION_DAYS", "")
	t.Setenv("RAW_TRANSCODED_RETENTION_DAYS", "")

	cfg := LoadVODPipelineConfigFromEnv()
	if cfg.MinFreeScratchBytes != 4<<30 {
		t.Fatalf("MinFreeScratchBytes = %d, want %d", cfg.MinFreeScratchBytes, uint64(4<<30))
	}
	if cfg.MaxScratchUsageRatio != 0.85 {
		t.Fatalf("MaxScratchUsageRatio = %v, want 0.85", cfg.MaxScratchUsageRatio)
	}
	if cfg.ScratchReapInterval != 10*time.Minute {
		t.Fatalf("ScratchReapInterval = %v, want 10m", cfg.ScratchReapInterval)
	}
	if cfg.RawRetentionDays != 7 || cfg.RawTranscodedRetentionDays != 1 {
		t.Fatalf("unexpected retention defaults: raw=%d transcoded=%d", cfg.RawRetentionDays, cfg.RawTranscodedRetentionDays)
	}

	t.Setenv("VOD_MIN_FREE_BYTES", "5368709120")
	t.Setenv("VOD_MAX_SCRATCH_USAGE_RATIO", "0.75")
	t.Setenv("VOD_SCRATCH_REAP_INTERVAL", "5m")
	t.Setenv("RAW_RETENTION_DAYS", "14")
	t.Setenv("RAW_TRANSCODED_RETENTION_DAYS", "2")
	cfg = LoadVODPipelineConfigFromEnv()
	if cfg.MinFreeScratchBytes != 5368709120 || cfg.MaxScratchUsageRatio != 0.75 ||
		cfg.ScratchReapInterval != 5*time.Minute || cfg.RawRetentionDays != 14 ||
		cfg.RawTranscodedRetentionDays != 2 {
		t.Fatalf("unexpected config overrides: %+v", cfg)
	}

	// Invalid ratio and duration fall back to defaults.
	t.Setenv("VOD_MAX_SCRATCH_USAGE_RATIO", "not-a-ratio")
	t.Setenv("VOD_SCRATCH_REAP_INTERVAL", "bad")
	cfg = LoadVODPipelineConfigFromEnv()
	if cfg.MaxScratchUsageRatio != 0.85 || cfg.ScratchReapInterval != 10*time.Minute {
		t.Fatalf("invalid env values did not fall back: ratio=%v interval=%v", cfg.MaxScratchUsageRatio, cfg.ScratchReapInterval)
	}
}

func TestMinioCredentials_FailClosedUnlessDevDefaultsEnabled(t *testing.T) {
	t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", "")
	t.Setenv("MINIO_ACCESS_KEY", "")
	t.Setenv("MINIO_SECRET_KEY", "")

	cfg := LoadVODPipelineConfigFromEnv()
	if cfg.AccessKey != "" || cfg.SecretKey != "" {
		t.Fatalf("missing credentials must resolve to empty without dev defaults: %+v", cfg)
	}
	if err := ValidateMinioCredentials("", "", false); err == nil ||
		!strings.Contains(err.Error(), "MINIO_ACCESS_KEY") ||
		!strings.Contains(err.Error(), "MINIO_SECRET_KEY") {
		t.Fatalf("expected fail-fast error naming missing variables, got %v", err)
	}
	for _, flag := range []string{"true", "1"} {
		t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", flag)
		ak, sk := ResolveMinioCredentialsFromEnv()
		if ak != "minioadmin" || sk != "minioadmin" {
			t.Fatalf("flag=%q expected minioadmin fallback, got %q/%q", flag, ak, sk)
		}
		cfg = LoadVODPipelineConfigFromEnv()
		if cfg.AccessKey != "minioadmin" || cfg.SecretKey != "minioadmin" {
			t.Fatalf("flag=%q LoadVODPipelineConfigFromEnv fallback = %+v", flag, cfg)
		}
	}
	t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", "false")
	t.Setenv("MINIO_ACCESS_KEY", "ak")
	t.Setenv("MINIO_SECRET_KEY", "sk")
	if err := ValidateMinioCredentials("ak", "sk", false); err != nil {
		t.Fatalf("explicit credentials should validate, got %v", err)
	}
}

func TestScratchAdmissionGuard_CheckAdmission(t *testing.T) {
	baseCfg := VODPipelineConfig{
		WorkDir:              t.TempDir(),
		MinFreeScratchBytes:  1000,
		MaxScratchUsageRatio: 0.85,
	}

	t.Run("plenty of space passes without reaping", func(t *testing.T) {
		reaped := false
		guard := NewScratchAdmissionGuard(baseCfg)
		guard.statFn = func(string) (DiskSpaceStats, error) {
			return DiskSpaceStats{FreeBytes: 5000, TotalBytes: 10000}, nil
		}
		guard.reapFn = func(string, time.Duration, time.Time) (int, error) {
			reaped = true
			return 0, nil
		}
		if err := guard.CheckAdmission(context.Background()); err != nil {
			t.Fatalf("CheckAdmission failed: %v", err)
		}
		if reaped {
			t.Fatalf("reap should not be called when space is sufficient")
		}
	})

	t.Run("low space recovers after reaping", func(t *testing.T) {
		calls := 0
		reaped := 0
		guard := NewScratchAdmissionGuard(baseCfg)
		guard.statFn = func(string) (DiskSpaceStats, error) {
			calls++
			if calls == 1 {
				return DiskSpaceStats{FreeBytes: 100, TotalBytes: 10000}, nil
			}
			return DiskSpaceStats{FreeBytes: 5000, TotalBytes: 10000}, nil
		}
		guard.reapFn = func(string, time.Duration, time.Time) (int, error) {
			reaped++
			return 1, nil
		}
		if err := guard.CheckAdmission(context.Background()); err != nil {
			t.Fatalf("CheckAdmission should pass after reap: %v", err)
		}
		if calls != 2 || reaped != 1 {
			t.Fatalf("calls=%d reaped=%d, want 2 and 1", calls, reaped)
		}
	})

	t.Run("persistent low space returns retryable ScratchDiskPressure", func(t *testing.T) {
		reaped := 0
		calls := 0
		guard := NewScratchAdmissionGuard(baseCfg)
		guard.statFn = func(string) (DiskSpaceStats, error) {
			calls++
			return DiskSpaceStats{FreeBytes: 100, TotalBytes: 10000}, nil
		}
		guard.reapFn = func(string, time.Duration, time.Time) (int, error) {
			reaped++
			return 0, nil
		}
		err := guard.CheckAdmission(context.Background())
		if err == nil {
			t.Fatalf("expected ScratchDiskPressure error")
		}
		if !IsScratchDiskPressureError(err) {
			t.Fatalf("IsScratchDiskPressureError(%v) = false", err)
		}
		if !errors.Is(err, ErrScratchDiskPressure) {
			t.Fatalf("expected error to wrap ErrScratchDiskPressure: %v", err)
		}
		var appErr *temporal.ApplicationError
		if !errors.As(err, &appErr) {
			t.Fatalf("expected *temporal.ApplicationError, got %T", err)
		}
		if appErr.Type() != ScratchDiskPressureErrorType {
			t.Fatalf("application error type = %q, want %q", appErr.Type(), ScratchDiskPressureErrorType)
		}
		if appErr.NonRetryable() {
			t.Fatalf("ScratchDiskPressure error must be retryable")
		}
		if calls != 2 || reaped != 1 {
			t.Fatalf("calls=%d reaped=%d, want 2 and 1", calls, reaped)
		}
	})

	t.Run("usage ratio above 85 percent trips guard even with free bytes above min", func(t *testing.T) {
		cfg := VODPipelineConfig{
			WorkDir:              t.TempDir(),
			MinFreeScratchBytes:  100,
			MaxScratchUsageRatio: 0.85,
		}
		reaped := 0
		guard := NewScratchAdmissionGuard(cfg)
		guard.statFn = func(string) (DiskSpaceStats, error) {
			// 12% free => 88% used, above 85%, while free bytes (1200) > min (100).
			return DiskSpaceStats{FreeBytes: 1200, TotalBytes: 10000}, nil
		}
		guard.reapFn = func(string, time.Duration, time.Time) (int, error) {
			reaped++
			return 0, nil
		}
		err := guard.CheckAdmission(context.Background())
		if !IsScratchDiskPressureError(err) {
			t.Fatalf("expected ratio pressure error, got %v", err)
		}
		if reaped != 1 {
			t.Fatalf("reaped=%d, want 1", reaped)
		}
	})

	t.Run("usage at exactly 85 percent passes", func(t *testing.T) {
		cfg := VODPipelineConfig{
			WorkDir:              t.TempDir(),
			MinFreeScratchBytes:  100,
			MaxScratchUsageRatio: 0.85,
		}
		guard := NewScratchAdmissionGuard(cfg)
		guard.statFn = func(string) (DiskSpaceStats, error) {
			return DiskSpaceStats{FreeBytes: 1500, TotalBytes: 10000}, nil
		}
		if err := guard.CheckAdmission(context.Background()); err != nil {
			t.Fatalf("exactly 85%% usage should pass, got %v", err)
		}
	})
}

func TestCheckDiskSpace_RealDirectory(t *testing.T) {
	stats, err := CheckDiskSpace(t.TempDir())
	if err != nil {
		t.Fatalf("CheckDiskSpace failed: %v", err)
	}
	if stats.TotalBytes == 0 || stats.FreeBytes == 0 {
		t.Fatalf("expected positive disk stats, got %+v", stats)
	}
	if stats.FreeBytes > stats.TotalBytes {
		t.Fatalf("free bytes %d exceeds total %d", stats.FreeBytes, stats.TotalBytes)
	}
	ratio := stats.UsageRatio()
	if ratio < 0 || ratio > 1 {
		t.Fatalf("usage ratio out of range: %v", ratio)
	}
	// Non-existent nested path should resolve to the nearest existing parent.
	nested := filepath.Join(t.TempDir(), "does", "not", "exist")
	if _, err := CheckDiskSpace(nested); err != nil {
		t.Fatalf("CheckDiskSpace nested path failed: %v", err)
	}
}

func TestScratchReaperServer_GracefulLifecycle(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "vod-worker-vid_stale-1")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatalf("mkdir stale: %v", err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatalf("chtimes stale: %v", err)
	}
	cfg := VODPipelineConfig{
		WorkDir:              root,
		ScratchTTL:           time.Hour,
		ScratchReapInterval:  5 * time.Millisecond,
		MinFreeScratchBytes:  1,
		MaxScratchUsageRatio: 0.99,
	}
	guard := NewScratchAdmissionGuard(cfg)
	reapCalls := make(chan struct{}, 4)
	origReap := guard.reapFn
	guard.reapFn = func(workDir string, maxAge time.Duration, now time.Time) (int, error) {
		n, err := origReap(workDir, maxAge, now)
		select {
		case reapCalls <- struct{}{}:
		default:
		}
		return n, err
	}
	guard.statFn = func(string) (DiskSpaceStats, error) {
		return DiskSpaceStats{FreeBytes: 5000, TotalBytes: 10000}, nil
	}
	srv := NewScratchReaperServerWithGuard(guard, cfg.ScratchReapInterval)
	startErr := make(chan error, 1)
	go func() { startErr <- srv.Start(context.Background()) }()
	select {
	case <-reapCalls:
	case <-time.After(3 * time.Second):
		t.Fatalf("scratch reaper did not run")
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Start did not return after Stop")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale scratch dir should have been reaped, stat err=%v", err)
	}
}

func TestExecute_ScratchDiskPressureDoesNotReportFailure(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()
	gsrv := grpc.NewServer()
	fake := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	cfg := VODPipelineConfig{
		Endpoint:             "http://127.0.0.1:1",
		AccessKey:            "minioadmin",
		SecretKey:            "minioadmin",
		Region:               "us-east-1",
		RawBucket:            "raw-upload",
		VodBucket:            "vod-media",
		VODGRPCAddr:          lis.Addr().String(),
		MinFreeScratchBytes:  4 << 30,
		MaxScratchUsageRatio: 0.85,
	}
	act := NewVodTranscodeActivityWithConfig(cfg)
	act.guard = NewScratchAdmissionGuard(cfg).
		WithStatFn(func(string) (DiskSpaceStats, error) {
			return DiskSpaceStats{FreeBytes: 1024, TotalBytes: 1 << 40}, nil
		}).
		WithReapFn(func(string, time.Duration, time.Time) (int, error) { return 0, nil })

	err = act.Execute(context.Background(), biz.VodTranscodeInput{
		VideoID:      "vid_pressure",
		RawObjectKey: "raw/guest/pressure.mp4",
	})
	if !IsScratchDiskPressureError(err) {
		t.Fatalf("expected ScratchDiskPressure error, got %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.transcode != nil {
		t.Fatalf("pressure failure must not report FAILED to media-vod: %+v", fake.transcode)
	}
}

func TestBuildMOTCMAFArgs_TwoTranscodedRungs(t *testing.T) {
	rungs := []abrRung{
		{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, CopyVideo: true, Codec: "h264"},
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	args := buildMOTCMAFArgs("input.mp4", rungs, "superfast")
	if len(args) == 0 {
		t.Fatalf("buildMOTCMAFArgs returned nil")
	}
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"-filter_complex [0:v]split=2[v0][v1];[v0]scale=-2:720[out0];[v1]scale=-2:480[out1]",
		"-map [out0] -map 0:a:0?",
		"-map [out1] -map 0:a:0?",
		"-c:v libx264 -preset superfast",
		"-b:v 2500k", "-maxrate 2875k", "-bufsize 5000k",
		"-b:v 1000k", "-maxrate 1150k", "-bufsize 2000k",
		"-g 48 -keyint_min 48 -sc_threshold 0 -force_key_frames expr:gte(t,n_forced*6)",
		"-f hls",
		"-hls_segment_type fmp4",
		"-hls_fmp4_init_filename init.mp4",
		"-hls_segment_filename 720p/seg_%03d.m4s", "720p/index.m3u8",
		"-hls_segment_filename 480p/seg_%03d.m4s", "480p/index.m3u8",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("MOT args missing %q:\n%s", needle, joined)
		}
	}
	if strings.Count(joined, "-f hls") != 2 {
		t.Fatalf("expected two -f hls outputs, got %d:\n%s", strings.Count(joined, "-f hls"), joined)
	}
	if strings.Count(joined, "-force_key_frames expr:gte(t,n_forced*6)") != 2 {
		t.Fatalf("expected keyframe alignment on both outputs:\n%s", joined)
	}
	if strings.Contains(joined, "1080p") {
		t.Fatalf("stream-copy rung should not be emitted by MOT args:\n%s", joined)
	}
	if args := buildMOTCMAFArgs("input.mp4", rungs[1:2], "superfast"); args != nil {
		t.Fatalf("single transcoded rung should disable MOT, got %v", args)
	}
	if args := buildMOTCMAFArgs("input.mp4", rungs[:1], "superfast"); args != nil {
		t.Fatalf("only copy rung should disable MOT, got %v", args)
	}
	bad := []abrRung{
		{Quality: "720p", Height: 720, BitrateKbps: 2500},
		{Quality: "480p", Height: 0, BitrateKbps: 1000},
	}
	if args := buildMOTCMAFArgs("input.mp4", bad, "superfast"); args != nil {
		t.Fatalf("invalid rung height should disable MOT, got %v", args)
	}
}

func TestEncodeMOTRungs_MOTFailureFallsBackToPerRung(t *testing.T) {
	cmafDir := filepath.Join(t.TempDir(), "out")
	rungs := []abrRung{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
	}
	meta := probeMetadata{Width: 1280, Height: 720, Codec: "h264"}

	t.Run("falls back after MOT failure and cleans partial rung dirs", func(t *testing.T) {
		var mu sync.Mutex
		var calls []string
		runner := &ffmpegRunner{cfg: VODPipelineConfig{FFmpegBin: "ffmpeg", FFmpegPreset: "superfast"}}
		runner.runInDirFn = func(_ context.Context, workDir string, ffmpegArgs ...string) ([]byte, error) {
			joined := strings.Join(ffmpegArgs, " ")
			mu.Lock()
			calls = append(calls, joined)
			mu.Unlock()
			if strings.Contains(joined, "-filter_complex") {
				// Simulate a partially-written rung that must be cleaned up.
				junkDir := filepath.Join(workDir, "720p")
				_ = os.MkdirAll(junkDir, 0o755)
				_ = os.WriteFile(filepath.Join(junkDir, "junk.m4s"), []byte("partial"), 0o644)
				return nil, fmt.Errorf("simulated MOT failure")
			}
			return []byte("ok"), nil
		}
		if err := encodeMOTRungs(context.Background(), runner, cmafDir, "input.mp4", meta, rungs, "superfast"); err != nil {
			t.Fatalf("encodeMOTRungs fallback failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(calls) != 3 {
			t.Fatalf("expected 1 MOT attempt + 2 per-rung fallbacks, got %d: %v", len(calls), calls)
		}
		if !strings.Contains(calls[0], "-filter_complex") {
			t.Fatalf("first call should be MOT split command: %s", calls[0])
		}
		if !strings.Contains(calls[1], "-vf scale=-2:720") || !strings.Contains(calls[1], "720p/index.m3u8") {
			t.Fatalf("second call should be 720p single rung: %s", calls[1])
		}
		if !strings.Contains(calls[2], "-vf scale=-2:480") || !strings.Contains(calls[2], "480p/index.m3u8") {
			t.Fatalf("third call should be 480p single rung: %s", calls[2])
		}
		if _, err := os.Stat(filepath.Join(cmafDir, "720p", "junk.m4s")); !os.IsNotExist(err) {
			t.Fatalf("partial MOT output should have been removed before fallback, stat err=%v", err)
		}
		for _, quality := range []string{"720p", "480p"} {
			if stat, err := os.Stat(filepath.Join(cmafDir, quality)); err != nil || !stat.IsDir() {
				t.Fatalf("fallback rung dir %s missing: %v", quality, err)
			}
		}
	})

	t.Run("uses single MOT command on success plus individual copy rung", func(t *testing.T) {
		var mu sync.Mutex
		var calls []string
		runner := &ffmpegRunner{cfg: VODPipelineConfig{FFmpegBin: "ffmpeg", FFmpegPreset: "superfast"}}
		runner.runInDirFn = func(_ context.Context, _ string, ffmpegArgs ...string) ([]byte, error) {
			mu.Lock()
			calls = append(calls, strings.Join(ffmpegArgs, " "))
			mu.Unlock()
			return []byte("ok"), nil
		}
		mixed := []abrRung{
			{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, CopyVideo: true, Codec: "h264"},
			{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: "h264"},
			{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: "h264"},
		}
		meta1080 := probeMetadata{Width: 1920, Height: 1080, Codec: "h264"}
		successDir := filepath.Join(t.TempDir(), "out")
		if err := encodeMOTRungs(context.Background(), runner, successDir, "input.mp4", meta1080, mixed, "superfast"); err != nil {
			t.Fatalf("encodeMOTRungs failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(calls) != 2 {
			t.Fatalf("expected copy rung + 1 MOT call, got %d: %v", len(calls), calls)
		}
		if !strings.Contains(calls[0], "-c:v copy") || !strings.Contains(calls[0], "1080p/index.m3u8") {
			t.Fatalf("first call should be 1080p stream copy: %s", calls[0])
		}
		if !strings.Contains(calls[1], "[0:v]split=2[v0][v1]") {
			t.Fatalf("second call should be MOT split: %s", calls[1])
		}
	})
}
