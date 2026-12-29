package livekit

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
	"time"
)

const (
	defaultBaseURL  = "http://localhost:7880"
	defaultTokenTTL = 24 * time.Hour
)

// VideoGrant is the LiveKit `video` JWT claim.
type VideoGrant struct {
	RoomCreate   bool   `json:"roomCreate,omitempty"`
	RoomList     bool   `json:"roomList,omitempty"`
	RoomRecord   bool   `json:"roomRecord,omitempty"`
	RoomAdmin    bool   `json:"roomAdmin,omitempty"`
	RoomJoin     bool   `json:"roomJoin,omitempty"`
	Room         string `json:"room,omitempty"`
	CanPublish   bool   `json:"canPublish,omitempty"`
	CanSubscribe bool   `json:"canSubscribe,omitempty"`
}

// AccessTokenClaims is the payload of a LiveKit HS256 access token.
type AccessTokenClaims struct {
	Issuer    string     `json:"iss"`
	Subject   string     `json:"sub,omitempty"`
	ExpiresAt int64      `json:"exp"`
	NotBefore int64      `json:"nbf,omitempty"`
	Video     VideoGrant `json:"video"`
}

// WebhookClaims is the payload of a LiveKit webhook JWT.
type WebhookClaims struct {
	Issuer    string `json:"iss"`
	ExpiresAt int64  `json:"exp"`
	NotBefore int64  `json:"nbf,omitempty"`
	SHA256    string `json:"sha256"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

// IssueAccessToken issues a standard LiveKit HS256 JWT access token.
func IssueAccessToken(apiKey, apiSecret, roomName, identity string, canPublish bool, ttl time.Duration) (string, error) {
	if apiKey == "" || apiSecret == "" || roomName == "" || identity == "" {
		return "", errors.New("livekit: apiKey, apiSecret, roomName and identity are required")
	}
	if ttl <= 0 {
		return "", errors.New("livekit: ttl must be positive")
	}
	now := time.Now()
	claims := AccessTokenClaims{
		Issuer:    apiKey,
		Subject:   identity,
		ExpiresAt: now.Add(ttl).Unix(),
		NotBefore: now.Unix(),
		Video: VideoGrant{
			RoomJoin:     true,
			Room:         roomName,
			CanPublish:   canPublish,
			CanSubscribe: true,
		},
	}
	return signJWT(apiSecret, claims)
}

// IssueAdminToken issues a short-lived LiveKit HS256 JWT with server-side
// RoomService and Egress administrative grants for Twirp API authentication.
func IssueAdminToken(apiKey, apiSecret, roomName string, ttl time.Duration) (string, error) {
	if apiKey == "" || apiSecret == "" {
		return "", errors.New("livekit: apiKey and apiSecret are required")
	}
	if ttl <= 0 {
		return "", errors.New("livekit: ttl must be positive")
	}
	now := time.Now()
	claims := AccessTokenClaims{
		Issuer:    apiKey,
		ExpiresAt: now.Add(ttl).Unix(),
		NotBefore: now.Add(-5 * time.Second).Unix(),
		Video: VideoGrant{
			RoomCreate: true,
			RoomList:   true,
			RoomRecord: true,
			RoomAdmin:  true,
			Room:       strings.TrimSpace(roomName),
		},
	}
	return signJWT(apiSecret, claims)
}

// VerifyToken verifies a LiveKit HS256 access token and returns its claims.
func VerifyToken(apiKey, apiSecret, token string) (*AccessTokenClaims, error) {
	if apiKey == "" || apiSecret == "" || token == "" {
		return nil, errors.New("livekit: apiKey, apiSecret and token are required")
	}
	payload, err := verifyJWTSignature(apiSecret, token)
	if err != nil {
		return nil, err
	}
	var claims AccessTokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("livekit: decode token claims: %w", err)
	}
	if claims.Issuer != apiKey {
		return nil, errors.New("livekit: token issuer mismatch")
	}
	if claims.Subject == "" {
		return nil, errors.New("livekit: token subject is empty")
	}
	now := time.Now().Unix()
	if claims.ExpiresAt == 0 || claims.ExpiresAt <= now {
		return nil, errors.New("livekit: token expired")
	}
	if claims.NotBefore > now {
		return nil, errors.New("livekit: token not valid yet")
	}
	return &claims, nil
}

// VerifyWebhookToken validates a LiveKit webhook JWT signature, expiry and body hash.
func VerifyWebhookToken(apiSecret, token string, body []byte) error {
	return VerifyWebhookTokenWithIssuer("", apiSecret, token, body)
}

// VerifyWebhookTokenWithIssuer validates a LiveKit webhook JWT signature,
// expiry, body hash and, when apiKey is non-empty, the issuer (API key) claim.
func VerifyWebhookTokenWithIssuer(apiKey, apiSecret, token string, body []byte) error {
	if apiSecret == "" || token == "" {
		return errors.New("livekit: apiSecret and token are required")
	}
	payload, err := verifyJWTSignature(apiSecret, token)
	if err != nil {
		return err
	}
	var claims WebhookClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return fmt.Errorf("livekit: decode webhook claims: %w", err)
	}
	if apiKey != "" && claims.Issuer != apiKey {
		return errors.New("livekit: webhook token issuer mismatch")
	}
	now := time.Now().Unix()
	if claims.ExpiresAt > 0 && claims.ExpiresAt <= now {
		return errors.New("livekit: webhook token expired")
	}
	if claims.NotBefore > now {
		return errors.New("livekit: webhook token not valid yet")
	}
	if claims.SHA256 == "" {
		return errors.New("livekit: webhook sha256 claim is missing")
	}
	sum := sha256.Sum256(body)
	want := base64.StdEncoding.EncodeToString(sum[:])
	if !hmac.Equal([]byte(want), []byte(claims.SHA256)) {
		return errors.New("livekit: webhook body hash mismatch")
	}
	return nil
}

func signJWT(secret string, claims any) (string, error) {
	headerBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", fmt.Errorf("livekit: marshal jwt header: %w", err)
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("livekit: marshal jwt claims: %w", err)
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
		return nil, errors.New("livekit: malformed token")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("livekit: decode jwt header: %w", err)
	}
	var header jwtHeader
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("livekit: unmarshal jwt header: %w", err)
	}
	if header.Alg != "HS256" {
		return nil, fmt.Errorf("livekit: unsupported jwt alg %q", header.Alg)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("livekit: decode jwt signature: %w", err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, errors.New("livekit: invalid token signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("livekit: decode jwt payload: %w", err)
	}
	return payload, nil
}

// EgressRequest describes a RoomComposite Egress that mixes a LiveKit room to RTMP.
type EgressRequest struct {
	RoomName  string
	Layout    string
	OutputURL string
}

// RTCController abstracts LiveKit room, egress, participant and token operations.
type RTCController interface {
	CreateRoom(ctx context.Context, roomName string) error
	StartRoomCompositeEgress(ctx context.Context, req EgressRequest) (string, error)
	StopEgress(ctx context.Context, egressID string) error
	MuteParticipant(ctx context.Context, roomName, identity string, muted bool) error
	RemoveParticipant(ctx context.Context, roomName, identity string) error
	IssueToken(roomName, identity string, canPublish bool) (string, error)
}

// HTTPClient calls the LiveKit Twirp HTTP JSON API.
type HTTPClient struct {
	BaseURL    string
	APIKey     string
	APISecret  string
	TokenTTL   time.Duration
	HTTPClient *http.Client
}

// NewHTTPClient constructs a LiveKit Twirp HTTP client.
func NewHTTPClient(baseURL, apiKey, apiSecret string) *HTTPClient {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	return &HTTPClient{
		BaseURL:   baseURL,
		APIKey:    apiKey,
		APISecret: apiSecret,
		TokenTTL:  defaultTokenTTL,
		HTTPClient: &http.Client{
			Timeout: 3 * time.Second,
		},
	}
}

// IssueToken issues an RTC access token for the configured LiveKit project.
func (c *HTTPClient) IssueToken(roomName, identity string, canPublish bool) (string, error) {
	ttl := c.TokenTTL
	if ttl <= 0 {
		ttl = defaultTokenTTL
	}
	return IssueAccessToken(c.APIKey, c.APISecret, roomName, identity, canPublish, ttl)
}

// CreateRoom creates a LiveKit room with the given name.
func (c *HTTPClient) CreateRoom(ctx context.Context, roomName string) error {
	if roomName == "" {
		return errors.New("livekit: room name is required")
	}
	payload := struct {
		Name string `json:"name"`
	}{Name: roomName}
	return c.postWithRoom(ctx, "/twirp/livekit.RoomService/CreateRoom", roomName, payload, nil)
}

// StartRoomCompositeEgress starts a RoomComposite Egress pushing mixed media to RTMP.
func (c *HTTPClient) StartRoomCompositeEgress(ctx context.Context, req EgressRequest) (string, error) {
	if req.RoomName == "" || req.OutputURL == "" {
		return "", errors.New("livekit: room name and output url are required")
	}
	layout := req.Layout
	if layout == "" {
		layout = "grid"
	}
	payload := struct {
		RoomName      string `json:"room_name"`
		Layout        string `json:"layout"`
		StreamOutputs []struct {
			Protocol string   `json:"protocol"`
			URLs     []string `json:"urls"`
		} `json:"stream_outputs"`
	}{
		RoomName: req.RoomName,
		Layout:   layout,
		StreamOutputs: []struct {
			Protocol string   `json:"protocol"`
			URLs     []string `json:"urls"`
		}{
			{Protocol: "RTMP", URLs: []string{req.OutputURL}},
		},
	}
	var raw struct {
		EgressID      string `json:"egress_id"`
		EgressIDCamel string `json:"egressId"`
	}
	if err := c.postWithRoom(ctx, "/twirp/livekit.Egress/StartRoomCompositeEgress", req.RoomName, payload, &raw); err != nil {
		return "", err
	}
	egressID := raw.EgressID
	if egressID == "" {
		egressID = raw.EgressIDCamel
	}
	if egressID == "" {
		return "", errors.New("livekit: egress_id missing in response")
	}
	return egressID, nil
}

// StopEgress stops an active egress by ID.
func (c *HTTPClient) StopEgress(ctx context.Context, egressID string) error {
	if egressID == "" {
		return errors.New("livekit: egress id is required")
	}
	payload := struct {
		EgressID string `json:"egress_id"`
	}{EgressID: egressID}
	return c.post(ctx, "/twirp/livekit.Egress/StopEgress", payload, nil)
}

// MuteParticipant mutes or unmutes all published tracks of a participant.
func (c *HTTPClient) MuteParticipant(ctx context.Context, roomName, identity string, muted bool) error {
	if roomName == "" || identity == "" {
		return errors.New("livekit: room name and identity are required")
	}
	var listResp struct {
		Participants []struct {
			Identity string `json:"identity"`
			Tracks   []struct {
				SID    string `json:"sid"`
				Source string `json:"source"`
			} `json:"tracks"`
		} `json:"participants"`
	}
	if err := c.postWithRoom(ctx, "/twirp/livekit.RoomService/ListParticipants", roomName, struct {
		Room string `json:"room"`
	}{Room: roomName}, &listResp); err != nil {
		return err
	}
	for _, p := range listResp.Participants {
		if p.Identity != identity {
			continue
		}
		found := false
		for _, track := range p.Tracks {
			if track.SID == "" || !strings.EqualFold(track.Source, "MICROPHONE") {
				continue
			}
			found = true
			payload := struct {
				Room     string `json:"room"`
				Identity string `json:"identity"`
				TrackSID string `json:"track_sid"`
				Muted    bool   `json:"muted"`
			}{
				Room:     roomName,
				Identity: identity,
				TrackSID: track.SID,
				Muted:    muted,
			}
			if err := c.postWithRoom(ctx, "/twirp/livekit.RoomService/MutePublishedTrack", roomName, payload, nil); err != nil {
				return err
			}
		}
		if found {
			return nil
		}
		break
	}
	return errors.New("livekit: participant microphone unavailable")
}

type twirpStatusError struct {
	Path       string
	StatusCode int
	Body       string
}

func (e *twirpStatusError) Error() string {
	return fmt.Sprintf("livekit: %s returned status %d: %s", e.Path, e.StatusCode, e.Body)
}

// RemoveParticipant removes a participant from a LiveKit room.
// A 404 response from LiveKit means the room or participant is already absent
// and is treated as idempotent success so control-plane slot release completes.
func (c *HTTPClient) RemoveParticipant(ctx context.Context, roomName, identity string) error {
	if roomName == "" || identity == "" {
		return errors.New("livekit: room name and identity are required")
	}
	payload := struct {
		Room     string `json:"room"`
		Identity string `json:"identity"`
	}{
		Room:     roomName,
		Identity: identity,
	}
	err := c.postWithRoom(ctx, "/twirp/livekit.RoomService/RemoveParticipant", roomName, payload, nil)
	var statusErr *twirpStatusError
	if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound {
		return nil
	}
	return err
}

func (c *HTTPClient) post(ctx context.Context, path string, payload any, out any) error {
	return c.postWithRoom(ctx, path, "", payload, out)
}

func (c *HTTPClient) postWithRoom(ctx context.Context, path, roomName string, payload any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("livekit: marshal %s request: %w", path, err)
	}
	baseURL := strings.TrimRight(c.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("livekit: build %s request: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" && c.APISecret != "" {
		adminToken, tokenErr := IssueAdminToken(c.APIKey, c.APISecret, roomName, 5*time.Minute)
		if tokenErr != nil {
			return fmt.Errorf("livekit: sign admin token for %s: %w", path, tokenErr)
		}
		req.Header.Set("Authorization", "Bearer "+adminToken)
	}
	client := c.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("livekit: %s request failed: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("livekit: read %s response: %w", path, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &twirpStatusError{
			Path:       path,
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(respBody)),
		}
	}
	if out != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("livekit: decode %s response: %w", path, err)
		}
	}
	return nil
}
