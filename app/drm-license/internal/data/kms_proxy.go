package data

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/biz"
)

// CommercialKMSConfig configures the production Widevine/FairPlay KMS proxy
// adapter with authentication headers and optional mutual TLS (mTLS).
type CommercialKMSConfig struct {
	ProxyURL     string
	WidevineURL  string
	FairPlayURL  string
	KeysURL      string
	APIKey       string
	TenantID     string
	MTLSCertFile string
	MTLSKeyFile  string
	CAFile       string
	Timeout      time.Duration
}

// LoadCommercialKMSConfigFromEnv reads production KMS configuration from
// environment variables.
func LoadCommercialKMSConfigFromEnv() CommercialKMSConfig {
	return CommercialKMSConfig{
		ProxyURL:     strings.TrimSpace(os.Getenv("DRM_KMS_PROXY_URL")),
		WidevineURL:  strings.TrimSpace(os.Getenv("DRM_WIDEVINE_LICENSE_URL")),
		FairPlayURL:  strings.TrimSpace(os.Getenv("DRM_FAIRPLAY_LICENSE_URL")),
		KeysURL:      strings.TrimSpace(os.Getenv("DRM_KMS_KEYS_URL")),
		APIKey:       strings.TrimSpace(os.Getenv("DRM_KMS_API_KEY")),
		TenantID:     strings.TrimSpace(os.Getenv("DRM_KMS_TENANT_ID")),
		MTLSCertFile: strings.TrimSpace(os.Getenv("DRM_KMS_MTLS_CERT_FILE")),
		MTLSKeyFile:  strings.TrimSpace(os.Getenv("DRM_KMS_MTLS_KEY_FILE")),
		CAFile:       strings.TrimSpace(os.Getenv("DRM_KMS_CA_FILE")),
		Timeout:      defaultKMSProxyTimeout,
	}
}

func validateHTTPURL(fieldName, raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("drm-license: invalid %s %q (expected http/https URL)", fieldName, raw)
	}
	return nil
}

// ValidateCommercialKMSConfig enforces fail-fast checks on production KMS
// endpoints and mTLS certificate configuration.
func ValidateCommercialKMSConfig(cfg CommercialKMSConfig) error {
	hasProxy := strings.TrimSpace(cfg.ProxyURL) != ""
	hasWidevine := strings.TrimSpace(cfg.WidevineURL) != ""
	hasFairPlay := strings.TrimSpace(cfg.FairPlayURL) != ""
	if !hasProxy && (!hasWidevine || !hasFairPlay) {
		return fmt.Errorf("drm-license: DRM_KMS_PROXY_URL is required when DRM_KMS_MODE=real (or configure both DRM_WIDEVINE_LICENSE_URL and DRM_FAIRPLAY_LICENSE_URL)")
	}
	if hasProxy {
		if err := validateHTTPURL("DRM_KMS_PROXY_URL", cfg.ProxyURL); err != nil {
			return err
		}
	}
	if hasWidevine {
		if err := validateHTTPURL("DRM_WIDEVINE_LICENSE_URL", cfg.WidevineURL); err != nil {
			return err
		}
	}
	if hasFairPlay {
		if err := validateHTTPURL("DRM_FAIRPLAY_LICENSE_URL", cfg.FairPlayURL); err != nil {
			return err
		}
	}
	if strings.TrimSpace(cfg.KeysURL) != "" {
		if err := validateHTTPURL("DRM_KMS_KEYS_URL", cfg.KeysURL); err != nil {
			return err
		}
	}
	hasCert := strings.TrimSpace(cfg.MTLSCertFile) != ""
	hasKey := strings.TrimSpace(cfg.MTLSKeyFile) != ""
	if hasCert != hasKey {
		return fmt.Errorf("drm-license: DRM_KMS_MTLS_CERT_FILE and DRM_KMS_MTLS_KEY_FILE must both be configured for mTLS")
	}
	return nil
}

