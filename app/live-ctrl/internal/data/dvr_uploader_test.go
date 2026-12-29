package data

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"google.golang.org/grpc"
)

type stubVodClient struct {
	vodv1.VodServiceClient
	createReq   *vodv1.CreateUploadSessionRequest
	createResp  *vodv1.CreateUploadSessionResponse
	completeReq *vodv1.CompleteUploadRequest
	signResp    *vodv1.SignUploadPartsResponse
}

func (s *stubVodClient) CreateUploadSession(_ context.Context, in *vodv1.CreateUploadSessionRequest, _ ...grpc.CallOption) (*vodv1.CreateUploadSessionResponse, error) {
	s.createReq = in
	return s.createResp, nil
}

func (s *stubVodClient) SignUploadParts(_ context.Context, _ *vodv1.SignUploadPartsRequest, _ ...grpc.CallOption) (*vodv1.SignUploadPartsResponse, error) {
	return s.signResp, nil
}

func (s *stubVodClient) CompleteUpload(_ context.Context, in *vodv1.CompleteUploadRequest, _ ...grpc.CallOption) (*vodv1.CompleteUploadResponse, error) {
	s.completeReq = in
	return &vodv1.CompleteUploadResponse{WorkflowId: "wf_dvr_1", Status: vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING}, nil
}

func TestVodRPCTrigger_UploadsRealDVRFileAndCompletesUpload(t *testing.T) {
	dvrRoot := t.TempDir()
	relPath := filepath.Join("dvr", "live", "room_01", "1700000000.mp4")
	fullPath := filepath.Join(dvrRoot, relPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	payload := []byte("real-mp4-dvr-recording-payload-bytes")
	if err := os.WriteFile(fullPath, payload, 0o600); err != nil {
		t.Fatalf("write dvr file: %v", err)
	}
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])

	var uploaded []byte
	var putContentType string
	minioStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		putContentType = r.Header.Get("Content-Type")
		uploaded, _ = io.ReadAll(r.Body)
		w.Header().Set("ETag", `"etag-single-1"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer minioStub.Close()

	vodClient := &stubVodClient{
		createResp: &vodv1.CreateUploadSessionResponse{
			VideoId:      "vid_dvr_real_1",
			UploadUrl:    minioStub.URL + "/raw-upload/vid_dvr_real_1/source.mp4",
			RawObjectKey: "raw/vid_dvr_real_1/1700000000.mp4",
			UploadMode:   "single",
		},
	}

	trigger := &VodRPCTrigger{
		Client:   vodClient,
		DVRRoot:  dvrRoot,
		Uploader: NewPresignedHTTPDVRUploader(minioStub.Client()),
	}

	videoID, err := trigger.CreateVodFromDVR(
		context.Background(),
		"anchor-1",
		"夜谈直播 - 回放",
		"./objs/nginx/html/dvr/live/room_01/1700000000.mp4",
	)
	if err != nil {
		t.Fatalf("CreateVodFromDVR failed: %v", err)
	}
	if videoID != "vid_dvr_real_1" {
		t.Fatalf("videoID = %q, want vid_dvr_real_1", videoID)
	}
	if vodClient.createReq == nil {
		t.Fatalf("expected CreateUploadSession call")
	}
	if vodClient.createReq.GetSizeBytes() != int64(len(payload)) || vodClient.createReq.GetSha256() != wantHash {
		t.Fatalf("unexpected upload session fingerprint: size=%d hash=%s", vodClient.createReq.GetSizeBytes(), vodClient.createReq.GetSha256())
	}
	if string(uploaded) != string(payload) || putContentType != "video/mp4" {
		t.Fatalf("uploaded bytes mismatch: got %q ct=%q", string(uploaded), putContentType)
	}
	if vodClient.completeReq == nil || vodClient.completeReq.GetRawObjectKey() != "raw/vid_dvr_real_1/1700000000.mp4" {
		t.Fatalf("CompleteUpload received unexpected raw_object_key: %+v", vodClient.completeReq)
	}
}

func TestVodRPCTrigger_RejectsMissingOrEmptyOrTraversalDVRFile(t *testing.T) {
	dvrRoot := t.TempDir()
	emptyPath := filepath.Join(dvrRoot, "empty.mp4")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatalf("write empty file: %v", err)
	}
	trigger := &VodRPCTrigger{
		Client:  &stubVodClient{createResp: &vodv1.CreateUploadSessionResponse{VideoId: "v1"}},
		DVRRoot: dvrRoot,
	}
	if _, err := trigger.CreateVodFromDVR(context.Background(), "u1", "t", "./objs/nginx/html/empty.mp4"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected empty file error, got %v", err)
	}
	if _, err := trigger.CreateVodFromDVR(context.Background(), "u1", "t", "./objs/nginx/html/../../etc/passwd"); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected traversal error, got %v", err)
	}
	if _, err := trigger.CreateVodFromDVR(context.Background(), "u1", "t", "./objs/nginx/html/does-not-exist.mp4"); err == nil {
		t.Fatalf("expected missing file error")
	}
}
