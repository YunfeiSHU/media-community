package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/biz"
	"github.com/media-project/media-project/app/drm-license/internal/data"
	"github.com/media-project/media-project/app/drm-license/internal/server"
	"github.com/media-project/media-project/app/drm-license/internal/service"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestDrmServers_HTTPAcquireLicenseAndReplay(t *testing.T) {
	store := data.NewMemoryPlayTokenStore()
	kms := data.NewLocalKMSClientWithProxy("", nil)
	uc := biz.NewDrmUsecase(store, kms)
	svc := service.NewDrmService(uc)
	srvs := server.NewServers(server.ServerConfig{GRPCAddr: ":0", HTTPAddr: ":0"}, svc)
	if srvs.GRPC == nil || srvs.HTTP == nil {
		t.Fatalf("expected both gRPC and HTTP servers")
	}
	if _, ok := srvs.GRPC.GetServiceInfo()["drm.v1.DrmService"]; !ok {
		t.Fatalf("drm.v1.DrmService not registered on gRPC server")
	}

	ctx := context.Background()
	issued, err := svc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId: "vid_http_1",
		UserUid: "u-http-1",
		IsVip:   false,
	})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	payload := fmt.Sprintf(
		`{"scheme":"DRM_SCHEME_WIDEVINE","video_id":"vid_http_1","play_token":%q,"challenge":%q}`,
		issued.GetPlayToken(),
		base64.StdEncoding.EncodeToString([]byte("http-challenge")),
	)

	req := httptest.NewRequest(http.MethodPost, "/drm/v1/license", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", rec.Code, rec.Body.String())
	}
	var parsed drmv1.AcquireLicenseResponse
	if err := protojson.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal license response failed: %v body=%s", err, rec.Body.String())
	}
	if len(parsed.GetLicense()) == 0 || parsed.GetKeyId() == "" {
		t.Fatalf("expected non-empty license and key_id, got %+v", &parsed)
	}
	keyID, _, err := kms.GetContentKey(ctx, "vid_http_1")
	if err != nil {
		t.Fatalf("GetContentKey failed: %v", err)
	}
	if parsed.GetKeyId() != keyID {
		t.Fatalf("key_id = %q, want %q", parsed.GetKeyId(), keyID)
	}

	// Replaying the same one-time PlayToken over HTTP must return 403 DRM_FORBIDDEN.
	replayReq := httptest.NewRequest(http.MethodPost, "/drm/v1/license", strings.NewReader(payload))
	replayReq.Header.Set("Content-Type", "application/json")
	replayRec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for replayed token, got %d body=%s", replayRec.Code, replayRec.Body.String())
	}
	if !strings.Contains(replayRec.Body.String(), "ERROR_REASON_DRM_FORBIDDEN") {
		t.Fatalf("expected ERROR_REASON_DRM_FORBIDDEN in body, got %s", replayRec.Body.String())
	}
	if strings.Contains(replayRec.Body.String(), issued.GetPlayToken()) {
		t.Fatalf("error response must not echo the play token")
	}
}