// CommercialKMSClient proxies Widevine and FairPlay license exchanges and
// content key lookups to an external commercial Multi-DRM KMS over HTTP(S)/mTLS.
// Unlike LocalKMSClient, it never derives local deterministic keys.
type CommercialKMSClient struct {
	widevineURL string
	fairPlayURL string
	keysURL     string
	apiKey      string
	tenantID    string
	httpClient  *http.Client
}

var _ biz.KMSClient = (*CommercialKMSClient)(nil)

// NewCommercialKMSClientFromEnv builds a validated CommercialKMSClient from env.
func NewCommercialKMSClientFromEnv() (*CommercialKMSClient, error) {
	return NewCommercialKMSClient(LoadCommercialKMSConfigFromEnv())
}

// NewCommercialKMSClient constructs a production CommercialKMSClient with
// TLS 1.2+ and optional mTLS client certificate / custom root CA verification.
func NewCommercialKMSClient(cfg CommercialKMSConfig) (*CommercialKMSClient, error) {
	if err := ValidateCommercialKMSConfig(cfg); err != nil {
		return nil, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultKMSProxyTimeout
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.MTLSCertFile != "" && cfg.MTLSKeyFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.MTLSCertFile, cfg.MTLSKeyFile)
		if err != nil {
			return nil, fmt.Errorf("drm-license: load mTLS client keypair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}
	if cfg.CAFile != "" {
		pemBytes, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("drm-license: read KMS CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("drm-license: KMS CA file contains no valid PEM certificates")
		}
		tlsCfg.RootCAs = pool
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsCfg

	return &CommercialKMSClient{
		widevineURL: resolveSchemeEndpoint(cfg.WidevineURL, cfg.ProxyURL, "/widevine/license"),
		fairPlayURL: resolveSchemeEndpoint(cfg.FairPlayURL, cfg.ProxyURL, "/fairplay/license"),
		keysURL:     resolveKeysEndpoint(cfg.KeysURL, cfg.ProxyURL),
		apiKey:      cfg.APIKey,
		tenantID:    cfg.TenantID,
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
	}, nil
}

func resolveSchemeEndpoint(explicitURL, baseProxyURL, defaultSuffix string) string {
	if trimmed := strings.TrimSpace(explicitURL); trimmed != "" {
		return trimmed
	}
	base := strings.TrimSpace(baseProxyURL)
	if base == "" {
		return ""
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return base
	}
	if parsed.Path == "" || parsed.Path == "/" {
		return strings.TrimRight(base, "/") + defaultSuffix
	}
	return base
}

func resolveKeysEndpoint(explicitKeysURL, baseProxyURL string) string {
	if trimmed := strings.TrimSpace(explicitKeysURL); trimmed != "" {
		return strings.TrimRight(trimmed, "/")
	}
	base := strings.TrimSpace(baseProxyURL)
	if base == "" {
		return ""
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	if parsed.Path == "" || parsed.Path == "/" || strings.HasSuffix(parsed.Path, "/license") {
		parsed.Path = "/keys"
	} else {
		parsed.Path = strings.TrimRight(parsed.Path, "/") + "/keys"
	}
	return strings.TrimRight(parsed.String(), "/")
}

func (c *CommercialKMSClient) applyAuthHeaders(req *http.Request) {
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("X-API-Key", c.apiKey)
	}
	if c.tenantID != "" {
		req.Header.Set("X-Tenant-ID", c.tenantID)
	}
}

type commercialLicenseEnvelope struct {
	LicenseBase64 string `json:"license_base64"`
	License       string `json:"license"`
	CKC           string `json:"ckc"`
	KeyID         string `json:"key_id"`
}

// RequestLicense forwards a Widevine or FairPlay license challenge to the
// configured commercial KMS endpoint and validates the returned license blob.
func (c *CommercialKMSClient) RequestLicense(ctx context.Context, scheme drmv1.DrmScheme, videoID string, challenge []byte) ([]byte, string, error) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return nil, "", fmt.Errorf("drm: video_id is required")
	}
	if len(challenge) == 0 {
		return nil, "", fmt.Errorf("drm: challenge payload is required")
	}

	var targetURL string
	switch scheme {
	case drmv1.DrmScheme_DRM_SCHEME_WIDEVINE:
		targetURL = c.widevineURL
	case drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY:
		targetURL = c.fairPlayURL
	default:
		return nil, "", fmt.Errorf("drm: unsupported scheme %s", scheme.String())
	}
	if targetURL == "" {
		return nil, "", fmt.Errorf("drm: kms endpoint not configured for scheme %s", schemeHeader(scheme))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(challenge))
	if err != nil {
		return nil, "", fmt.Errorf("drm: build commercial kms request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-DRM-Scheme", schemeHeader(scheme))
	req.Header.Set("X-Video-ID", videoID)
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("drm: commercial kms transport error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKMSResponseBytes))
	if err != nil {
		return nil, "", fmt.Errorf("drm: read commercial kms response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, "", fmt.Errorf("drm: commercial kms rejected license request (status=%d)", resp.StatusCode)
	}
	if len(body) == 0 {
		return nil, "", fmt.Errorf("drm: commercial kms returned empty license")
	}

	keyID := strings.TrimSpace(resp.Header.Get("X-Key-ID"))
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		var env commercialLicenseEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			return nil, "", fmt.Errorf("drm: invalid commercial kms json license response")
		}
		encoded := strings.TrimSpace(env.LicenseBase64)
		if encoded == "" {
			encoded = strings.TrimSpace(env.CKC)
		}
		if encoded == "" {
			encoded = strings.TrimSpace(env.License)
		}
		if encoded == "" {
			return nil, "", fmt.Errorf("drm: commercial kms json response missing license payload")
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(decoded) == 0 {
			return nil, "", fmt.Errorf("drm: commercial kms json license is not valid base64")
		}
		if strings.TrimSpace(env.KeyID) != "" {
			keyID = strings.TrimSpace(env.KeyID)
		}
		return decoded, keyID, nil
	}

	return body, keyID, nil
}

type commercialContentKeyResponse struct {
	KeyID      string `json:"key_id"`
	ContentKey string `json:"content_key"`
}

// GetContentKey retrieves a 16-byte KeyID and ContentKey from the commercial
// KMS without ever deriving deterministic local keys or leaking key material.
func (c *CommercialKMSClient) GetContentKey(ctx context.Context, videoID string) (string, string, error) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return "", "", fmt.Errorf("drm: video_id is required")
	}
	if c.keysURL == "" {
		return "", "", fmt.Errorf("drm: commercial kms keys endpoint is not configured")
	}

	reqURL := c.keysURL + "/" + url.PathEscape(videoID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", "", fmt.Errorf("drm: build commercial kms key request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Video-ID", videoID)
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("drm: commercial kms key transport error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", fmt.Errorf("drm: read commercial kms key response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", "", fmt.Errorf("drm: commercial kms key lookup failed (status=%d)", resp.StatusCode)
	}

	var parsed commercialContentKeyResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", "", fmt.Errorf("drm: commercial kms key response is invalid json")
	}
	keyIDHex := strings.ToLower(strings.TrimSpace(parsed.KeyID))
	contentKeyHex := strings.ToLower(strings.TrimSpace(parsed.ContentKey))
	keyIDBytes, err1 := hex.DecodeString(keyIDHex)
	contentKeyBytes, err2 := hex.DecodeString(contentKeyHex)
	if err1 != nil || err2 != nil || len(keyIDBytes) != 16 || len(contentKeyBytes) != 16 {
		return "", "", fmt.Errorf("drm: commercial kms returned malformed key material")
	}
	return keyIDHex, contentKeyHex, nil
}
