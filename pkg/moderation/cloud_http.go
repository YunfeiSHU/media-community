package moderation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	defaultCloudModerationTimeout = 2 * time.Second
	maxCloudFramePayloadBytes     = 4 << 20 // 4 MiB safety cap per sampled frame
)

// CloudModerationRequest is the JSON wire payload sent to external cloud
// content-safety HTTP APIs (e.g. Alibaba Green / Tencent IMS / custom GPU vision).
type CloudModerationRequest struct {
	VideoID         string   `json:"video_id"`
	FramePaths      []string `json:"frame_paths,omitempty"`
	FrameLabels     []string `json:"frame_labels,omitempty"`
	FramesBase64    []string `json:"frames_base64,omitempty"`
	AudioTranscript string   `json:"audio_transcript,omitempty"`
}

// CloudModerationResponse is the expected JSON response returned by an
// external cloud content-safety endpoint.
type CloudModerationResponse struct {
	RiskLabels []string `json:"risk_labels"`
	Blocked    bool     `json:"blocked"`
	Reason     string   `json:"reason,omitempty"`
}

// HTTPFrameRiskDetector calls an external cloud content-safety HTTP endpoint
// to classify sampled video frames (encoding readable local frame files as base64).
type HTTPFrameRiskDetector struct {
	Endpoint string
	APIKey   string
	Client   *http.Client
}

var _ FrameRiskDetector = (*HTTPFrameRiskDetector)(nil)

// NewHTTPFrameRiskDetector builds an HTTPFrameRiskDetector with a bounded timeout.
func NewHTTPFrameRiskDetector(endpoint, apiKey string, client *http.Client) *HTTPFrameRiskDetector {
	if client == nil {
		client = &http.Client{Timeout: defaultCloudModerationTimeout}
	}
	return &HTTPFrameRiskDetector{
		Endpoint: strings.TrimSpace(endpoint),
		APIKey:   strings.TrimSpace(apiKey),
		Client:   client,
	}
}

// DetectFrameRisks sends sampled frame payloads to the configured HTTP endpoint.
func (d *HTTPFrameRiskDetector) DetectFrameRisks(ctx context.Context, input MediaAuditInput) ([]string, error) {
	if d == nil || strings.TrimSpace(d.Endpoint) == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	encodedFrames := make([]string, 0, len(input.FramePaths))
	for _, p := range input.FramePaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxCloudFramePayloadBytes {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		encodedFrames = append(encodedFrames, base64.StdEncoding.EncodeToString(raw))
	}

	reqBody, err := json.Marshal(CloudModerationRequest{
		VideoID:         input.VideoID,
		FramePaths:      input.FramePaths,
		FrameLabels:     input.FrameLabels,
		FramesBase64:    encodedFrames,
		AudioTranscript: input.AudioTranscript,
	})
	if err != nil {
		return nil, fmt.Errorf("moderation cloud: marshal request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("moderation cloud: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if d.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+d.APIKey)
	}
	client := d.Client
	if client == nil {
		client = &http.Client{Timeout: defaultCloudModerationTimeout}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("moderation cloud: http post: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("moderation cloud: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("moderation cloud: http status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed CloudModerationResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("moderation cloud: decode response: %w", err)
	}
	risks := make([]string, 0, len(parsed.RiskLabels)+1)
	risks = appendUnique(risks, parsed.RiskLabels...)
	if parsed.Blocked && len(risks) == 0 {
		risks = append(risks, "cloud_blocked")
	}
	return risks, nil
}

// CompositeFrameRiskDetector runs multiple FrameRiskDetectors and merges their
// unique risk labels.
type CompositeFrameRiskDetector struct {
	Detectors []FrameRiskDetector
}

var _ FrameRiskDetector = (*CompositeFrameRiskDetector)(nil)

// DetectFrameRisks runs every configured detector in order.
func (c CompositeFrameRiskDetector) DetectFrameRisks(ctx context.Context, input MediaAuditInput) ([]string, error) {
	var risks []string
	for _, det := range c.Detectors {
		if det == nil {
			continue
		}
		found, err := det.DetectFrameRisks(ctx, input)
		if err != nil {
			return nil, err
		}
		risks = appendUnique(risks, found...)
	}
	return risks, nil
}

// NewContentAuditorFromEnv constructs the production ContentAuditor combining
// built-in TrieFilter + RuleFrameRiskDetector and, when MODERATION_CLOUD_URL
// is configured, an external HTTPFrameRiskDetector.
func NewContentAuditorFromEnv() *RuleContentAuditor {
	filter := NewTrieFilter(LoadSensitiveWordsFromEnv())
	detectors := []FrameRiskDetector{RuleFrameRiskDetector{}}
	if endpoint := strings.TrimSpace(os.Getenv("MODERATION_CLOUD_URL")); endpoint != "" {
		detectors = append(detectors, NewHTTPFrameRiskDetector(endpoint, os.Getenv("MODERATION_CLOUD_API_KEY"), nil))
	}
	return NewRuleContentAuditor(filter, CompositeFrameRiskDetector{Detectors: detectors})
}
