package storage

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/example/media-platform/internal/video/config"
)

func TestPresignPutPart_UsesPublicHostAndPathPrefix(t *testing.T) {
	store, err := New(config.MinIO{
		Endpoint:       "127.0.0.1:9000",
		PublicEndpoint: "https://cdn.example.com/media",
		AccessKey:      "minioadmin",
		SecretKey:      "minioadmin",
		Bucket:         "media",
		Region:         "us-east-1",
	})
	if err != nil {
		t.Fatalf("New storage error: %v", err)
	}

	rawURL, err := store.PresignPutPart(context.Background(), "video/original/12/source.mp4", "upload-xyz", 3, 10*time.Minute)
	if err != nil {
		t.Fatalf("PresignPutPart error: %v", err)
	}

	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("invalid presigned URL %q: %v", rawURL, err)
	}
	if parsed.Scheme != "https" || parsed.Host != "cdn.example.com" {
		t.Fatalf("unexpected scheme/host: %s://%s", parsed.Scheme, parsed.Host)
	}
	if parsed.Path != "/media/media/video/original/12/source.mp4" {
		t.Fatalf("unexpected path: %s", parsed.Path)
	}
	q := parsed.Query()
	if q.Get("uploadId") != "upload-xyz" || q.Get("partNumber") != "3" {
		t.Fatalf("missing uploadId/partNumber query: %s", parsed.RawQuery)
	}
	if !strings.Contains(parsed.RawQuery, "X-Amz-Signature=") {
		t.Fatalf("missing X-Amz-Signature query: %s", parsed.RawQuery)
	}
}
