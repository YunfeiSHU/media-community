package moderation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
)

func TestHTTPFrameRiskDetector_SendsBase64FramesAndParsesRisks(t *testing.T) {
	tmpDir := t.TempDir()
	frameFile := filepath.Join(tmpDir, "frame_001.jpg")
	frameBytes := []byte("fake-jpeg-frame-bytes")
	if err := os.WriteFile(frameFile, frameBytes, 0o600); err != nil {
		t.Fatalf("write frame: %v", err)
	}

	var gotAuth string
	var gotReq CloudModerationRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(CloudModerationResponse{
			RiskLabels: []string{RiskLabelViolence},
			Blocked:    true,
			Reason:     "cloud vision matched violence",
		})
	}))
	defer srv.Close()

	auditor := NewRuleContentAuditor(
		NewTrieFilter(DefaultSensitiveWords()),
		CompositeFrameRiskDetector{
			Detectors: []FrameRiskDetector{
				RuleFrameRiskDetector{},
				NewHTTPFrameRiskDetector(srv.URL, "secret-token-123", srv.Client()),
			},
		},
	)

	res, err := auditor.AuditMedia(context.Background(), MediaAuditInput{
		VideoID:    "room_live_1",
		FramePaths: []string{frameFile},
	})
	if err != nil {
		t.Fatalf("AuditMedia failed: %v", err)
	}
	if gotAuth != "Bearer secret-token-123" {
		t.Fatalf("Authorization = %q, want Bearer secret-token-123", gotAuth)
	}
	if len(gotReq.FramesBase64) != 1 || gotReq.FramesBase64[0] != base64.StdEncoding.EncodeToString(frameBytes) {
		t.Fatalf("FramesBase64 = %+v, want encoded frame bytes", gotReq.FramesBase64)
	}
	if res.Status != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("Status = %v, want REJECTED", res.Status)
	}
	if len(res.RiskLabels) != 1 || res.RiskLabels[0] != RiskLabelViolence {
		t.Fatalf("RiskLabels = %v, want [%s]", res.RiskLabels, RiskLabelViolence)
	}
}
