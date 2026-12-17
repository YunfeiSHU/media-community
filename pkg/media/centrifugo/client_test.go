package centrifugo_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/media-project/media-project/pkg/media/centrifugo"
)

func TestIssueAndVerifyConnectionToken(t *testing.T) {
	const (
		secret = "centrifugo-test-secret"
		userID = "user-42"
	)
	channels := centrifugo.RoomChannels("room-1001")
	wantChannels := []string{"room_chat:room-1001", "room_gift:room-1001", "room_sys:room-1001"}
	if len(channels) != len(wantChannels) {
		t.Fatalf("unexpected channels: %v", channels)
	}
	for i, want := range wantChannels {
		if channels[i] != want {
			t.Fatalf("channel[%d] = %q, want %q", i, channels[i], want)
		}
	}

	ttl := time.Minute
	token, err := centrifugo.IssueConnectionToken(secret, userID, channels, ttl)
	if err != nil {
		t.Fatalf("IssueConnectionToken failed: %v", err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT parts, got %d", len(parts))
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header failed: %v", err)
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		t.Fatalf("unmarshal header failed: %v", err)
	}
	if header.Alg != "HS256" || header.Typ != "JWT" {
		t.Fatalf("unexpected header: %+v", header)
	}

	claims, err := centrifugo.VerifyConnectionToken(secret, token)
	if err != nil {
		t.Fatalf("VerifyConnectionToken failed: %v", err)
	}
	if claims.Subject != userID {
		t.Fatalf("subject = %q, want %q", claims.Subject, userID)
	}
	if len(claims.Channels) != len(wantChannels) {
		t.Fatalf("claims channels = %v, want %v", claims.Channels, wantChannels)
	}
	for i, want := range wantChannels {
		if claims.Channels[i] != want {
			t.Fatalf("claims channel[%d] = %q, want %q", i, claims.Channels[i], want)
		}
	}
	now := time.Now()
	if claims.ExpiresAt <= now.Unix() || claims.ExpiresAt > now.Add(ttl+5*time.Second).Unix() {
		t.Fatalf("unexpected expiry %d", claims.ExpiresAt)
	}

	if _, err := centrifugo.VerifyConnectionToken("wrong-secret", token); err == nil {
		t.Fatalf("expected wrong secret to fail")
	}
	if _, err := centrifugo.VerifyConnectionToken(secret, token+"tampered"); err == nil {
		t.Fatalf("expected tampered token to fail")
	}
	if _, err := centrifugo.VerifyConnectionToken(secret, "not-a-jwt"); err == nil {
		t.Fatalf("expected malformed token to fail")
	}
	if _, err := centrifugo.VerifyConnectionToken(secret, ""); err == nil {
		t.Fatalf("expected empty token to fail")
	}
	if _, err := centrifugo.VerifyConnectionToken("", token); err == nil {
		t.Fatalf("expected empty secret to fail")
	}
}

func TestIssueConnectionTokenValidationAndExpiry(t *testing.T) {
	channels := centrifugo.RoomChannels("room-1")
	cases := []struct {
		name     string
		secret   string
		userID   string
		channels []string
		ttl      time.Duration
	}{
		{name: "missing secret", userID: "u", channels: channels, ttl: time.Minute},
		{name: "missing user", secret: "s", channels: channels, ttl: time.Minute},
		{name: "non-positive ttl", secret: "s", userID: "u", channels: channels, ttl: 0},
		{name: "negative ttl", secret: "s", userID: "u", channels: channels, ttl: -time.Second},
		{name: "no channels", secret: "s", userID: "u", ttl: time.Minute},
		{name: "empty channel", secret: "s", userID: "u", channels: []string{"room_chat:1", " "}, ttl: time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := centrifugo.IssueConnectionToken(tc.secret, tc.userID, tc.channels, tc.ttl); err == nil {
				t.Fatalf("expected error")
			}
		})
	}

	// Expired token must be rejected by VerifyConnectionToken.
	const secret = "secret"
	expired := signCustomClaims(t, secret, map[string]any{
		"sub":      "user-1",
		"exp":      time.Now().Add(-time.Second).Unix(),
		"channels": channels,
	})
	if _, err := centrifugo.VerifyConnectionToken(secret, expired); err == nil {
		t.Fatalf("expected expired token to fail")
	}

	noSubject := signCustomClaims(t, secret, map[string]any{
		"exp":      time.Now().Add(time.Minute).Unix(),
		"channels": channels,
	})
	if _, err := centrifugo.VerifyConnectionToken(secret, noSubject); err == nil {
		t.Fatalf("expected token without sub to fail")
	}

	badAlgHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	badAlg := badAlgHeader + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"u","exp":9999999999}`)) + ".sig"
	if _, err := centrifugo.VerifyConnectionToken(secret, badAlg); err == nil {
		t.Fatalf("expected unsupported alg token to fail")
	}
}

func signCustomClaims(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	headerBytes, err := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(payloadBytes)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestHTTPAPIPublisher(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotAuth   string
		gotCT     string
		gotBody   struct {
			Channel string          `json:"channel"`
			Data    json.RawMessage `json:"data"`
		}
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("unmarshal request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	pub := centrifugo.NewHTTPAPIPublisher(ts.URL+"/", "http-api-key")
	payload := `{"ledger_id":"ledger_1","total_cents":200}`
	if err := pub.Publish(context.Background(), "room_gift:room-1", payload); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/api/publish" {
		t.Fatalf("path = %q, want /api/publish", gotPath)
	}
	if gotAuth != "apikey http-api-key" {
		t.Fatalf("Authorization = %q, want apikey http-api-key", gotAuth)
	}
	if gotCT != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotCT)
	}
	if gotBody.Channel != "room_gift:room-1" {
		t.Fatalf("body channel = %q", gotBody.Channel)
	}
	var data map[string]any
	if err := json.Unmarshal(gotBody.Data, &data); err != nil {
		t.Fatalf("body data is not raw JSON object: %v (%s)", err, string(gotBody.Data))
	}
	if data["ledger_id"] != "ledger_1" || data["total_cents"] != float64(200) {
		t.Fatalf("unexpected data payload: %+v", data)
	}

	if err := pub.Publish(context.Background(), "room_gift:room-1", "not-json"); err == nil {
		t.Fatalf("expected invalid JSON payload to fail")
	}
	if err := pub.Publish(context.Background(), " ", payload); err == nil {
		t.Fatalf("expected empty channel to fail")
	}

	errTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "overloaded", http.StatusServiceUnavailable)
	}))
	defer errTS.Close()
	errPub := centrifugo.NewHTTPAPIPublisher(errTS.URL, "key")
	if err := errPub.Publish(context.Background(), "room_chat:room-1", `{"count":1}`); err == nil {
		t.Fatalf("expected non-2xx response to fail")
	}
}

func TestMemoryPublisher(t *testing.T) {
	pub := centrifugo.NewMemoryPublisher()
	ctx := context.Background()
	if err := pub.Publish(ctx, "room_chat:1", `{"count":2}`); err != nil {
		t.Fatalf("Publish chat failed: %v", err)
	}
	if err := pub.Publish(ctx, "room_gift:1", `{"ledger_id":"l1"}`); err != nil {
		t.Fatalf("Publish gift failed: %v", err)
	}
	if err := pub.Publish(ctx, "room_chat:1", `{"count":3}`); err != nil {
		t.Fatalf("Publish second chat failed: %v", err)
	}
	all := pub.Messages()
	if len(all) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(all))
	}
	if all[0].Channel != "room_chat:1" || all[2].Channel != "room_chat:1" {
		t.Fatalf("unexpected message order: %+v", all)
	}
	chatMsgs := pub.MessagesByChannel("room_chat:1")
	if len(chatMsgs) != 2 {
		t.Fatalf("expected 2 chat messages, got %d", len(chatMsgs))
	}

	if err := pub.Publish(ctx, "", `{"count":1}`); err == nil {
		t.Fatalf("expected empty channel to fail")
	}
	if err := pub.Publish(ctx, "room_chat:1", "not-json"); err == nil {
		t.Fatalf("expected invalid payload to fail")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := pub.Publish(canceled, "room_chat:1", `{"count":1}`); err == nil {
		t.Fatalf("expected canceled context to fail")
	}
	if len(pub.Messages()) != 3 {
		t.Fatalf("failed publishes must not be recorded")
	}

	// Returned snapshots must be defensive copies.
	all[0] = centrifugo.PublishedMessage{Channel: "mutated", Payload: "{}"}
	if pub.Messages()[0].Channel != "room_chat:1" {
		t.Fatalf("Messages snapshot mutated internal state")
	}
}
