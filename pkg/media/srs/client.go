package srs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Client wraps SRS HTTP API v1 operations (kickoff/query/webhook auth).
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
}

// NewClient constructs a Client targeting an SRS HTTP API endpoint.
func NewClient(baseURL string) *Client {
	if baseURL == "" {
		baseURL = "http://localhost:1985"
	}
	return &Client{
		BaseURL: baseURL,
		HTTPClient: &http.Client{
			Timeout: 2 * time.Second,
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

// ExtractStreamKey parses `?key=...` from SRS hook `param` string.
func ExtractStreamKey(param string) string {
	if len(param) > 0 && param[0] == '?' {
		param = param[1:]
	}
	vals, err := url.ParseQuery(param)
	if err != nil {
		return ""
	}
	return vals.Get("key")
}

// VerifyWebhookHMAC validates an optional X-Webhook-Signature header.
func VerifyWebhookHMAC(secret string, body []byte, signatureHex string) bool {
	if secret == "" {
		return true
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(signatureHex))
}
