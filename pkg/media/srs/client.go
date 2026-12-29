package srs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client wraps SRS HTTP API v1 operations (kickoff/query/webhook auth).
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
}

// NewClient constructs a Client targeting an SRS HTTP API endpoint.
// DisableKeepAlives avoids hangs against SRS 5's lightweight http_api when
// pooled HTTP/1.1 connections are closed peer-side (e.g. Docker port-forwarding).
func NewClient(baseURL string) *Client {
	if baseURL == "" {
		baseURL = "http://localhost:1985"
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
	}
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
		transport.DisableKeepAlives = true
	}
	return &Client{
		BaseURL: baseURL,
		HTTPClient: &http.Client{
			Timeout:   2 * time.Second,
			Transport: transport,
		},
	}
}

// KickClient forcefully disconnects an active SRS publisher/client by client ID.
func (c *Client) KickClient(ctx context.Context, clientID string) error {
	if clientID == "" {
		return fmt.Errorf("client_id is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, fmt.Sprintf("%s/api/v1/clients/%s", c.BaseURL, url.PathEscape(clientID)), nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("srs kick client request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("srs kick client returned status %d", resp.StatusCode)
	}
	return nil
}

// KickStreamByQuery disconnects a publisher stream via SRS streams API or custom control endpoint.
func (c *Client) KickStreamByQuery(ctx context.Context, vhost, app, stream string) error {
	payload, _ := json.Marshal(map[string]string{
		"vhost":  vhost,
		"app":    app,
		"stream": stream,
		"action": "kick",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/api/v1/streams/kick", c.BaseURL), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("srs kick stream returned status %d", resp.StatusCode)
	}
	return nil
}

// StreamInfo describes an active SRS stream returned by GET /api/v1/streams/.
type StreamInfo struct {
	RecvBytes   int64
	LiveMs      int64
	App         string
	Name        string
	ClientID    string
	Active      bool
	Clients     int32
	Width       int32
	Height      int32
	BitrateKbps int32
	VideoCodec  string
	AudioCodec  string
}

type srsStreamsEnvelope struct {
	Code    int               `json:"code"`
	Streams []srsStreamRecord `json:"streams"`
}

type srsStreamRecord struct {
	RecvBytes   int64  `json:"recv_bytes"`
	LiveMs      int64  `json:"live_ms"`
	App         string `json:"app"`
	Name        string `json:"name"`
	ClientID    string `json:"client_id"`
	Active      *bool  `json:"active"`
	Clients     int32  `json:"clients"`
	Width       int32  `json:"width"`
	Height      int32  `json:"height"`
	BitrateKbps int32  `json:"bitrate_kbps"`
	VideoCodec  string `json:"video_codec"`
	AudioCodec  string `json:"audio_codec"`
	Publish     *struct {
		Active *bool  `json:"active"`
		CID    string `json:"cid"`
	} `json:"publish"`
	Kbps *struct {
		Recv30s float64 `json:"recv_30s"`
	} `json:"kbps"`
	Video *struct {
		Width  int32  `json:"width"`
		Height int32  `json:"height"`
		Codec  string `json:"codec"`
	} `json:"video"`
	Audio *struct {
		Codec string `json:"codec"`
	} `json:"audio"`
}

// ListActiveStreams queries SRS HTTP API GET /api/v1/streams/ and normalizes
// both flat and SRS 5 nested stream fields.
func (c *Client) ListActiveStreams(ctx context.Context) ([]StreamInfo, error) {
	if c == nil {
		return nil, fmt.Errorf("srs client is nil")
	}
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/streams/", strings.TrimRight(c.BaseURL, "/")), nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("srs list streams request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("srs list streams returned status %d", resp.StatusCode)
	}
	var envelope srsStreamsEnvelope
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, fmt.Errorf("srs list streams decode failed: %w", err)
	}
	if envelope.Code != 0 {
		return nil, fmt.Errorf("srs list streams returned code %d", envelope.Code)
	}
	out := make([]StreamInfo, 0, len(envelope.Streams))
	for _, raw := range envelope.Streams {
		out = append(out, normalizeStreamRecord(raw))
	}
	return out, nil
}

