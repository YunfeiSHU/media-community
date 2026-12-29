package livekit_test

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

	"github.com/media-project/media-project/pkg/media/livekit"
)

func TestIssueAndVerifyAccessToken(t *testing.T) {
	const (
		apiKey    = "devkey"
		apiSecret = "secret-value"
		roomName  = "lk_room_1"
		identity  = "anchor-1"
	)
	ttl := time.Minute
	token, err := livekit.IssueAccessToken(apiKey, apiSecret, roomName, identity, true, ttl)
	if err != nil {
		t.Fatalf("IssueAccessToken failed: %v", err)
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

	claims, err := livekit.VerifyToken(apiKey, apiSecret, token)
	if err != nil {
		t.Fatalf("VerifyToken failed: %v", err)
	}
	if claims.Issuer != apiKey || claims.Subject != identity {
		t.Fatalf("unexpected issuer/subject: %+v", claims)
	}
	if !claims.Video.RoomJoin || claims.Video.Room != roomName || !claims.Video.CanPublish || !claims.Video.CanSubscribe {
		t.Fatalf("unexpected video grant: %+v", claims.Video)
	}
	if claims.ExpiresAt <= time.Now().Unix() || claims.ExpiresAt > time.Now().Add(ttl+5*time.Second).Unix() {
		t.Fatalf("unexpected expiry: %d", claims.ExpiresAt)
	}

	if _, err := livekit.VerifyToken(apiKey, "wrong-secret", token); err == nil {
		t.Fatalf("expected wrong secret to fail")
	}
	if _, err := livekit.VerifyToken("other-key", apiSecret, token); err == nil {
		t.Fatalf("expected issuer mismatch to fail")
	}
	if _, err := livekit.VerifyToken(apiKey, apiSecret, token+"tampered"); err == nil {
		t.Fatalf("expected tampered token to fail")
	}
	if _, err := livekit.VerifyToken(apiKey, apiSecret, "not-a-jwt"); err == nil {
		t.Fatalf("expected malformed token to fail")
	}
}

func TestIssueAccessTokenValidationAndExpiry(t *testing.T) {
	cases := []struct {
		name      string
		apiKey    string
		apiSecret string
		room      string
		identity  string
		ttl       time.Duration
	}{
		{name: "missing key", apiSecret: "s", room: "r", identity: "u", ttl: time.Minute},
		{name: "missing secret", apiKey: "k", room: "r", identity: "u", ttl: time.Minute},
		{name: "missing room", apiKey: "k", apiSecret: "s", identity: "u", ttl: time.Minute},
		{name: "missing identity", apiKey: "k", apiSecret: "s", room: "r", ttl: time.Minute},
		{name: "non-positive ttl", apiKey: "k", apiSecret: "s", room: "r", identity: "u", ttl: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := livekit.IssueAccessToken(tc.apiKey, tc.apiSecret, tc.room, tc.identity, true, tc.ttl); err == nil {
				t.Fatalf("expected error")
			}
		})
	}

	token, err := livekit.IssueAccessToken("k", "s", "r", "u", false, time.Millisecond)
	if err != nil {
		t.Fatalf("IssueAccessToken failed: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := livekit.VerifyToken("k", "s", token); err == nil {
		t.Fatalf("expected expired token to fail")
	}
}

func TestVerifyWebhookToken(t *testing.T) {
	const secret = "webhook-secret"
	body := []byte(`{"event":"participant_left","room":{"name":"lk_room_1"}}`)
	sum := sha256.Sum256(body)
	claims := map[string]any{
		"iss":    "devkey",
		"exp":    time.Now().Add(time.Minute).Unix(),
		"nbf":    time.Now().Add(-time.Minute).Unix(),
		"sha256": base64.StdEncoding.EncodeToString(sum[:]),
	}
	headerBytes, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	payloadBytes, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(payloadBytes)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	token := signingInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	if err := livekit.VerifyWebhookToken(secret, token, body); err != nil {
		t.Fatalf("VerifyWebhookToken failed: %v", err)
	}
	if err := livekit.VerifyWebhookToken("wrong", token, body); err == nil {
		t.Fatalf("expected wrong secret to fail")
	}
	if err := livekit.VerifyWebhookToken(secret, token, []byte(`{"event":"egress_ended"}`)); err == nil {
		t.Fatalf("expected body hash mismatch to fail")
	}
}

func TestVerifyWebhookTokenWithIssuer(t *testing.T) {
	const (
		apiKey    = "devkey"
		apiSecret = "webhook-secret"
	)
	body := []byte(`{"event":"participant_left","room":{"name":"lk_room_1"}}`)
	signWebhook := func(issuer string) string {
		t.Helper()
		sum := sha256.Sum256(body)
		claims := map[string]any{
			"iss":    issuer,
			"exp":    time.Now().Add(time.Minute).Unix(),
			"nbf":    time.Now().Add(-time.Minute).Unix(),
			"sha256": base64.StdEncoding.EncodeToString(sum[:]),
		}
		headerBytes, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
		payloadBytes, _ := json.Marshal(claims)
		signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(payloadBytes)
		mac := hmac.New(sha256.New, []byte(apiSecret))
		mac.Write([]byte(signingInput))
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}

	validToken := signWebhook(apiKey)
	if err := livekit.VerifyWebhookTokenWithIssuer(apiKey, apiSecret, validToken, body); err != nil {
		t.Fatalf("valid issuer token failed: %v", err)
	}
	if err := livekit.VerifyWebhookToken(apiSecret, validToken, body); err != nil {
		t.Fatalf("VerifyWebhookToken compatibility failed: %v", err)
	}
	if err := livekit.VerifyWebhookTokenWithIssuer("other-key", apiSecret, validToken, body); err == nil {
		t.Fatalf("issuer mismatch must fail")
	}
	if err := livekit.VerifyWebhookTokenWithIssuer("", apiSecret, validToken, body); err != nil {
		t.Fatalf("empty apiKey must skip issuer check: %v", err)
	}
	wrongIssuerToken := signWebhook("another-key")
	if err := livekit.VerifyWebhookTokenWithIssuer(apiKey, apiSecret, wrongIssuerToken, body); err == nil {
		t.Fatalf("token signed with wrong issuer must fail")
	}
	if err := livekit.VerifyWebhookTokenWithIssuer(apiKey, apiSecret, validToken, []byte(`{"event":"egress_ended"}`)); err == nil {
		t.Fatalf("body hash mismatch must fail with issuer check enabled")
	}
	if err := livekit.VerifyWebhookTokenWithIssuer(apiKey, "", validToken, body); err == nil {
		t.Fatalf("empty apiSecret must fail closed")
	}
}

func TestHTTPClientTwirpEndpoints(t *testing.T) {
	type recordedCall struct {
		Path string
		Body map[string]any
	}
	var calls []recordedCall
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		calls = append(calls, recordedCall{Path: r.URL.Path, Body: body})
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected application/json content type, got %q", ct)
		}
		authHeader := r.Header.Get("Authorization")
		if !strings.HasPrefix(authHeader, "Bearer ") {
			t.Errorf("expected Bearer Authorization header on %s, got %q", r.URL.Path, authHeader)
		} else {
			parts := strings.Split(strings.TrimPrefix(authHeader, "Bearer "), ".")
			if len(parts) != 3 {
				t.Errorf("expected 3-part admin JWT on %s", r.URL.Path)
			} else if payload, err := base64.RawURLEncoding.DecodeString(parts[1]); err != nil {
				t.Errorf("decode admin JWT payload on %s: %v", r.URL.Path, err)
			} else {
				var claims livekit.AccessTokenClaims
				if err := json.Unmarshal(payload, &claims); err != nil {
					t.Errorf("unmarshal admin JWT claims on %s: %v", r.URL.Path, err)
				} else if claims.Issuer != "devkey" || !claims.Video.RoomAdmin {
					t.Errorf("unexpected admin JWT claims on %s: %+v", r.URL.Path, claims)
				}
			}
		}
		switch r.URL.Path {
		case "/twirp/livekit.RoomService/ListParticipants":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"participants":[{"identity":"guest-1","tracks":[{"sid":"TR_1","source":"MICROPHONE"},{"sid":"VIDEO","source":"CAMERA"},{"sid":"TR_2","source":"MICROPHONE"}]}]}`))
		case "/twirp/livekit.Egress/StartRoomCompositeEgress":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"egress_id":"EG_001"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()

	client := livekit.NewHTTPClient(ts.URL, "devkey", "secret")
	ctx := context.Background()

	if err := client.CreateRoom(ctx, "lk_room_1"); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	egressID, err := client.StartRoomCompositeEgress(ctx, livekit.EgressRequest{
		RoomName:  "lk_room_1",
		Layout:    "grid",
		OutputURL: "rtmp://localhost:1935/live/room_1?key=sk_1",
	})
	if err != nil || egressID != "EG_001" {
		t.Fatalf("StartRoomCompositeEgress failed: id=%q err=%v", egressID, err)
	}
	if err := client.MuteParticipant(ctx, "lk_room_1", "guest-1", true); err != nil {
		t.Fatalf("MuteParticipant failed: %v", err)
	}
	if err := client.RemoveParticipant(ctx, "lk_room_1", "guest-1"); err != nil {
		t.Fatalf("RemoveParticipant failed: %v", err)
	}
	if err := client.StopEgress(ctx, "EG_001"); err != nil {
		t.Fatalf("StopEgress failed: %v", err)
	}
	if err := client.StopEgress(ctx, ""); err == nil {
		t.Fatalf("expected empty egress id to fail")
	}

	if len(calls) != 7 {
		t.Fatalf("expected 7 Twirp calls, got %d: %+v", len(calls), calls)
	}
	if calls[0].Path != "/twirp/livekit.RoomService/CreateRoom" || calls[0].Body["name"] != "lk_room_1" {
		t.Fatalf("unexpected CreateRoom call: %+v", calls[0])
	}
	start := calls[1]
	if start.Path != "/twirp/livekit.Egress/StartRoomCompositeEgress" {
		t.Fatalf("unexpected egress path: %s", start.Path)
	}
	if start.Body["room_name"] != "lk_room_1" || start.Body["layout"] != "grid" {
		t.Fatalf("unexpected egress body: %+v", start.Body)
	}
	outputs, ok := start.Body["stream_outputs"].([]any)
	if !ok || len(outputs) != 1 {
		t.Fatalf("unexpected stream_outputs: %+v", start.Body["stream_outputs"])
	}
	output := outputs[0].(map[string]any)
	if output["protocol"] != "RTMP" {
		t.Fatalf("unexpected stream protocol: %+v", output)
	}
	urls := output["urls"].([]any)
	if len(urls) != 1 || urls[0] != "rtmp://localhost:1935/live/room_1?key=sk_1" {
		t.Fatalf("unexpected stream urls: %+v", urls)
	}
	if calls[2].Path != "/twirp/livekit.RoomService/ListParticipants" || calls[2].Body["room"] != "lk_room_1" {
		t.Fatalf("unexpected ListParticipants call: %+v", calls[2])
	}
	for i, wantTrack := range []string{"TR_1", "TR_2"} {
		muteCall := calls[3+i]
		if muteCall.Path != "/twirp/livekit.RoomService/MutePublishedTrack" {
			t.Fatalf("unexpected mute path: %s", muteCall.Path)
		}
		if muteCall.Body["room"] != "lk_room_1" || muteCall.Body["identity"] != "guest-1" ||
			muteCall.Body["track_sid"] != wantTrack || muteCall.Body["muted"] != true {
			t.Fatalf("unexpected mute body: %+v", muteCall.Body)
		}
	}
	remove := calls[5]
	if remove.Path != "/twirp/livekit.RoomService/RemoveParticipant" ||
		remove.Body["room"] != "lk_room_1" || remove.Body["identity"] != "guest-1" {
		t.Fatalf("unexpected RemoveParticipant call: %+v", remove)
	}
	stop := calls[6]
	if stop.Path != "/twirp/livekit.Egress/StopEgress" || stop.Body["egress_id"] != "EG_001" {
		t.Fatalf("unexpected StopEgress call: %+v", stop)
	}
}

func TestHTTPClientErrorsAndIssueToken(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/twirp/livekit.RoomService/CreateRoom" {
			http.Error(w, `{"code":"internal","msg":"boom"}`, http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"egressId":"EG_camel"}`))
	}))
	defer ts.Close()

	client := livekit.NewHTTPClient(ts.URL, "devkey", "secret")
	if err := client.CreateRoom(context.Background(), "lk_room_1"); err == nil {
		t.Fatalf("expected non-2xx CreateRoom to fail")
	}
	if err := client.CreateRoom(context.Background(), ""); err == nil {
		t.Fatalf("expected empty room name to fail")
	}
	egressID, err := client.StartRoomCompositeEgress(context.Background(), livekit.EgressRequest{
		RoomName:  "lk_room_1",
		Layout:    "grid",
		OutputURL: "rtmp://localhost:1935/live/room_1?key=sk_1",
	})
	if err != nil || egressID != "EG_camel" {
		t.Fatalf("expected camelCase egressId to decode, got id=%q err=%v", egressID, err)
	}
	if _, err := client.StartRoomCompositeEgress(context.Background(), livekit.EgressRequest{}); err == nil {
		t.Fatalf("expected missing egress fields to fail")
	}

	token, err := client.IssueToken("lk_room_1", "anchor-1", true)
	if err != nil {
		t.Fatalf("IssueToken failed: %v", err)
	}
	claims, err := livekit.VerifyToken("devkey", "secret", token)
	if err != nil {
		t.Fatalf("VerifyToken failed: %v", err)
	}
	if claims.Video.Room != "lk_room_1" || claims.Subject != "anchor-1" || !claims.Video.CanPublish {
		t.Fatalf("unexpected token claims: %+v", claims)
	}
}

func TestRemoveParticipantIdempotent404AndAuthError(t *testing.T) {
	statusCode := http.StatusNotFound
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/twirp/livekit.RoomService/RemoveParticipant" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Errorf("expected Bearer admin token")
		}
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(`{"code":"not_found","msg":"participant does not exist"}`))
	}))
	defer ts.Close()

	client := livekit.NewHTTPClient(ts.URL, "devkey", "secret")
	if err := client.RemoveParticipant(context.Background(), "lk_room_1", "guest-gone"); err != nil {
		t.Fatalf("expected 404 RemoveParticipant to be idempotent, got %v", err)
	}

	statusCode = http.StatusUnauthorized
	if err := client.RemoveParticipant(context.Background(), "lk_room_1", "guest-gone"); err == nil {
		t.Fatalf("expected 401 RemoveParticipant to fail")
	}
}
