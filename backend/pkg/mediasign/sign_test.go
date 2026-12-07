package mediasign

import (
	"net/url"
	"testing"
	"time"
)

func TestSignAndVerifyVODHLS(t *testing.T) {
	cfg := Config{
		Enabled: true,
		Secret:  "edge-media-secret-123",
		TTL:     time.Hour,
	}
	now := time.Unix(1700000000, 0)

	masterSigned := cfg.SignHLSURL("https://vod.example.com/media/video/hls/12/34/master.m3u8", now)
	u, err := url.Parse(masterSigned)
	if err != nil {
		t.Fatalf("parse signed url: %v", err)
	}
	q := u.Query()
	prefix := q.Get("prefix")
	exp := q.Get("exp")
	sign := q.Get("sign")

	if prefix != "/media/video/hls/12/34/" {
		t.Fatalf("unexpected prefix: %q", prefix)
	}
	// 子索引和分片必须可用同一签名放行
	if !cfg.Verify("/media/video/hls/12/34/720p/0.ts", prefix, exp, sign, now.Add(10*time.Minute)) {
		t.Fatal("expected segment within signed prefix to verify")
	}
	// 跨视频越权访问必须拦截
	if cfg.Verify("/media/video/hls/99/1/master.m3u8", prefix, exp, sign, now.Add(10*time.Minute)) {
		t.Fatal("expected cross-video path to be rejected")
	}
	// 过期后必须拦截
	if cfg.Verify("/media/video/hls/12/34/master.m3u8", prefix, exp, sign, now.Add(2*time.Hour)) {
		t.Fatal("expected expired signature to fail")
	}
}

func TestSignDisabledReturnsOriginalURL(t *testing.T) {
	cfg := Config{Enabled: false, Secret: "x"}
	raw := "http://localhost:9000/media/video/hls/1/master.m3u8"
	if got := cfg.SignHLSURL(raw, time.Now()); got != raw {
		t.Fatalf("expected original url when disabled, got %q", got)
	}
}
