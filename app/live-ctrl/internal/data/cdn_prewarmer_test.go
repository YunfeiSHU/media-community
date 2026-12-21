package data

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordedPrewarmRequest struct {
	Path     string
	RawQuery string
	CacheKey string
}

type prewarmRecorder struct {
	mu       sync.Mutex
	requests []recordedPrewarmRequest
}

func (r *prewarmRecorder) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, recordedPrewarmRequest{
		Path:     req.URL.Path,
		RawQuery: req.URL.RawQuery,
		CacheKey: req.Header.Get(cdnCacheKeyHeader),
	})
}

func (r *prewarmRecorder) snapshot() []recordedPrewarmRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedPrewarmRequest(nil), r.requests...)
}

func TestHTTPCDNPrewarmer_PrewarmsPlaylistAndLatestSegment(t *testing.T) {
	rec := &prewarmRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		rec.record(req)
		switch req.URL.Path {
		case "/live/room_1_720p.m3u8":
			_, _ = io.WriteString(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-VERSION:3",
				"#EXT-X-TARGETDURATION:2",
				"#EXTINF:2.0,",
				"room_1_720p_0001.ts",
				"#EXTINF:2.0,",
				"room_1_720p_0002.ts?token=ignored",
			}, "\n"))
		case "/live/room_1_480p.m3u8":
			_, _ = io.WriteString(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-VERSION:3",
				"#EXT-X-MAP:URI=\"init.mp4\"",
				"#EXTINF:2.0,",
				"/live/segments/room_1_480p_0001.m4s",
			}, "\n"))
		case "/live/room_1_720p_0002.ts", "/live/segments/room_1_480p_0001.m4s":
			_, _ = io.WriteString(w, "media-bytes")
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()

	prewarmer := NewHTTPCDNPrewarmer([]string{server.URL})
	prewarmer.RetryDelay = 0
	prewarmer.Timeout = time.Second

	ctx := context.Background()
	if err := prewarmer.PrewarmLiveStreams(ctx, "live", []string{"room_1_720p", "room_1_480p"}); err != nil {
		t.Fatalf("PrewarmLiveStreams failed: %v", err)
	}

	requests := rec.snapshot()
	if len(requests) != 4 {
		t.Fatalf("expected 4 prewarm GETs (2 playlists + 2 latest segments), got %d: %+v", len(requests), requests)
	}
	seen := make(map[string]recordedPrewarmRequest, len(requests))
	for _, request := range requests {
		seen[request.Path] = request
		if request.CacheKey != request.Path {
			t.Fatalf("X-CDN-Cache-Key for %s = %q, want %q", request.Path, request.CacheKey, request.Path)
		}
	}
	for _, want := range []string{
		"/live/room_1_720p.m3u8",
		"/live/room_1_720p_0002.ts",
		"/live/room_1_480p.m3u8",
		"/live/segments/room_1_480p_0001.m4s",
	} {
		if _, ok := seen[want]; !ok {
			t.Fatalf("missing prewarm request for %s: %+v", want, requests)
		}
	}
	if _, ok := seen["/live/room_1_720p_0001.ts"]; ok {
		t.Fatalf("older segment must not be prewarmed: %+v", requests)
	}
	if got := seen["/live/room_1_720p_0002.ts"].RawQuery; got != "token=ignored" {
		t.Fatalf("segment query should be preserved on request, got %q", got)
	}
	if got := seen["/live/room_1_720p_0002.ts"].CacheKey; got != "/live/room_1_720p_0002.ts" {
		t.Fatalf("segment cache key = %q, want query-stripped canonical path", got)
	}
}

