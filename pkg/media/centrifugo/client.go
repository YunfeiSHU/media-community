// Package centrifugo provides Centrifugo v5 compatible JWT token helpers and
// internal broadcast publishing abstractions.
//
// Production deployment should use Centrifugo's internal gRPC API endpoint
// (configured in local-infra/configs/centrifugo.json via grpc_api: true,
// grpc_api_port: 10000 and grpc_api_key). HTTPAPIPublisher is provided as a
// lightweight HTTP-API implementation for local development and integration
// tests; both the HTTP API key and the production grpc_api_key must be injected
// through secrets rather than logged or hardcoded.
package centrifugo

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultHTTPBaseURL = "http://localhost:8000"
	httpPublishPath    = "/api/publish"
	maxResponseBody    = 1 << 20
)

// Isolated Centrifugo channel namespaces defined by the platform contract.
const (
	NamespaceChat   = "room_chat"
	NamespaceGift   = "room_gift"
	NamespaceSystem = "room_sys"
)

// ChatChannel returns the aggregated danmaku/like channel for a room.
func ChatChannel(roomID string) string {
	return NamespaceChat + ":" + roomID
}

// GiftChannel returns the reliable gift broadcast channel for a room.
func GiftChannel(roomID string) string {
	return NamespaceGift + ":" + roomID
}

// SystemChannel returns the system signaling channel for a room.
func SystemChannel(roomID string) string {
	return NamespaceSystem + ":" + roomID
}

// RoomChannels returns the three isolated channels bound to a WSS connection
// token for the given room.
func RoomChannels(roomID string) []string {
	return []string{ChatChannel(roomID), GiftChannel(roomID), SystemChannel(roomID)}
}

