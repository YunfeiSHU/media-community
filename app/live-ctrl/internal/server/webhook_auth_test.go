package server_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type webhookTestVod struct{}

func (webhookTestVod) CreateVodFromDVR(_ context.Context, _, _, _ string) (string, error) {
	return "vod_dvr_test", nil
}

func newWebhookTestServer(t *testing.T, cfg server.WebhookAuthConfig) (*server.Servers, *biz.LiveUsecase) {
	t.Helper()
	repo := data.NewMemoryLiveRepo()
	uc := biz.NewLiveUsecase(repo, webhookTestVod{}, nil, nil)
	srvs := server.NewServers(server.ServerConfig{
		GRPCAddr:    ":0",
		WebhookAddr: ":0",
		WebhookAuth: cfg,
	}, service.NewLiveService(uc))
	return srvs, uc
}

func postWebhook(t *testing.T, srvs *server.Servers, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srvs.WebhookHTTP.ServeHTTP(rec, req)
	return rec
}

func hmacHex(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func mustProtoJSON(t *testing.T, msg proto.Message) []byte {
	t.Helper()
	body, err := protojson.Marshal(msg)
	if err != nil {
		t.Fatalf("protojson marshal: %v", err)
	}
	return body
}

func TestWebhookAuth_SRS_Returns401AndAcceptsValidSignatures(t *testing.T) {
	const secret = "srs-hook-secret"
	srvs, uc := newWebhookTestServer(t, server.WebhookAuthConfig{SRSHookSecret: secret})
	ctx := context.Background()
	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid: "anchor-1", Title: "webhook test", MaxMicSlots: 4,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	room := created.GetRoom()

	// Unsigned publish is rejected before the handler runs.
	publishBody := mustProtoJSON(t, &livev1.OnSrsPublishRequest{
		Action:   "on_publish",
		ClientId: "cid-webhook-1",
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream(),
		Param:    "?key=" + room.GetStreamKey(),
	})
	rec := postWebhook(t, srvs, "/v1/hooks/srs/publish", publishBody, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned publish status=%d body=%s, want 401", rec.Code, rec.Body.String())
	}
	assertUnauthorizedBody(t, rec.Body.Bytes(), "unauthorized srs webhook")
	stored, _ := uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("forged publish must not change room status, got %v", stored.GetStatus())
	}

	// Valid HMAC over the raw body passes and Kratos still binds the restored body.
	rec = postWebhook(t, srvs, "/v1/hooks/srs/publish", publishBody, map[string]string{
		"X-Srs-Hook-Signature": hmacHex(secret, publishBody),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("signed publish status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var pubResp livev1.OnSrsPublishResponse
	if err := protojson.Unmarshal(rec.Body.Bytes(), &pubResp); err != nil {
		t.Fatalf("decode publish response: %v body=%s", err, rec.Body.String())
	}
	if pubResp.GetCode() != 0 {
		t.Fatalf("signed publish code=%d message=%s, want 0", pubResp.GetCode(), pubResp.GetMessage())
	}
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("signed publish status=%v, want LIVE", stored.GetStatus())
	}

	unpublishBody := mustProtoJSON(t, &livev1.OnSrsUnpublishRequest{ClientId: "cid-webhook-1",
		Action: "on_unpublish",
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
	})
	// Missing signature on unpublish is rejected and leaves the room LIVE.
	rec = postWebhook(t, srvs, "/v1/hooks/srs/unpublish", unpublishBody, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned unpublish status=%d, want 401", rec.Code)
	}
	// Wrong signature is rejected and leaves the room LIVE.
	rec = postWebhook(t, srvs, "/v1/hooks/srs/unpublish", unpublishBody, map[string]string{
		"X-Webhook-Signature": "sha256=deadbeef",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-sig unpublish status=%d, want 401", rec.Code)
	}
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("rejected unpublish must not change status, got %v", stored.GetStatus())
	}

	// SRS native URL query hook_secret token fallback is accepted for DVR.
	dvrBody := mustProtoJSON(t, &livev1.OnSrsDvrRequest{
		Action: "on_dvr",
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
		File:   "/data/dvr/webhook.mp4",
	})
	dvrPath := "/v1/hooks/srs/dvr?hook_secret=" + url.QueryEscape(secret)
	rec = postWebhook(t, srvs, dvrPath, dvrBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("query-token DVR status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var dvrResp livev1.OnSrsDvrResponse
	if err := protojson.Unmarshal(rec.Body.Bytes(), &dvrResp); err != nil {
		t.Fatalf("decode DVR response: %v", err)
	}
	if dvrResp.GetCode() != 0 {
		t.Fatalf("query-token DVR code=%d, want 0", dvrResp.GetCode())
	}
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetDvrVideoId() != "vod_dvr_test" {
		t.Fatalf("dvr_video_id=%q, want vod_dvr_test", stored.GetDvrVideoId())
	}

	// Invalid query token is rejected.
	rec = postWebhook(t, srvs, "/v1/hooks/srs/dvr?token=wrong", dvrBody, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong query token status=%d, want 401", rec.Code)
	}

	// URL query token fallback on unpublish succeeds.
	rec = postWebhook(t, srvs, "/v1/hooks/srs/unpublish?token="+url.QueryEscape(secret), unpublishBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("query-token unpublish status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("query-token unpublish status=%v, want IDLE", stored.GetStatus())
	}

	// X-Webhook-Signature with optional sha256= prefix is accepted.
	rec = postWebhook(t, srvs, "/v1/hooks/srs/publish", publishBody, map[string]string{
		"X-Webhook-Signature": "sha256=" + hmacHex(secret, publishBody),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("prefixed X-Webhook-Signature publish status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("prefixed-header publish status=%v, want LIVE", stored.GetStatus())
	}
}

func TestWebhookAuth_SRS_EmptySecretFailsClosedUnlessInsecure(t *testing.T) {
	ctx := context.Background()
	roomReq := func(uc *biz.LiveUsecase) *livev1.LiveRoom {
		created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
			AnchorUid: "anchor-1", Title: "insecure test", MaxMicSlots: 2,
		})
		if err != nil {
			t.Fatalf("CreateRoom failed: %v", err)
		}
		return created.GetRoom()
	}
	unpublishFor := func(room *livev1.LiveRoom) []byte {
		return mustProtoJSON(t, &livev1.OnSrsUnpublishRequest{
			Action: "on_unpublish", App: room.GetSrsApp(), Stream: room.GetSrsStream(),
		})
	}

	srvsClosed, ucClosed := newWebhookTestServer(t, server.WebhookAuthConfig{})
	roomClosed := roomReq(ucClosed)
	if _, err := ucClosed.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App: roomClosed.GetSrsApp(), Stream: roomClosed.GetSrsStream(), Param: "?key=" + roomClosed.GetStreamKey(),
	}); err != nil {
		t.Fatalf("internal publish failed: %v", err)
	}
	rec := postWebhook(t, srvsClosed, "/v1/hooks/srs/unpublish", unpublishFor(roomClosed), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty SRS secret without insecure flag status=%d, want 401", rec.Code)
	}
	assertUnauthorizedBody(t, rec.Body.Bytes(), "unauthorized srs webhook")
	stored, _ := ucClosed.GetRoom(ctx, roomClosed.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("fail-closed request must not change room status, got %v", stored.GetStatus())
	}

	srvsOpen, ucOpen := newWebhookTestServer(t, server.WebhookAuthConfig{AllowInsecureWebhooks: true})
	roomOpen := roomReq(ucOpen)
	if _, err := ucOpen.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App: roomOpen.GetSrsApp(), Stream: roomOpen.GetSrsStream(), Param: "?key=" + roomOpen.GetStreamKey(),
	}); err != nil {
		t.Fatalf("internal publish for insecure server failed: %v", err)
	}
	rec = postWebhook(t, srvsOpen, "/v1/hooks/srs/unpublish", unpublishFor(roomOpen), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("AllowInsecureWebhooks unpublish status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
}

func mustWebhookJWT(t *testing.T, apiKey, secret string, body []byte) string {
	t.Helper()
	sum := sha256.Sum256(body)
	claims := map[string]any{
		"iss":    apiKey,
		"exp":    time.Now().Add(time.Minute).Unix(),
		"nbf":    time.Now().Add(-time.Minute).Unix(),
		"sha256": base64.StdEncoding.EncodeToString(sum[:]),
	}
	headerBytes, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	payloadBytes, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(payloadBytes)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestWebhookAuth_LiveKit_Returns401AndAcceptsValidJWT(t *testing.T) {
	const (
		apiKey    = "devkey"
		apiSecret = "livekit-webhook-secret"
	)
	srvs, _ := newWebhookTestServer(t, server.WebhookAuthConfig{
		LiveKitAPIKey:    apiKey,
		LiveKitAPISecret: apiSecret,
	})
	body := mustProtoJSON(t, &livev1.OnLiveKitWebhookRequest{
		Event:    "egress_ended",
		RoomName: "lk_missing",
		EgressId: "EG_missing",
	})

	// Missing Authorization is rejected.
	rec := postWebhook(t, srvs, "/v1/hooks/livekit", body, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned livekit webhook status=%d, want 401", rec.Code)
	}
	assertUnauthorizedBody(t, rec.Body.Bytes(), "unauthorized livekit webhook")

	token := mustWebhookJWT(t, apiKey, apiSecret, body)
	// Bearer token passes and reaches the handler.
	rec = postWebhook(t, srvs, "/v1/hooks/livekit", body, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid livekit Bearer webhook status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var lkResp livev1.OnLiveKitWebhookResponse
	if err := protojson.Unmarshal(rec.Body.Bytes(), &lkResp); err != nil {
		t.Fatalf("decode livekit response: %v", err)
	}
	if lkResp.GetAccepted() {
		t.Fatalf("unknown livekit room must not be accepted")
	}

	// Raw JWT without the Bearer prefix is also accepted.
	rec = postWebhook(t, srvs, "/v1/hooks/livekit", body, map[string]string{
		"Authorization": token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("raw JWT livekit webhook status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}

	// Body tampering must fail the sha256 claim check.
	rec = postWebhook(t, srvs, "/v1/hooks/livekit", []byte(`{"event":"unknown_event","room_name":"tampered"}`), map[string]string{
		"Authorization": "Bearer " + token,
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered livekit body status=%d, want 401", rec.Code)
	}
	assertUnauthorizedBody(t, rec.Body.Bytes(), "unauthorized livekit webhook")

	// Wrong issuer claim is rejected when LIVEKIT_API_KEY is configured.
	wrongIssuer := mustWebhookJWT(t, "other-key", apiSecret, body)
	rec = postWebhook(t, srvs, "/v1/hooks/livekit", body, map[string]string{
		"Authorization": "Bearer " + wrongIssuer,
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong issuer livekit token status=%d, want 401", rec.Code)
	}

	// Wrong secret is rejected.
	wrongSecret := mustWebhookJWT(t, apiKey, "wrong-secret", body)
	rec = postWebhook(t, srvs, "/v1/hooks/livekit", body, map[string]string{
		"Authorization": "Bearer " + wrongSecret,
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret livekit token status=%d, want 401", rec.Code)
	}
}

func TestWebhookAuth_LiveKit_EmptySecretFailsClosedUnlessInsecure(t *testing.T) {
	body := mustProtoJSON(t, &livev1.OnLiveKitWebhookRequest{
		Event:    "unknown_event",
		RoomName: "lk_missing",
	})
	srvsClosed, _ := newWebhookTestServer(t, server.WebhookAuthConfig{})
	rec := postWebhook(t, srvsClosed, "/v1/hooks/livekit", body, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty livekit secret without insecure flag status=%d, want 401", rec.Code)
	}
	assertUnauthorizedBody(t, rec.Body.Bytes(), "unauthorized livekit webhook")

	srvsOpen, _ := newWebhookTestServer(t, server.WebhookAuthConfig{AllowInsecureWebhooks: true})
	rec = postWebhook(t, srvsOpen, "/v1/hooks/livekit", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("AllowInsecureWebhooks livekit status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
}

func assertBodyTooLarge(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s, want 413", rec.Code, rec.Body.String())
	}
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("413 body is not JSON: %v body=%s", err, rec.Body.String())
	}
	if payload.Code != 413 || payload.Message != "webhook body too large" {
		t.Fatalf("413 payload = %+v, want code=413 message=webhook body too large", payload)
	}
}

func TestWebhookAuth_OversizedBodyReturns413AndKeepsRoomState(t *testing.T) {
	const (
		secret    = "srs-hook-secret"
		apiKey    = "devkey"
		apiSecret = "livekit-webhook-secret"
	)
	srvs, uc := newWebhookTestServer(t, server.WebhookAuthConfig{
		SRSHookSecret:    secret,
		LiveKitAPIKey:    apiKey,
		LiveKitAPISecret: apiSecret,
	})
	ctx := context.Background()
	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid: "anchor-1", Title: "oversized webhook", MaxMicSlots: 4,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	room := created.GetRoom()
	bigBody := bytes.Repeat([]byte("a"), (1<<20)+1)

	// Oversized SRS publish with a valid query token is rejected and keeps IDLE.
	srsPath := "/v1/hooks/srs/publish?hook_secret=" + url.QueryEscape(secret)
	rec := postWebhook(t, srvs, srsPath, bigBody, nil)
	assertBodyTooLarge(t, rec)
	stored, _ := uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("oversized publish must not change room status, got %v", stored.GetStatus())
	}

	// Unknown-length streaming body (ContentLength=-1) must hit the LimitReader
	// guard rather than the ContentLength fast path.
	streamReq := httptest.NewRequest(http.MethodPost, srsPath, struct{ io.Reader }{bytes.NewReader(bigBody)})
	streamReq.Header.Set("Content-Type", "application/json")
	streamReq.ContentLength = -1
	streamRec := httptest.NewRecorder()
	srvs.WebhookHTTP.ServeHTTP(streamRec, streamReq)
	assertBodyTooLarge(t, streamRec)
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("streaming oversized publish must not change room status, got %v", stored.GetStatus())
	}

	// Bring the room LIVE with a valid small publish.
	publishBody := mustProtoJSON(t, &livev1.OnSrsPublishRequest{
		Action:   "on_publish",
		ClientId: "cid-webhook-1",
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream(),
		Param:    "?key=" + room.GetStreamKey(),
	})
	rec = postWebhook(t, srvs, "/v1/hooks/srs/publish", publishBody, map[string]string{
		"X-Srs-Hook-Signature": hmacHex(secret, publishBody),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("signed publish status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}

	// Oversized SRS unpublish with a valid query token must not mark it IDLE.
	rec = postWebhook(t, srvs, "/v1/hooks/srs/unpublish?token="+url.QueryEscape(secret), bigBody, nil)
	assertBodyTooLarge(t, rec)
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("oversized unpublish must not change room status, got %v", stored.GetStatus())
	}

	// Oversized LiveKit webhook with an otherwise valid JWT is rejected too.
	lkToken := mustWebhookJWT(t, apiKey, apiSecret, bigBody)
	rec = postWebhook(t, srvs, "/v1/hooks/livekit", bigBody, map[string]string{
		"Authorization": "Bearer " + lkToken,
	})
	assertBodyTooLarge(t, rec)
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("oversized livekit webhook must not change room status, got %v", stored.GetStatus())
	}
}

func assertUnauthorizedBody(t *testing.T, body []byte, wantMessage string) {
	t.Helper()
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unauthorized body is not JSON: %v body=%s", err, string(body))
	}
	if payload.Code != 401 || payload.Message != wantMessage {
		t.Fatalf("unauthorized payload = %+v, want code=401 message=%q", payload, wantMessage)
	}
	if !strings.Contains(string(body), `"code":401`) {
		t.Fatalf("unauthorized body missing code field: %s", string(body))
	}
}