func TestHTTPCDNPrewarmer_RetriesPlaylistAndSegment(t *testing.T) {
	var playlistCalls atomic.Int32
	var segmentCalls atomic.Int32
	var badHeader atomic.Bool
	rec := &prewarmRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get(cdnCacheKeyHeader) == "" {
			badHeader.Store(true)
		}
		rec.record(req)
		switch req.URL.Path {
		case "/live/room_retry_720p.m3u8":
			if playlistCalls.Add(1) < 3 {
				http.Error(w, "transient", http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:2.0,\nseg_0001.ts\n")
		case "/live/seg_0001.ts":
			if segmentCalls.Add(1) < 2 {
				http.Error(w, "transient", http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, "segment")
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()

	prewarmer := NewHTTPCDNPrewarmer([]string{server.URL})
	prewarmer.MaxAttempts = 3
	prewarmer.RetryDelay = time.Millisecond
	prewarmer.Timeout = time.Second

	if err := prewarmer.PrewarmLiveStreams(context.Background(), "live", []string{"room_retry_720p"}); err != nil {
		t.Fatalf("PrewarmLiveStreams with retries failed: %v", err)
	}
	if got := playlistCalls.Load(); got != 3 {
		t.Fatalf("playlist attempts = %d, want 3", got)
	}
	if got := segmentCalls.Load(); got != 2 {
		t.Fatalf("segment attempts = %d, want 2", got)
	}
	if badHeader.Load() {
		t.Fatalf("every prewarm request must include %s", cdnCacheKeyHeader)
	}
	requests := rec.snapshot()
	seenPlaylistKey := false
	seenSegmentKey := false
	for _, request := range requests {
		switch request.Path {
		case "/live/room_retry_720p.m3u8":
			seenPlaylistKey = seenPlaylistKey || request.CacheKey == "/live/room_retry_720p.m3u8"
		case "/live/seg_0001.ts":
			seenSegmentKey = seenSegmentKey || request.CacheKey == "/live/seg_0001.ts"
		}
	}
	if !seenPlaylistKey || !seenSegmentKey {
		t.Fatalf("missing canonical cache keys in %+v", requests)
	}
}

func TestHTTPCDNPrewarmer_RetryExhaustionAndContextCancel(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		http.Error(w, "always failing", http.StatusBadGateway)
	}))
	defer server.Close()

	prewarmer := NewHTTPCDNPrewarmer([]string{server.URL})
	prewarmer.MaxAttempts = 2
	prewarmer.RetryDelay = 0
	prewarmer.Timeout = time.Second
	if err := prewarmer.PrewarmLiveStreams(context.Background(), "live", []string{"room_fail_720p"}); err == nil {
		t.Fatalf("expected error after retry exhaustion")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	prewarmer.MaxAttempts = 5
	if err := prewarmer.PrewarmLiveStreams(ctx, "live", []string{"room_canceled_720p"}); err == nil {
		t.Fatalf("expected context cancellation error")
	}
}

func TestHTTPCDNPrewarmer_EnvBasesAndFallbacks(t *testing.T) {
	t.Run("comma separated bases fan out", func(t *testing.T) {
		var hits atomic.Int32
		newServer := func() *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				hits.Add(1)
				if strings.HasSuffix(req.URL.Path, ".m3u8") {
					_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:2.0,\nseg.ts\n")
					return
				}
				_, _ = io.WriteString(w, "bytes")
			}))
		}
		first := newServer()
		defer first.Close()
		second := newServer()
		defer second.Close()

		t.Setenv("LIVE_CDN_PREWARM_BASES", first.URL+", "+second.URL+"/")
		prewarmer := NewHTTPCDNPrewarmerFromEnv()
		prewarmer.RetryDelay = 0
		if len(prewarmer.Bases) != 2 {
			t.Fatalf("bases = %v, want 2 entries", prewarmer.Bases)
		}
		if err := prewarmer.PrewarmLiveStreams(context.Background(), "live", []string{"room_env_720p"}); err != nil {
			t.Fatalf("PrewarmLiveStreams failed: %v", err)
		}
		if got := hits.Load(); got != 4 {
			t.Fatalf("expected 2 bases x (playlist + segment) = 4 hits, got %d", got)
		}
	})

	t.Run("fallback order", func(t *testing.T) {
		t.Setenv("LIVE_CDN_PREWARM_BASES", "  , ")
		t.Setenv("SRS_HTTP_URL", "http://srs-http.internal:8080/")
		if bases := prewarmBasesFromEnv(); len(bases) != 1 || bases[0] != "http://srs-http.internal:8080" {
			t.Fatalf("SRS_HTTP_URL fallback = %v", bases)
		}

		t.Setenv("SRS_HTTP_URL", "")
		if bases := prewarmBasesFromEnv(); len(bases) != 1 || bases[0] != defaultCDNPrewarmBaseURL {
			t.Fatalf("default fallback = %v", bases)
		}
	})
}