func normalizeStreamRecord(raw srsStreamRecord) StreamInfo {
	info := StreamInfo{RecvBytes: raw.RecvBytes, LiveMs: raw.LiveMs,
		App:         raw.App,
		Name:        raw.Name,
		ClientID:    raw.ClientID,
		Clients:     raw.Clients,
		Width:       raw.Width,
		Height:      raw.Height,
		BitrateKbps: raw.BitrateKbps,
		VideoCodec:  raw.VideoCodec,
		AudioCodec:  raw.AudioCodec,
	}
	if raw.Active != nil {
		info.Active = *raw.Active
	}
	if raw.Publish != nil {
		if raw.Active == nil && raw.Publish.Active != nil {
			info.Active = *raw.Publish.Active
		}
		if info.ClientID == "" {
			info.ClientID = raw.Publish.CID
		}
	}
	if info.BitrateKbps == 0 && raw.Kbps != nil {
		info.BitrateKbps = int32(math.Round(raw.Kbps.Recv30s))
	}
	if raw.Video != nil {
		if info.Width == 0 {
			info.Width = raw.Video.Width
		}
		if info.Height == 0 {
			info.Height = raw.Video.Height
		}
		if info.VideoCodec == "" {
			info.VideoCodec = raw.Video.Codec
		}
	}
	if info.AudioCodec == "" && raw.Audio != nil {
		info.AudioCodec = raw.Audio.Codec
	}
	return info
}

// ExtractQueryParam parses a single query parameter from SRS hook `param` string.
func ExtractQueryParam(param, key string) string {
	if param == "" || key == "" {
		return ""
	}
	if param[0] == '?' {
		param = param[1:]
	}
	vals, err := url.ParseQuery(param)
	if err != nil {
		return ""
	}
	return vals.Get(key)
}

// ExtractStreamKey parses `?key=...` from SRS hook `param` string.
func ExtractStreamKey(param string) string {
	return ExtractQueryParam(param, "key")
}

// MixStreamSuffix identifies LiveKit Egress composite mix streams pushed to SRS
// alongside the anchor's origin stream to eliminate RTMP path collisions.
const MixStreamSuffix = "_mix"

// BuildMixStreamName returns the conflict-free composite mix stream name
// `<baseStream>_mix` for a room's origin SRS stream.
func BuildMixStreamName(baseStream string) string {
	base := strings.TrimSpace(baseStream)
	if base == "" {
		return ""
	}
	if strings.HasSuffix(base, MixStreamSuffix) {
		return base
	}
	return base + MixStreamSuffix
}

// ParseMixStreamName identifies LiveKit Egress composite mix streams named
// `<baseStream>_mix`. An empty base stream is not valid.
func ParseMixStreamName(stream string) (baseStream string, ok bool) {
	if !strings.HasSuffix(stream, MixStreamSuffix) {
		return "", false
	}
	base := strings.TrimSuffix(stream, MixStreamSuffix)
	if base == "" {
		return "", false
	}
	return base, true
}

// ParseDerivedStreamName identifies ABR derived streams named
// `<baseStream>_(720p|480p|360p)`. An empty base stream is not valid.
func ParseDerivedStreamName(stream string) (baseStream, quality string, ok bool) {
	for _, suffix := range []string{"_720p", "_480p", "_360p"} {
		if strings.HasSuffix(stream, suffix) {
			base := strings.TrimSuffix(stream, suffix)
			if base == "" {
				return "", "", false
			}
			return base, suffix[1:], true
		}
	}
	return "", "", false
}

// VerifyWebhookHMAC validates an HMAC-SHA256 webhook signature (hex encoded,
// optionally prefixed with "sha256=") using a constant-time comparison.
// Empty secret or signature values are rejected (fail-closed).
func VerifyWebhookHMAC(secret string, body []byte, signatureHex string) bool {
	if secret == "" {
		return false
	}
	sig := strings.TrimSpace(signatureHex)
	if len(sig) > 7 && strings.EqualFold(sig[:7], "sha256=") {
		sig = strings.TrimSpace(sig[7:])
	}
	if sig == "" {
		return false
	}
	decoded, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(decoded, mac.Sum(nil))
}

// VerifyWebhookToken validates an SRS native URL query token with a
// constant-time comparison. Empty secret or token values are rejected.
func VerifyWebhookToken(secret, token string) bool {
	if secret == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(secret), []byte(token)) == 1
}
