package server_test

import (
	"context"
	"encoding/base64"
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
