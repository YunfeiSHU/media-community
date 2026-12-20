package data

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPresignS3URL_SigV4Format(t *testing.T) {
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	signed, err := PresignS3URL(
		http.MethodPut,
		"http://127.0.0.1:9000",
		"minioadmin",
		"minioadmin",
		"us-east-1",
		"raw-upload",
		"raw/guest/vid_123.mp4",
		15*time.Minute,
		now,
	)
	if err != nil {
		t.Fatalf("PresignS3URL failed: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if u.Host != "127.0.0.1:9000" || u.Path != "/raw-upload/raw/guest/vid_123.mp4" {
		t.Fatalf("unexpected url base: %s", signed)
	}
	q := u.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("missing X-Amz-Algorithm: %s", signed)
	}
	if !strings.HasPrefix(q.Get("X-Amz-Credential"), "minioadmin/20261217/us-east-1/s3/aws4_request") {
		t.Fatalf("unexpected X-Amz-Credential: %s", q.Get("X-Amz-Credential"))
	}
	if q.Get("X-Amz-Date") != "20261217T140000Z" || q.Get("X-Amz-Expires") != "900" {
		t.Fatalf("unexpected date/expires: %s", signed)
	}
	if len(q.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("expected 64-hex sigv4 signature, got %q", q.Get("X-Amz-Signature"))
	}
}

func TestParseFFmpegProbeOutput(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "probe.log")
	sample := `
Input #0, mov,mp4,m4a,3gp,3g2,mj2, from 'input.mp4':
  Duration: 01:39:06.35, start: 0.000000, bitrate: 2569 kb/s
  Stream #0:0[0x1]: Video: h264 (High), yuv420p(progressive), 1920x1080 [SAR 1:1 DAR 16:9], 2246 kb/s
`
	if err := os.WriteFile(tmp, []byte(sample), 0o600); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	meta := parseFFmpegProbeOutput(tmp)
	if meta.durationMs != 5946350 {
		t.Fatalf("expected 5946350 ms, got %d", meta.durationMs)
	}
	if meta.width != 1920 || meta.height != 1080 || meta.codec != "h264" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
}

func TestMinioCredentials_FailClosedUnlessDevDefaultsEnabled(t *testing.T) {
	t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", "")
	t.Setenv("MINIO_ACCESS_KEY", "")
	t.Setenv("MINIO_SECRET_KEY", "")

	cfg := LoadMinioConfigFromEnv()
	if cfg.AccessKey != "" || cfg.SecretKey != "" {
		t.Fatalf("missing credentials must resolve to empty without dev defaults: %+v", cfg)
	}
	if err := ValidateMinioCredentials("", "", false); err == nil ||
		!strings.Contains(err.Error(), "MINIO_ACCESS_KEY") ||
		!strings.Contains(err.Error(), "MINIO_SECRET_KEY") {
		t.Fatalf("expected fail-fast error naming missing variables, got %v", err)
	}
	if err := ValidateMinioCredentials("ak", "", false); err == nil || !strings.Contains(err.Error(), "MINIO_SECRET_KEY") {
		t.Fatalf("expected missing secret error, got %v", err)
	}
	if err := ValidateMinioCredentials("", "", true); err != nil {
		t.Fatalf("allowInsecureDefaults=true should accept empty credentials, got %v", err)
	}

	for _, flag := range []string{"true", "TRUE", "1"} {
		t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", flag)
		ak, sk := ResolveMinioCredentialsFromEnv()
		if ak != "minioadmin" || sk != "minioadmin" {
			t.Fatalf("flag=%q expected minioadmin fallback, got %q/%q", flag, ak, sk)
		}
		cfg = LoadMinioConfigFromEnv()
		if cfg.AccessKey != "minioadmin" || cfg.SecretKey != "minioadmin" {
			t.Fatalf("flag=%q LoadMinioConfigFromEnv fallback = %+v", flag, cfg)
		}
	}
	t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", "false")
	t.Setenv("MINIO_ACCESS_KEY", "ak")
	t.Setenv("MINIO_SECRET_KEY", "sk")
	ak, sk := ResolveMinioCredentialsFromEnv()
	if ak != "ak" || sk != "sk" {
		t.Fatalf("explicit credentials not used: %q/%q", ak, sk)
	}
	if err := ValidateMinioCredentials(ak, sk, false); err != nil {
		t.Fatalf("explicit credentials should validate, got %v", err)
	}
}