// ConnectionClaims is the payload of a Centrifugo v5 connection JWT (HS256).
// Centrifugo uses `sub` as the connection user ID and `channels` to authorize
// server-side subscriptions restricted to the room-scoped namespaces.
type ConnectionClaims struct {
	Subject   string   `json:"sub"`
	ExpiresAt int64    `json:"exp"`
	Channels  []string `json:"channels,omitempty"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

// IssueConnectionToken issues a Centrifugo v5 HS256 connection token carrying
// sub, exp and channels claims.
func IssueConnectionToken(secret, userID string, channels []string, ttl time.Duration) (string, error) {
	if secret == "" || userID == "" {
		return "", errors.New("centrifugo: secret and userID are required")
	}
	if ttl <= 0 {
		return "", errors.New("centrifugo: ttl must be positive")
	}
	if len(channels) == 0 {
		return "", errors.New("centrifugo: at least one channel is required")
	}
	bound := make([]string, len(channels))
	for i, ch := range channels {
		if strings.TrimSpace(ch) == "" {
			return "", errors.New("centrifugo: channel must not be empty")
		}
		bound[i] = ch
	}
	claims := ConnectionClaims{
		Subject:   userID,
		ExpiresAt: time.Now().Add(ttl).Unix(),
		Channels:  bound,
	}
	return signJWT(secret, claims)
}

// VerifyConnectionToken verifies the HS256 signature, expiry and required `sub`
// claim of a Centrifugo connection token.
func VerifyConnectionToken(secret, token string) (*ConnectionClaims, error) {
	if secret == "" || token == "" {
		return nil, errors.New("centrifugo: secret and token are required")
	}
	payload, err := verifyJWTSignature(secret, token)
	if err != nil {
		return nil, err
	}
	var claims ConnectionClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("centrifugo: decode token claims: %w", err)
	}
	if claims.Subject == "" {
		return nil, errors.New("centrifugo: token subject is empty")
	}
	now := time.Now().Unix()
	if claims.ExpiresAt == 0 || claims.ExpiresAt <= now {
		return nil, errors.New("centrifugo: token expired")
	}
	return &claims, nil
}

func signJWT(secret string, claims any) (string, error) {
	headerBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", fmt.Errorf("centrifugo: marshal jwt header: %w", err)
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("centrifugo: marshal jwt claims: %w", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(payloadBytes)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + signature, nil
}

func verifyJWTSignature(secret, token string) ([]byte, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("centrifugo: malformed token")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("centrifugo: decode jwt header: %w", err)
	}
	var header jwtHeader
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("centrifugo: unmarshal jwt header: %w", err)
	}
	if header.Alg != "HS256" {
		return nil, fmt.Errorf("centrifugo: unsupported jwt alg %q", header.Alg)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("centrifugo: decode jwt signature: %w", err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, errors.New("centrifugo: invalid token signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("centrifugo: decode jwt payload: %w", err)
	}
	return payload, nil
}

// Publisher broadcasts a JSON payload to a Centrifugo channel.
type Publisher interface {
	Publish(ctx context.Context, channel, payloadJSON string) error
}

// PublishedMessage is a recorded broadcast held by MemoryPublisher.
type PublishedMessage struct {
	Channel string
	Payload string
}

// HTTPAPIPublisher publishes messages through Centrifugo's HTTP server API.
// It is suitable for local development and integration tests; production
// traffic should use the internal gRPC API with grpc_api_key as documented in
// the package comment.
type HTTPAPIPublisher struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

var _ Publisher = (*HTTPAPIPublisher)(nil)

// NewHTTPAPIPublisher constructs an HTTPAPIPublisher. Empty baseURL defaults to
// http://localhost:8000.
func NewHTTPAPIPublisher(baseURL, apiKey string) *HTTPAPIPublisher {
	if baseURL == "" {
		baseURL = defaultHTTPBaseURL
	}
	return &HTTPAPIPublisher{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTPClient: &http.Client{
			Timeout: 3 * time.Second,
		},
	}
}

// Publish sends a channel publish request to POST /api/publish with the
// `Authorization: apikey <key>` header and raw JSON `data` payload.
func (p *HTTPAPIPublisher) Publish(ctx context.Context, channel, payloadJSON string) error {
	if strings.TrimSpace(channel) == "" {
		return errors.New("centrifugo: channel is required")
	}
	if !json.Valid([]byte(payloadJSON)) {
		return errors.New("centrifugo: payload must be valid JSON")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := json.Marshal(struct {
		Channel string          `json:"channel"`
		Data    json.RawMessage `json:"data"`
	}{
		Channel: channel,
		Data:    json.RawMessage(payloadJSON),
	})
	if err != nil {
		return fmt.Errorf("centrifugo: marshal publish payload: %w", err)
	}
	baseURL := strings.TrimRight(p.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultHTTPBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+httpPublishPath, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("centrifugo: build publish request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		req.Header.Set("Authorization", "apikey "+p.APIKey)
	}
	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("centrifugo: publish request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return fmt.Errorf("centrifugo: read publish response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("centrifugo: publish returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// MemoryPublisher is a concurrency-safe in-memory Publisher for unit tests and
// local integration flows.
type MemoryPublisher struct {
	mu       sync.RWMutex
	messages []PublishedMessage
}

var _ Publisher = (*MemoryPublisher)(nil)

// NewMemoryPublisher constructs an empty MemoryPublisher.
func NewMemoryPublisher() *MemoryPublisher {
	return &MemoryPublisher{}
}

// Publish records a validated broadcast message.
func (p *MemoryPublisher) Publish(ctx context.Context, channel, payloadJSON string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if strings.TrimSpace(channel) == "" {
		return errors.New("centrifugo: channel is required")
	}
	if !json.Valid([]byte(payloadJSON)) {
		return errors.New("centrifugo: payload must be valid JSON")
	}
	p.mu.Lock()
	p.messages = append(p.messages, PublishedMessage{Channel: channel, Payload: payloadJSON})
	p.mu.Unlock()
	return nil
}

// Messages returns a snapshot of all published messages in publish order.
func (p *MemoryPublisher) Messages() []PublishedMessage {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]PublishedMessage(nil), p.messages...)
}

// MessagesByChannel returns a snapshot of messages published to channel.
func (p *MemoryPublisher) MessagesByChannel(channel string) []PublishedMessage {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []PublishedMessage
	for _, msg := range p.messages {
		if msg.Channel == channel {
			out = append(out, msg)
		}
	}
	return out
}
