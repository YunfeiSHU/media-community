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
	"strings"
	"sync"
	"time"

	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/biz"
)

const (
	defaultKMSProxyTimeout = 3 * time.Second
	maxKMSResponseBytes    = 8 << 20
)

// MemoryPlayTokenStore is a concurrency-safe in-memory PlayTokenStore.
type playTokenEntry struct {
	expiresAt time.Time
	videoID   string
}

type MemoryPlayTokenStore struct {
	mu     sync.Mutex
	tokens map[string]playTokenEntry
	nowFn  func() time.Time
}

var _ biz.PlayTokenStore = (*MemoryPlayTokenStore)(nil)
var _ biz.BoundPlayTokenStore = (*MemoryPlayTokenStore)(nil)

// NewMemoryPlayTokenStore constructs an empty MemoryPlayTokenStore.
func NewMemoryPlayTokenStore() *MemoryPlayTokenStore {
	return &MemoryPlayTokenStore{
		tokens: make(map[string]playTokenEntry),
		nowFn:  time.Now,
	}
}

// WithClock overrides the clock used for TTL validation.
func (s *MemoryPlayTokenStore) WithClock(nowFn func() time.Time) *MemoryPlayTokenStore {
	if nowFn != nil {
		s.nowFn = nowFn
	}
	return s
}

func (s *MemoryPlayTokenStore) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// SaveOneTimeToken stores a token that expires after ttl.
func (s *MemoryPlayTokenStore) SaveOneTimeToken(_ context.Context, token string, ttl time.Duration) error {
	if token == "" {
		return fmt.Errorf("drm: play token is required")
	}
	if ttl <= 0 {
		return fmt.Errorf("drm: play token ttl must be positive")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.purgeExpiredLocked(now)
	s.tokens[token] = playTokenEntry{expiresAt: now.Add(ttl)}
	return nil
}

// SaveBoundPlayToken stores a token bound to the video_id that issued it.
func (s *MemoryPlayTokenStore) SaveBoundPlayToken(_ context.Context, token, videoID string, ttl time.Duration) error {
	if token == "" {
		return fmt.Errorf("drm: play token is required")
	}
	if strings.TrimSpace(videoID) == "" {
		return fmt.Errorf("drm: video_id is required to bind play token")
	}
	if ttl <= 0 {
		return fmt.Errorf("drm: play token ttl must be positive")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.purgeExpiredLocked(now)
	s.tokens[token] = playTokenEntry{expiresAt: now.Add(ttl), videoID: videoID}
	return nil
}

// ConsumeOneTimeToken atomically validates TTL and burns the token if valid.
func (s *MemoryPlayTokenStore) ConsumeOneTimeToken(_ context.Context, token string) (bool, error) {
	if token == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.purgeExpiredLocked(now)
	if _, ok := s.tokens[token]; !ok {
		return false, nil
	}
	delete(s.tokens, token)
	return true, nil
}

// ConsumeBoundPlayToken atomically validates TTL and video_id binding and burns
// the token only when both match. A mismatched video_id leaves the token intact
// and returns false.
func (s *MemoryPlayTokenStore) ConsumeBoundPlayToken(_ context.Context, token, videoID string) (bool, error) {
	if token == "" || strings.TrimSpace(videoID) == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.purgeExpiredLocked(now)
	entry, ok := s.tokens[token]
	if !ok || entry.videoID == "" || entry.videoID != videoID {
		return false, nil
	}
	delete(s.tokens, token)
	return true, nil
}

func (s *MemoryPlayTokenStore) purgeExpiredLocked(now time.Time) {
	for token, entry := range s.tokens {
		if !now.Before(entry.expiresAt) {
			delete(s.tokens, token)
		}
	}
}

// LocalKMSClient provides deterministic local KMS behavior and optional HTTP proxy forwarding.
type LocalKMSClient struct {
	proxyURL   string
	httpClient *http.Client
}

var (
	_ biz.KMSClient = (*LocalKMSClient)(nil)
)

// NewLocalKMSClient constructs a LocalKMSClient and reads DRM_KMS_PROXY_URL from env.
func NewLocalKMSClient() *LocalKMSClient {
	return NewLocalKMSClientWithProxy(os.Getenv("DRM_KMS_PROXY_URL"), nil)
}

// NewLocalKMSClientWithProxy constructs a LocalKMSClient with an optional remote proxy URL.
func NewLocalKMSClientWithProxy(proxyURL string, httpClient *http.Client) *LocalKMSClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultKMSProxyTimeout}
	}
	return &LocalKMSClient{
		proxyURL:   strings.TrimSpace(proxyURL),
		httpClient: httpClient,
	}
}

