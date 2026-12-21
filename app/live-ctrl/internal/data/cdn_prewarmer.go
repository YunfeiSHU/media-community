package data

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/media-project/media-project/pkg/cdn"
)

const (
	defaultCDNPrewarmBaseURL   = "http://127.0.0.1:8080"
	defaultCDNPrewarmTimeout   = 2 * time.Second
	defaultCDNPrewarmAttempts  = 3
	defaultCDNPrewarmRetryWait = 100 * time.Millisecond
	maxCDNPrewarmBodyBytes     = 8 << 20
	cdnCacheKeyHeader          = "X-CDN-Cache-Key"
)

// HTTPCDNPrewarmer pre-fetches live HLS playlists and their newest media
// segments through CDN edge bases so new viewers hit a warm cache.
type HTTPCDNPrewarmer struct {
	Bases       []string
	Client      *http.Client
	Timeout     time.Duration
	MaxAttempts int
	RetryDelay  time.Duration
}

// NewHTTPCDNPrewarmer constructs a prewarmer for the supplied CDN base URLs.
func NewHTTPCDNPrewarmer(bases []string) *HTTPCDNPrewarmer {
	return &HTTPCDNPrewarmer{
		Bases:       normalizePrewarmBases(bases),
		Client:      &http.Client{},
		Timeout:     defaultCDNPrewarmTimeout,
		MaxAttempts: defaultCDNPrewarmAttempts,
		RetryDelay:  defaultCDNPrewarmRetryWait,
	}
}

// NewHTTPCDNPrewarmerFromEnv builds a prewarmer from LIVE_CDN_PREWARM_BASES,
// falling back to SRS_HTTP_URL and finally the local SRS HTTP endpoint.
func NewHTTPCDNPrewarmerFromEnv() *HTTPCDNPrewarmer {
	return NewHTTPCDNPrewarmer(prewarmBasesFromEnv())
}

func prewarmBasesFromEnv() []string {
	if bases := normalizePrewarmBases(strings.Split(os.Getenv("LIVE_CDN_PREWARM_BASES"), ",")); len(bases) > 0 {
		return bases
	}
	if srsHTTPURL := strings.TrimSpace(os.Getenv("SRS_HTTP_URL")); srsHTTPURL != "" {
		if bases := normalizePrewarmBases([]string{srsHTTPURL}); len(bases) > 0 {
			return bases
		}
	}
	return []string{defaultCDNPrewarmBaseURL}
}

func normalizePrewarmBases(raw []string) []string {
	bases := make([]string, 0, len(raw))
	for _, base := range raw {
		base = strings.TrimSpace(base)
		base = strings.TrimRight(base, "/")
		if base == "" {
			continue
		}
		bases = append(bases, base)
	}
	return bases
}

func (p *HTTPCDNPrewarmer) bases() []string {
	if p != nil {
		if bases := normalizePrewarmBases(p.Bases); len(bases) > 0 {
			return bases
		}
	}
	return []string{defaultCDNPrewarmBaseURL}
}

func (p *HTTPCDNPrewarmer) timeout() time.Duration {
	if p != nil && p.Timeout > 0 {
		return p.Timeout
	}
	return defaultCDNPrewarmTimeout
}

func (p *HTTPCDNPrewarmer) maxAttempts() int {
	if p != nil && p.MaxAttempts > 0 {
		return p.MaxAttempts
	}
	return defaultCDNPrewarmAttempts
}

func (p *HTTPCDNPrewarmer) retryDelay() time.Duration {
	if p != nil && p.RetryDelay > 0 {
		return p.RetryDelay
	}
	return 0
}

func (p *HTTPCDNPrewarmer) httpClient() *http.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return http.DefaultClient
}

// PrewarmLiveStreams fetches each stream's HLS playlist and newest segment
// from every configured CDN base. Individual failures are joined and returned
// after all attempts complete; the caller may safely ignore them.
func (p *HTTPCDNPrewarmer) PrewarmLiveStreams(ctx context.Context, app string, streams []string) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	app = strings.TrimSpace(app)
	if app == "" {
		return fmt.Errorf("cdn prewarm: app is required")
	}
	cleanedStreams := make([]string, 0, len(streams))
	for _, stream := range streams {
		stream = strings.TrimSpace(stream)
		if stream != "" {
			cleanedStreams = append(cleanedStreams, stream)
		}
	}
	if len(cleanedStreams) == 0 {
		return nil
	}

	var errs []error
	for _, base := range p.bases() {
		for _, stream := range cleanedStreams {
			playlistURL := fmt.Sprintf("%s/%s/%s.m3u8", base, url.PathEscape(app), url.PathEscape(stream))
			body, err := p.getWithRetry(ctx, playlistURL)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			segmentRef := latestHLSSegmentURI(body)
			if segmentRef == "" {
				continue
			}
			segmentURL, err := resolvePrewarmURL(playlistURL, segmentRef)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if _, err := p.getWithRetry(ctx, segmentURL); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (p *HTTPCDNPrewarmer) getWithRetry(ctx context.Context, rawURL string) ([]byte, error) {
	cacheKey, err := cdn.NormalizeCacheKey(rawURL)
	if err != nil {
		return nil, fmt.Errorf("cdn prewarm: normalize cache key for %s: %w", rawURL, err)
	}
	client := p.httpClient()
	timeout := p.timeout()
	attempts := p.maxAttempts()
	delay := p.retryDelay()
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			if err := waitPrewarmRetry(ctx, delay); err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("cdn prewarm: build request for %s: %w", rawURL, err)
		}
		req.Header.Set(cdnCacheKeyHeader, cacheKey)
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = fmt.Errorf("cdn prewarm: GET %s: %w", rawURL, err)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCDNPrewarmBodyBytes))
		_ = resp.Body.Close()
		cancel()
		if readErr != nil {
			lastErr = fmt.Errorf("cdn prewarm: read %s: %w", rawURL, readErr)
			continue
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			lastErr = fmt.Errorf("cdn prewarm: GET %s: unexpected status %d", rawURL, resp.StatusCode)
			continue
		}
		return body, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("cdn prewarm: GET %s exhausted retries", rawURL)
	}
	return nil, lastErr
}

func waitPrewarmRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func resolvePrewarmURL(playlistURL, ref string) (string, error) {
	base, err := url.Parse(playlistURL)
	if err != nil {
		return "", fmt.Errorf("cdn prewarm: parse playlist url %q: %w", playlistURL, err)
	}
	reference, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", fmt.Errorf("cdn prewarm: parse segment uri %q: %w", ref, err)
	}
	return base.ResolveReference(reference).String(), nil
}

func latestHLSSegmentURI(body []byte) string {
	var latest string
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), maxCDNPrewarmBodyBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pathPart := line
		if idx := strings.IndexAny(pathPart, "?#"); idx >= 0 {
			pathPart = pathPart[:idx]
		}
		lower := strings.ToLower(pathPart)
		if strings.HasSuffix(lower, ".ts") || strings.HasSuffix(lower, ".m4s") {
			latest = line
		}
	}
	return latest
}