func TestDrmServers_ClearKeyEndpointHTTPFlow(t *testing.T) {
	store := data.NewMemoryPlayTokenStore()
	kms := data.NewLocalKMSClientWithProxy("", nil)
	uc := biz.NewDrmUsecase(store, kms).WithClearKeyEnabled(true)
	svc := service.NewDrmService(uc)
	srvs := server.NewServers(server.ServerConfig{GRPCAddr: ":0", HTTPAddr: ":0"}, svc)
	ctx := context.Background()
	const videoID = "vid_http_clearkey"

	issue := func(vid string) string {
		t.Helper()
		issued, err := svc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
			VideoId: vid,
			UserUid: "u-http-clear",
		})
		if err != nil {
			t.Fatalf("IssuePlayToken failed: %v", err)
		}
		return issued.GetPlayToken()
	}

	keyIDSum := sha256.Sum256([]byte("drm-key-id:" + videoID))
	contentKeySum := sha256.Sum256([]byte("drm-content-key:" + videoID))
	expectedKid := base64.RawURLEncoding.EncodeToString(keyIDSum[:16])
	expectedKey := base64.RawURLEncoding.EncodeToString(contentKeySum[:16])

	token := issue(videoID)
	body := fmt.Sprintf(`{"kids":[%q],"type":"temporary"}`, expectedKid)
	req := httptest.NewRequest(http.MethodPost, "/drm/v1/clearkey?video_id="+videoID+"&play_token="+token, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected application/json Content-Type, got %q", ct)
	}
	var parsed struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			K   string `json:"k"`
		} `json:"keys"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal ClearKey response failed: %v body=%s", err, rec.Body.String())
	}
	if parsed.Type != "temporary" || len(parsed.Keys) != 1 {
		t.Fatalf("unexpected ClearKey response: %s", rec.Body.String())
	}
	if parsed.Keys[0].Kty != "oct" || parsed.Keys[0].Kid != expectedKid || parsed.Keys[0].K != expectedKey {
		t.Fatalf("JWK mismatch: %+v", parsed.Keys[0])
	}
	decodedKid, err := base64.RawURLEncoding.DecodeString(parsed.Keys[0].Kid)
	if err != nil || len(decodedKid) != 16 || hex.EncodeToString(decodedKid) != hex.EncodeToString(keyIDSum[:16]) {
		t.Fatalf("JWK kid decode mismatch: %x err=%v", decodedKid, err)
	}
	decodedKey, err := base64.RawURLEncoding.DecodeString(parsed.Keys[0].K)
	if err != nil || len(decodedKey) != 16 || hex.EncodeToString(decodedKey) != hex.EncodeToString(contentKeySum[:16]) {
		t.Fatalf("JWK k decode mismatch: %x err=%v", decodedKey, err)
	}

	// Replaying the same one-time token must return 403.
	replayReq := httptest.NewRequest(http.MethodPost, "/drm/v1/clearkey?video_id="+videoID+"&play_token="+token, strings.NewReader(body))
	replayReq.Header.Set("Content-Type", "application/json")
	replayRec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for replayed token, got %d body=%s", replayRec.Code, replayRec.Body.String())
	}

	// A token bound to videoID must be rejected when used for another video.
	crossToken := issue(videoID)
	crossReq := httptest.NewRequest(http.MethodPost, "/drm/v1/clearkey?video_id=vid_other&play_token="+crossToken, strings.NewReader(`{"kids":["any"]}`))
	crossReq.Header.Set("Content-Type", "application/json")
	crossRec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-video token, got %d body=%s", crossRec.Code, crossRec.Body.String())
	}

	// Header-based credentials and an empty optional body are accepted.
	headerToken := issue(videoID)
	headerReq := httptest.NewRequest(http.MethodPost, "/drm/v1/clearkey", nil)
	headerReq.Header.Set("X-Video-ID", videoID)
	headerReq.Header.Set("X-Play-Token", headerToken)
	headerRec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(headerRec, headerReq)
	if headerRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for header credentials, got %d body=%s", headerRec.Code, headerRec.Body.String())
	}

	// Missing credentials return 400 Bad Request.
	missingReq := httptest.NewRequest(http.MethodPost, "/drm/v1/clearkey", nil)
	missingRec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing credentials, got %d body=%s", missingRec.Code, missingRec.Body.String())
	}

	// CORS preflight OPTIONS is supported on the same route.
	optionsReq := httptest.NewRequest(http.MethodOptions, "/drm/v1/clearkey", nil)
	optionsReq.Header.Set("Origin", "http://127.0.0.1:5173")
	optionsReq.Header.Set("Access-Control-Request-Method", "POST")
	optionsRec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(optionsRec, optionsReq)
	if optionsRec.Code != http.StatusNoContent && optionsRec.Code != http.StatusOK {
		t.Fatalf("expected 204/200 for CORS preflight, got %d", optionsRec.Code)
	}
	if optionsRec.Header().Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(optionsRec.Header().Get("Access-Control-Allow-Methods"), "POST") {
		t.Fatalf("missing CORS preflight headers: %v", optionsRec.Header())
	}

	// Disabled switch returns 403 DRM_FORBIDDEN.
	uc.WithClearKeyEnabled(false)
	disabledToken := issue(videoID)
	disabledReq := httptest.NewRequest(http.MethodPost, "/drm/v1/clearkey?video_id="+videoID+"&play_token="+disabledToken, nil)
	disabledRec := httptest.NewRecorder()
	srvs.HTTP.ServeHTTP(disabledRec, disabledReq)
	if disabledRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when ClearKey disabled, got %d body=%s", disabledRec.Code, disabledRec.Body.String())
	}
}

func TestDrmServers_HealthAndLivenessProbes(t *testing.T) {
	store := data.NewMemoryPlayTokenStore()
	kms := data.NewLocalKMSClientWithProxy("", nil)
	svc := service.NewDrmService(biz.NewDrmUsecase(store, kms))
	srvs := server.NewServers(server.ServerConfig{GRPCAddr: ":0", HTTPAddr: ":0"}, svc)
	for _, path := range []string{"/healthz", "/livez"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srvs.HTTP.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "ok" {
			t.Fatalf("GET %s = %d %q, want 200 ok", path, rec.Code, rec.Body.String())
		}
	}
}