// GetContentKey deterministically derives a 16-byte KeyID and ContentKey for videoID.
func (c *LocalKMSClient) GetContentKey(_ context.Context, videoID string) (string, string, error) {
	if videoID == "" {
		return "", "", fmt.Errorf("drm: video_id is required")
	}
	keyID := sha256.Sum256([]byte("drm-key-id:" + videoID))
	contentKey := sha256.Sum256([]byte("drm-content-key:" + videoID))
	return hex.EncodeToString(keyID[:16]), hex.EncodeToString(contentKey[:16]), nil
}

// RequestLicense proxies Widevine/FairPlay challenges to a remote KMS or simulates one locally.
func (c *LocalKMSClient) RequestLicense(ctx context.Context, scheme drmv1.DrmScheme, videoID string, challenge []byte) ([]byte, string, error) {
	if videoID == "" {
		return nil, "", fmt.Errorf("drm: video_id is required")
	}
	switch scheme {
	case drmv1.DrmScheme_DRM_SCHEME_WIDEVINE, drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY:
	default:
		return nil, "", fmt.Errorf("drm: unsupported scheme %s", scheme.String())
	}

	keyID, _, err := c.GetContentKey(ctx, videoID)
	if err != nil {
		return nil, "", err
	}
	if c.proxyURL != "" {
		return c.requestRemoteLicense(ctx, scheme, videoID, challenge, keyID)
	}
	return localDeterministicLicense(scheme, videoID, challenge), keyID, nil
}

func (c *LocalKMSClient) requestRemoteLicense(ctx context.Context, scheme drmv1.DrmScheme, videoID string, challenge []byte, fallbackKeyID string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.proxyURL, bytes.NewReader(challenge))
	if err != nil {
		return nil, "", fmt.Errorf("drm: build kms proxy request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-DRM-Scheme", schemeHeader(scheme))
	req.Header.Set("X-Video-ID", videoID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("drm: kms proxy request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKMSResponseBytes))
	if err != nil {
		return nil, "", fmt.Errorf("drm: read kms proxy response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, "", fmt.Errorf("drm: kms proxy returned status %d", resp.StatusCode)
	}
	if len(body) == 0 {
		return nil, "", fmt.Errorf("drm: kms proxy returned empty license")
	}
	keyID := strings.TrimSpace(resp.Header.Get("X-Key-ID"))
	if keyID == "" {
		keyID = fallbackKeyID
	}
	return body, keyID, nil
}

func schemeHeader(scheme drmv1.DrmScheme) string {
	switch scheme {
	case drmv1.DrmScheme_DRM_SCHEME_WIDEVINE:
		return "widevine"
	case drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY:
		return "fairplay"
	default:
		return "unknown"
	}
}

func localDeterministicLicense(scheme drmv1.DrmScheme, videoID string, challenge []byte) []byte {
	h := sha256.New()
	_, _ = h.Write([]byte("drm-local-license:"))
	_, _ = h.Write([]byte(scheme.String()))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write([]byte(videoID))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write(challenge)
	return []byte("LICENSE:" + hex.EncodeToString(h.Sum(nil)))
}
