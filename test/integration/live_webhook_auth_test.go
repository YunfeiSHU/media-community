package integration_test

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
	"net/url"
	"strings"
	"testing"
	"time"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func marshalWebhookBody(t *testing.T, msg proto.Message) []byte {
	t.Helper()
	body, err := protojson.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal webhook body: %v", err)
	}
	return body
}

func signSRSWebhook(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func signLiveKitWebhookJWT(t *testing.T, apiKey, secret string, body []byte) string {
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

func postWebhookHTTP(t *testing.T, client *http.Client, endpoint string, body []byte, headers map[string]string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build webhook request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatalf("read webhook response: %v", err)
	}
	return resp.StatusCode, respBody
}

func postWebhookHTTPStream(t *testing.T, client *http.Client, endpoint string, body io.Reader, headers map[string]string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, body)
	if err != nil {
		t.Fatalf("build streaming webhook request: %v", err)
	}
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatalf("read webhook response: %v", err)
	}
	return resp.StatusCode, respBody
}

func TestLiveWebhookAuth_EndToEndRegression(t *testing.T) {
	liveSrv, err := livectrl.StartLoopback()
	if err != nil {
		t.Fatalf("start live-ctrl loopback: %v", err)
	}
	t.Cleanup(liveSrv.Stop)

	liveConn := newGRPCConn(t, liveSrv.GRPCAddr)
	liveClient := livev1.NewLiveServiceClient(liveConn)
	httpClient := newLoopbackHTTPClient(t)
	baseURL := "http://" + liveSrv.WebhookHTTPAddr
	ctx := context.Background()

	created, err := liveClient.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-webhook-it",
		Title:       "webhook auth integration",
		MaxMicSlots: 4,
	})
	if err != nil {
		t.Fatalf("CreateRoom via loopback gRPC failed: %v", err)
	}
	room := created.GetRoom()
	if room.GetRoomId() == "" || room.GetStreamKey() == "" {
		t.Fatalf("CreateRoom returned incomplete room: %+v", room)
	}
	roomStatus := func() livev1.RoomStatus {
		t.Helper()
		got, err := liveClient.GetRoom(ctx, &livev1.GetRoomRequest{RoomId: room.GetRoomId()})
		if err != nil {
			t.Fatalf("GetRoom failed: %v", err)
		}
		return got.GetRoom().GetStatus()
	}

	publishBody := marshalWebhookBody(t, &livev1.OnSrsPublishRequest{
		Action:   "on_publish",
		ClientId: "srs-it-client-1",
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream(),
		Param:    "?key=" + room.GetStreamKey(),
	})

	// Forged unsigned publish must be rejected with 401 and leave the room IDLE.
	status, respBody := postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/srs/publish", publishBody, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("unsigned publish status=%d body=%s, want 401", status, string(respBody))
	}
	if !strings.Contains(string(respBody), `"code":401`) || !strings.Contains(string(respBody), "unauthorized srs webhook") {
		t.Fatalf("unexpected 401 payload: %s", string(respBody))
	}
	if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("forged publish changed room status to %v", got)
	}

	// Legitimately signed publish passes auth and the Kratos handler binds the restored body.
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/srs/publish", publishBody, map[string]string{
		"X-Srs-Hook-Signature": signSRSWebhook(livectrl.LoopbackSRSHookSecret, publishBody),
	})
	if status != http.StatusOK {
		t.Fatalf("signed publish status=%d body=%s, want 200", status, string(respBody))
	}
	var pubResp livev1.OnSrsPublishResponse
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(respBody, &pubResp); err != nil {
		t.Fatalf("decode publish response: %v body=%s", err, string(respBody))
	}
	if pubResp.GetCode() != 0 {
		t.Fatalf("signed publish code=%d message=%s, want 0", pubResp.GetCode(), pubResp.GetMessage())
	}
	if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("signed publish status=%v, want LIVE", got)
	}

	// Forged unpublish must be rejected and leave the LIVE room untouched.
	unpublishBody := marshalWebhookBody(t, &livev1.OnSrsUnpublishRequest{
		Action:   "on_unpublish",
		ClientId: "srs-it-client-1",
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream(),
	})
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/srs/unpublish", unpublishBody, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("forged unpublish status=%d body=%s, want 401", status, string(respBody))
	}
	if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("forged unpublish changed room status to %v", got)
	}

	// Signed unpublish without client_id or with a stale client_id must not
	// close the active publish session (protected by publish-instance guard).
	for _, tc := range []struct {
		name     string
		clientID string
	}{
		{name: "missing client_id", clientID: ""},
		{name: "stale client_id", clientID: "srs-it-client-stale"},
	} {
		staleBody := marshalWebhookBody(t, &livev1.OnSrsUnpublishRequest{
			Action:   "on_unpublish",
			ClientId: tc.clientID,
			App:      room.GetSrsApp(),
			Stream:   room.GetSrsStream(),
		})
		status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/srs/unpublish", staleBody, map[string]string{
			"X-Webhook-Signature": "sha256=" + signSRSWebhook(livectrl.LoopbackSRSHookSecret, staleBody),
		})
		if status != http.StatusOK {
			t.Fatalf("%s unpublish status=%d body=%s, want 200", tc.name, status, string(respBody))
		}
		if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_LIVE {
			t.Fatalf("%s unpublish unexpectedly changed room status to %v, want LIVE", tc.name, got)
		}
	}

	// DVR via native SRS query token fallback works end-to-end.
	dvrBody := marshalWebhookBody(t, &livev1.OnSrsDvrRequest{
		Action: "on_dvr",
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
		File:   "/data/dvr/webhook-integration.mp4",
	})
	dvrEndpoint := baseURL + "/v1/hooks/srs/dvr?hook_secret=" + url.QueryEscape(livectrl.LoopbackSRSHookSecret)
	status, respBody = postWebhookHTTP(t, httpClient, dvrEndpoint, dvrBody, nil)
	if status != http.StatusOK {
		t.Fatalf("query-token DVR status=%d body=%s, want 200", status, string(respBody))
	}
	var dvrResp livev1.OnSrsDvrResponse
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(respBody, &dvrResp); err != nil {
		t.Fatalf("decode DVR response: %v body=%s", err, string(respBody))
	}
	if dvrResp.GetCode() != 0 {
		t.Fatalf("query-token DVR code=%d, want 0", dvrResp.GetCode())
	}
	gotRoom, err := liveClient.GetRoom(ctx, &livev1.GetRoomRequest{RoomId: room.GetRoomId()})
	if err != nil {
		t.Fatalf("GetRoom after DVR failed: %v", err)
	}
	if gotRoom.GetRoom().GetDvrVideoId() == "" {
		t.Fatalf("DVR hook did not persist dvr_video_id")
	}

	// Invalid query token DVR is rejected.
	status, _ = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/srs/dvr?token=forged", dvrBody, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("forged query-token DVR status=%d, want 401", status)
	}

	// Legitimately signed unpublish (X-Webhook-Signature + sha256= prefix) transitions to IDLE.
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/srs/unpublish", unpublishBody, map[string]string{
		"X-Webhook-Signature": "sha256=" + signSRSWebhook(livectrl.LoopbackSRSHookSecret, unpublishBody),
	})
	if status != http.StatusOK {
		t.Fatalf("signed unpublish status=%d body=%s, want 200", status, string(respBody))
	}
	var unpubResp livev1.OnSrsUnpublishResponse
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(respBody, &unpubResp); err != nil {
		t.Fatalf("decode unpublish response: %v", err)
	}
	if unpubResp.GetCode() != 0 {
		t.Fatalf("signed unpublish code=%d, want 0", unpubResp.GetCode())
	}
	if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("signed unpublish status=%v, want IDLE", got)
	}

	// LiveKit webhook JWT authentication.
	lkBody := marshalWebhookBody(t, &livev1.OnLiveKitWebhookRequest{
		Event:    "egress_ended",
		RoomName: "lk_it_missing",
		EgressId: "EG_it_missing",
	})
	lkToken := signLiveKitWebhookJWT(t, livectrl.LoopbackLiveKitAPIKey, livectrl.LoopbackLiveKitAPISecret, lkBody)

	// Missing Authorization is rejected with the LiveKit-specific 401 payload.
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/livekit", lkBody, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("unsigned livekit webhook status=%d body=%s, want 401", status, string(respBody))
	}
	if !strings.Contains(string(respBody), `"code":401`) || !strings.Contains(string(respBody), "unauthorized livekit webhook") {
		t.Fatalf("unexpected livekit 401 payload: %s", string(respBody))
	}

	// Wrong issuer claim is rejected even with a correctly signed body hash.
	wrongIssuerToken := signLiveKitWebhookJWT(t, "wrong-issuer-key", livectrl.LoopbackLiveKitAPISecret, lkBody)
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/livekit", lkBody, map[string]string{
		"Authorization": "Bearer " + wrongIssuerToken,
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("wrong-issuer livekit webhook status=%d body=%s, want 401", status, string(respBody))
	}
	if !strings.Contains(string(respBody), `"code":401`) || !strings.Contains(string(respBody), "unauthorized livekit webhook") {
		t.Fatalf("unexpected livekit wrong-issuer 401 payload: %s", string(respBody))
	}

	// Correct issuer with a valid Bearer JWT passes auth and reaches the handler.
	// Valid Bearer JWT passes auth and reaches the handler.
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/livekit", lkBody, map[string]string{
		"Authorization": "Bearer " + lkToken,
	})
	if status != http.StatusOK {
		t.Fatalf("valid livekit webhook status=%d body=%s, want 200", status, string(respBody))
	}
	var lkResp livev1.OnLiveKitWebhookResponse
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(respBody, &lkResp); err != nil {
		t.Fatalf("decode livekit response: %v body=%s", err, string(respBody))
	}

	// Raw JWT without "Bearer " is also accepted.
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/livekit", lkBody, map[string]string{
		"Authorization": lkToken,
	})
	if status != http.StatusOK {
		t.Fatalf("raw JWT livekit webhook status=%d body=%s, want 200", status, string(respBody))
	}

	// Tampered body with a valid token must fail the body hash check.
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/livekit",
		[]byte(`{"event":"egress_ended","room_name":"lk_tampered"}`),
		map[string]string{"Authorization": "Bearer " + lkToken})
	if status != http.StatusUnauthorized {
		t.Fatalf("tampered livekit webhook status=%d body=%s, want 401", status, string(respBody))
	}

	// Oversized SRS webhook with a valid query token returns 413 and keeps room IDLE.
	bigBody := bytes.Repeat([]byte("x"), (1<<20)+1)
	status, respBody = postWebhookHTTP(t, httpClient,
		baseURL+"/v1/hooks/srs/publish?hook_secret="+url.QueryEscape(livectrl.LoopbackSRSHookSecret),
		bigBody, nil)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized SRS webhook status=%d body=%s, want 413", status, string(respBody))
	}
	if !strings.Contains(string(respBody), `"code":413`) || !strings.Contains(string(respBody), "webhook body too large") {
		t.Fatalf("unexpected 413 payload: %s", string(respBody))
	}
	if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("oversized SRS webhook changed room status to %v", got)
	}

	// Unknown-length streaming SRS webhook (ContentLength=-1) with a valid query
	// token must return 413 and leave the room IDLE.
	streamBody := struct{ io.Reader }{bytes.NewReader(bigBody)}
	status, respBody = postWebhookHTTPStream(t, httpClient,
		baseURL+"/v1/hooks/srs/publish?hook_secret="+url.QueryEscape(livectrl.LoopbackSRSHookSecret),
		streamBody, nil)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("streaming oversized SRS webhook status=%d body=%s, want 413", status, string(respBody))
	}
	if !strings.Contains(string(respBody), `"code":413`) || !strings.Contains(string(respBody), "webhook body too large") {
		t.Fatalf("unexpected streaming 413 payload: %s", string(respBody))
	}
	if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("streaming oversized SRS webhook changed room status to %v", got)
	}

	// Oversized LiveKit webhook with an otherwise valid JWT returns 413.
	bigLKToken := signLiveKitWebhookJWT(t, livectrl.LoopbackLiveKitAPIKey, livectrl.LoopbackLiveKitAPISecret, bigBody)
	status, respBody = postWebhookHTTP(t, httpClient, baseURL+"/v1/hooks/livekit", bigBody, map[string]string{
		"Authorization": "Bearer " + bigLKToken,
	})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized livekit webhook status=%d body=%s, want 413", status, string(respBody))
	}
	if got := roomStatus(); got != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("oversized livekit webhook changed room status to %v", got)
	}
}
