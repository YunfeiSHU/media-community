package biz_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
	"google.golang.org/protobuf/proto"
)

type stubStorageSigner struct {
	mu           sync.Mutex
	presignCalls int
	err          error
}

func (s *stubStorageSigner) PresignUpload(_ context.Context, ownerUID, videoID, filename string, _ int64) (biz.UploadPresign, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.presignCalls++
	if s.err != nil {
		return biz.UploadPresign{}, s.err
	}
	rawKey := fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, filepath.Ext(filename))
	return biz.UploadPresign{
		UploadURL:     "http://minio.local/single/" + videoID,
		RawObjectKey:  rawKey,
		ExpiresAtUnix: time.Now().Add(15 * time.Minute).Unix(),
	}, nil
}

type fakeMultipartClient struct {
	mu sync.Mutex

	createCalls    int
	createRawKey   string
	createType     string
	createErr      error
	uploadID       string
	presignCalls   []fakePresignCall
	presignErr     error
	listCalls      int
	listRawKey     string
	listUploadID   string
	listErr        error
	authoritative  []*vodv1.UploadedPart
	completeCalls  int
	completeRawKey string
	completeID     string
	completeParts  []*vodv1.UploadedPart
	completeErr    error
	completeETag   string
	abortCalls     int
	abortRawKey    string
	abortUploadID  string
	abortErr       error
}

type fakePresignCall struct {
	rawKey     string
	uploadID   string
	partNumber int32
	ttl        time.Duration
}

func newFakeMultipartClient() *fakeMultipartClient {
	return &fakeMultipartClient{uploadID: "mp-upload-1", completeETag: `"final-etag"`}
}

func cloneParts(parts []*vodv1.UploadedPart) []*vodv1.UploadedPart {
	out := make([]*vodv1.UploadedPart, 0, len(parts))
	for _, p := range parts {
		if p == nil {
			continue
		}
		out = append(out, proto.Clone(p).(*vodv1.UploadedPart))
	}
	return out
}

func (c *fakeMultipartClient) CreateMultipartUpload(_ context.Context, rawObjectKey, contentType string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.createCalls++
	c.createRawKey = rawObjectKey
	c.createType = contentType
	if c.createErr != nil {
		return "", c.createErr
	}
	return c.uploadID, nil
}

func (c *fakeMultipartClient) PresignUploadPart(_ context.Context, rawObjectKey, uploadID string, partNumber int32, ttl time.Duration) (string, int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.presignCalls = append(c.presignCalls, fakePresignCall{
		rawKey: rawObjectKey, uploadID: uploadID, partNumber: partNumber, ttl: ttl,
	})
	if c.presignErr != nil {
		return "", 0, c.presignErr
	}
	return fmt.Sprintf("http://minio.local/upload/%s/%d?uploadId=%s", rawObjectKey, partNumber, uploadID),
		time.Now().Add(ttl).Unix(), nil
}

func (c *fakeMultipartClient) ListParts(_ context.Context, rawObjectKey, uploadID string) ([]*vodv1.UploadedPart, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listCalls++
	c.listRawKey = rawObjectKey
	c.listUploadID = uploadID
	if c.listErr != nil {
		return nil, c.listErr
	}
	return cloneParts(c.authoritative), nil
}

func (c *fakeMultipartClient) CompleteMultipartUpload(_ context.Context, rawObjectKey, uploadID string, parts []*vodv1.UploadedPart) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.completeCalls++
	c.completeRawKey = rawObjectKey
	c.completeID = uploadID
	c.completeParts = cloneParts(parts)
	if c.completeErr != nil {
		return "", c.completeErr
	}
	return c.completeETag, nil
}

func (c *fakeMultipartClient) AbortMultipartUpload(_ context.Context, rawObjectKey, uploadID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.abortCalls++
	c.abortRawKey = rawObjectKey
	c.abortUploadID = uploadID
	return c.abortErr
}

// autoMultipartSigner implements both StorageSigner and MultipartStorageClient
// so NewVodUsecase auto-detects multipart capability.
type autoMultipartSigner struct {
	*fakeMultipartClient
	presignCalls int
}

func (s *autoMultipartSigner) PresignUpload(_ context.Context, ownerUID, videoID, filename string, _ int64) (biz.UploadPresign, error) {
	s.presignCalls++
	return biz.UploadPresign{
		UploadURL:     "http://minio.local/single/" + videoID,
		RawObjectKey:  fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, filepath.Ext(filename)),
		ExpiresAtUnix: time.Now().Add(15 * time.Minute).Unix(),
	}, nil
}

func setupMultipartUsecase(client *fakeMultipartClient) (*biz.VodUsecase, *data.MemoryVodRepo, *data.LocalTemporalClient, *stubStorageSigner) {
	repo := data.NewMemoryVodRepo()
	signer := &stubStorageSigner{}
	wf := data.NewLocalTemporalClient()
	uc := biz.NewVodUsecase(repo, signer, wf).WithMultipartStorage(client)
	return uc, repo, wf, signer
}

func createMultipartSession(t *testing.T, uc *biz.VodUsecase, sizeBytes int64, sha string) *vodv1.CreateUploadSessionResponse {
	t.Helper()
	resp, err := uc.CreateUploadSession(context.Background(), &vodv1.CreateUploadSessionRequest{
		OwnerUid:  "owner-1",
		Title:     "4K raw video",
		Filename:  "raw.mp4",
		SizeBytes: sizeBytes,
		Sha256:    sha,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession failed: %v", err)
	}
	return resp
}

func TestPlanMultipartUpload_Boundaries(t *testing.T) {
	tests := []struct {
		name      string
		size      int64
		threshold int64
		preferred int64
		wantMode  string
		wantPart  int64
		wantParts int32
	}{
		{name: "zero size single", size: 0, wantMode: biz.UploadModeSingle},
		{name: "below threshold single", size: (16 << 20) - 1, wantMode: biz.UploadModeSingle},
		{name: "exact threshold multipart", size: 16 << 20, wantMode: biz.UploadModeMultipart, wantPart: 8 << 20, wantParts: 2},
		{name: "threshold plus one", size: (16 << 20) + 1, wantMode: biz.UploadModeMultipart, wantPart: 8 << 20, wantParts: 3},
		{name: "preferred part clamps to min 5MiB", size: 16 << 20, threshold: 16 << 20, preferred: 1 << 20, wantMode: biz.UploadModeMultipart, wantPart: 5 << 20, wantParts: 4},
		{name: "custom threshold", size: 2048, threshold: 1024, preferred: 512, wantMode: biz.UploadModeMultipart, wantPart: 5 << 20, wantParts: 1},
		{name: "100GiB auto enlarges part", size: 100 << 30, wantMode: biz.UploadModeMultipart, wantPart: 11 << 20, wantParts: 9310},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			plan := biz.PlanMultipartUpload(tc.size, tc.threshold, tc.preferred)
			if plan.Mode != tc.wantMode {
				t.Fatalf("mode = %q, want %q", plan.Mode, tc.wantMode)
			}
			if plan.PartSizeBytes != tc.wantPart {
				t.Fatalf("part size = %d, want %d", plan.PartSizeBytes, tc.wantPart)
			}
			if plan.TotalParts != tc.wantParts {
				t.Fatalf("total parts = %d, want %d", plan.TotalParts, tc.wantParts)
			}
			if plan.Mode == biz.UploadModeMultipart {
				if plan.TotalParts < 1 || plan.TotalParts > biz.MaxS3MultipartParts {
					t.Fatalf("total parts out of S3 range: %d", plan.TotalParts)
				}
				if plan.PartSizeBytes < biz.MinS3MultipartPartSizeBytes {
					t.Fatalf("part size below S3 minimum: %d", plan.PartSizeBytes)
				}
			}
		})
	}
}

func TestCreateUploadSession_SingleModeBackwardsCompatible(t *testing.T) {
	repo := data.NewMemoryVodRepo()
	client := newFakeMultipartClient()
	signer := &autoMultipartSigner{fakeMultipartClient: client}
	wf := data.NewLocalTemporalClient()
	uc := biz.NewVodUsecase(repo, signer, wf)

	resp, err := uc.CreateUploadSession(context.Background(), &vodv1.CreateUploadSessionRequest{
		OwnerUid:  "owner-1",
		Title:     "small clip",
		Filename:  "small.mp4",
		SizeBytes: 1024,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession failed: %v", err)
	}
	if resp.GetUploadMode() != biz.UploadModeSingle {
		t.Fatalf("upload_mode = %q, want single", resp.GetUploadMode())
	}
	if resp.GetUploadUrl() == "" || resp.GetRawObjectKey() == "" {
		t.Fatalf("single upload response missing fields: %+v", resp)
	}
	if resp.GetUploadId() != "" || resp.GetTotalParts() != 0 {
		t.Fatalf("single upload should not carry multipart fields: %+v", resp)
	}
	if client.createCalls != 0 || signer.presignCalls != 1 {
		t.Fatalf("expected 1 presign and 0 multipart create, got presign=%d create=%d", signer.presignCalls, client.createCalls)
	}
}

func TestCreateUploadSession_MultipartAutoDetectAndPersist(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	client := newFakeMultipartClient()
	signer := &autoMultipartSigner{fakeMultipartClient: client}
	wf := data.NewLocalTemporalClient()
	uc := biz.NewVodUsecase(repo, signer, wf)

	resp, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid:  "owner-1",
		Title:     "big video",
		Filename:  "big.mp4",
		SizeBytes: 20 << 20,
		Sha256:    "sha-big",
	})
	if err != nil {
		t.Fatalf("CreateUploadSession failed: %v", err)
	}
	if resp.GetInstantHit() || resp.GetUploadMode() != biz.UploadModeMultipart {
		t.Fatalf("unexpected multipart response: %+v", resp)
	}
	if resp.GetUploadId() != "mp-upload-1" || resp.GetPartSizeBytes() != 8<<20 || resp.GetTotalParts() != 3 {
		t.Fatalf("unexpected multipart plan fields: %+v", resp)
	}
	if resp.GetResumed() || resp.GetUploadUrl() != "" {
		t.Fatalf("new multipart session should not be resumed or have single URL: %+v", resp)
	}
	if client.createCalls != 1 || client.createRawKey != resp.GetRawObjectKey() || client.createType != "video/mp4" {
		t.Fatalf("unexpected create call: %+v rawKey=%q contentType=%q", client, client.createRawKey, client.createType)
	}
	expires := time.Unix(resp.GetExpiresAtUnix(), 0)
	if expires.Before(time.Now().Add(23 * time.Hour)) {
		t.Fatalf("multipart session should expire in ~24h, got %v", expires)
	}
	rec, err := repo.GetUploadSession(ctx, resp.GetVideoId())
	if err != nil {
		t.Fatalf("GetUploadSession failed: %v", err)
	}
	if rec.UploadID != "mp-upload-1" || rec.UploadMode != biz.UploadModeMultipart ||
		rec.PartSizeBytes != 8<<20 || rec.TotalParts != 3 || rec.SHA256 != "sha-big" ||
		rec.RawObjectKey != resp.GetRawObjectKey() || rec.SizeBytes != 20<<20 {
		t.Fatalf("unexpected persisted multipart session: %+v", rec)
	}
}

func TestCreateUploadSession_MultipartResumeAndFallback(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	client.authoritative = []*vodv1.UploadedPart{
		{PartNumber: 2, Etag: `"etag-2"`, SizeBytes: 8 << 20},
		{PartNumber: 1, Etag: `"etag-1"`, SizeBytes: 8 << 20},
	}
	uc, repo, _, _ := setupMultipartUsecase(client)
	now := time.Now()
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_existing", OwnerUid: "owner-1", Title: "existing",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if err := repo.SaveMultipartUploadSession(ctx, biz.MultipartSessionRecord{
		VideoID:       "vid_existing",
		OwnerUID:      "owner-1",
		RawObjectKey:  "raw/owner-1/vid_existing.mp4",
		SizeBytes:     20 << 20,
		UploadMode:    biz.UploadModeMultipart,
		UploadID:      "mp-old",
		PartSizeBytes: 8 << 20,
		TotalParts:    3,
		SHA256:        "sha-big",
		ExpiresAt:     now.Add(2 * time.Hour),
		CreatedAt:     now,
	}); err != nil {
		t.Fatalf("SaveMultipartUploadSession failed: %v", err)
	}

	resumed, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-1", Title: "re-select", Filename: "same.mp4",
		SizeBytes: 20 << 20, Sha256: "sha-big",
	})
	if err != nil {
		t.Fatalf("resume CreateUploadSession failed: %v", err)
	}
	if !resumed.GetResumed() || resumed.GetVideoId() != "vid_existing" ||
		resumed.GetUploadId() != "mp-old" || resumed.GetUploadMode() != biz.UploadModeMultipart ||
		resumed.GetRawObjectKey() != "raw/owner-1/vid_existing.mp4" ||
		resumed.GetPartSizeBytes() != 8<<20 || resumed.GetTotalParts() != 3 {
		t.Fatalf("unexpected resumed response: %+v", resumed)
	}
	if len(resumed.GetUploadedParts()) != 2 ||
		resumed.GetUploadedParts()[0].GetPartNumber() != 1 ||
		resumed.GetUploadedParts()[1].GetPartNumber() != 2 {
		t.Fatalf("unexpected uploaded parts: %+v", resumed.GetUploadedParts())
	}
	if client.createCalls != 0 || client.listCalls != 1 {
		t.Fatalf("resume should list existing upload without creating: create=%d list=%d", client.createCalls, client.listCalls)
	}

	// If MinIO no longer knows the persisted uploadId, fall back to a new session.
	client.listErr = errors.New("NoSuchUpload")
	if _, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-1", Title: "re-select", Filename: "same.mp4",
		SizeBytes: 20 << 20, Sha256: "sha-big",
	}); err != nil {
		t.Fatalf("fallback CreateUploadSession failed: %v", err)
	}
	// Reset the shared client state check: fallback must persist a new session.
	if client.createCalls != 1 {
		t.Fatalf("expected fallback to create a new multipart upload, createCalls=%d", client.createCalls)
	}

	// Expired sessions are not resumable and trigger a new upload.
	client.listErr = nil
	client.createCalls = 0
	repo2 := data.NewMemoryVodRepo()
	uc2 := biz.NewVodUsecase(repo2, &stubStorageSigner{}, data.NewLocalTemporalClient()).WithMultipartStorage(client)
	if err := repo2.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_expired", OwnerUid: "owner-1", Title: "expired",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if err := repo2.SaveMultipartUploadSession(ctx, biz.MultipartSessionRecord{
		VideoID: "vid_expired", OwnerUID: "owner-1",
		RawObjectKey: "raw/owner-1/vid_expired.mp4", SizeBytes: 20 << 20,
		UploadMode: biz.UploadModeMultipart, UploadID: "mp-expired",
		PartSizeBytes: 8 << 20, TotalParts: 3, SHA256: "sha-expired",
		ExpiresAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("SaveMultipartUploadSession expired failed: %v", err)
	}
	expiredResp, err := uc2.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-1", Title: "expired", Filename: "expired.mp4",
		SizeBytes: 20 << 20, Sha256: "sha-expired",
	})
	if err != nil {
		t.Fatalf("expired CreateUploadSession failed: %v", err)
	}
	if expiredResp.GetResumed() || expiredResp.GetVideoId() == "vid_expired" {
		t.Fatalf("expired session should not resume: %+v", expiredResp)
	}
}

func TestSignUploadParts_ValidationAndBatchSign(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	uc, _, _, _ := setupMultipartUsecase(client)
	session := createMultipartSession(t, uc, 20<<20, "sha-sign")

	resp, err := uc.SignUploadParts(ctx, &vodv1.SignUploadPartsRequest{
		VideoId:     session.GetVideoId(),
		OwnerUid:    "owner-1",
		UploadId:    session.GetUploadId(),
		PartNumbers: []int32{3, 1, 1, 2},
	})
	if err != nil {
		t.Fatalf("SignUploadParts failed: %v", err)
	}
	if len(resp.GetParts()) != 3 {
		t.Fatalf("expected 3 deduplicated signed parts, got %d", len(resp.GetParts()))
	}
	for i, part := range resp.GetParts() {
		want := int32(i + 1)
		if part.GetPartNumber() != want || part.GetUploadUrl() == "" || part.GetExpiresAtUnix() <= 0 {
			t.Fatalf("unexpected signed part %d: %+v", i, part)
		}
	}
	if len(client.presignCalls) != 3 {
		t.Fatalf("presign calls = %d, want 3", len(client.presignCalls))
	}
	for _, call := range client.presignCalls {
		if call.ttl != 15*time.Minute || call.uploadID != session.GetUploadId() ||
			call.rawKey != session.GetRawObjectKey() {
			t.Fatalf("unexpected presign call: %+v", call)
		}
	}

	invalidCases := []struct {
		name  string
		req   *vodv1.SignUploadPartsRequest
		check func(error) bool
	}{
		{
			name:  "missing video",
			req:   &vodv1.SignUploadPartsRequest{UploadId: session.GetUploadId(), PartNumbers: []int32{1}},
			check: commonv1.IsErrorReasonInvalidArgument,
		},
		{
			name:  "missing upload id",
			req:   &vodv1.SignUploadPartsRequest{VideoId: session.GetVideoId(), PartNumbers: []int32{1}},
			check: commonv1.IsErrorReasonInvalidArgument,
		},
		{
			name:  "empty parts",
			req:   &vodv1.SignUploadPartsRequest{VideoId: session.GetVideoId(), UploadId: session.GetUploadId()},
			check: commonv1.IsErrorReasonInvalidArgument,
		},
		{
			name:  "owner mismatch",
			req:   &vodv1.SignUploadPartsRequest{VideoId: session.GetVideoId(), OwnerUid: "other", UploadId: session.GetUploadId(), PartNumbers: []int32{1}},
			check: commonv1.IsErrorReasonForbidden,
		},
		{
			name:  "upload id mismatch",
			req:   &vodv1.SignUploadPartsRequest{VideoId: session.GetVideoId(), OwnerUid: "owner-1", UploadId: "wrong", PartNumbers: []int32{1}},
			check: commonv1.IsErrorReasonInvalidArgument,
		},
		{
			name:  "part out of range high",
			req:   &vodv1.SignUploadPartsRequest{VideoId: session.GetVideoId(), OwnerUid: "owner-1", UploadId: session.GetUploadId(), PartNumbers: []int32{4}},
			check: commonv1.IsErrorReasonInvalidArgument,
		},
		{
			name:  "part out of range low",
			req:   &vodv1.SignUploadPartsRequest{VideoId: session.GetVideoId(), OwnerUid: "owner-1", UploadId: session.GetUploadId(), PartNumbers: []int32{0}},
			check: commonv1.IsErrorReasonInvalidArgument,
		},
		{
			name:  "empty owner",
			req:   &vodv1.SignUploadPartsRequest{VideoId: session.GetVideoId(), UploadId: session.GetUploadId(), PartNumbers: []int32{1}},
			check: commonv1.IsErrorReasonInvalidArgument,
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := uc.SignUploadParts(ctx, tc.req); !tc.check(err) {
				t.Fatalf("expected validation error, got %v", err)
			}
		})
	}

	// More than 100 unique part numbers within range must be rejected.
	manyClient := newFakeMultipartClient()
	manyUC, manyRepo, _, _ := setupMultipartUsecase(manyClient)
	if err := manyRepo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_many", OwnerUid: "owner-1", Title: "many",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if err := manyRepo.SaveMultipartUploadSession(ctx, biz.MultipartSessionRecord{
		VideoID: "vid_many", OwnerUID: "owner-1", RawObjectKey: "raw/owner-1/vid_many.mp4",
		SizeBytes: 200 << 20, UploadMode: biz.UploadModeMultipart, UploadID: "mp-many",
		PartSizeBytes: 1 << 20, TotalParts: 200, SHA256: "sha-many",
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("SaveMultipartUploadSession failed: %v", err)
	}
	tooMany := make([]int32, 0, 101)
	for i := int32(1); i <= 101; i++ {
		tooMany = append(tooMany, i)
	}
	if _, err := manyUC.SignUploadParts(ctx, &vodv1.SignUploadPartsRequest{
		VideoId: "vid_many", OwnerUid: "owner-1", UploadId: "mp-many", PartNumbers: tooMany,
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for >100 parts, got %v", err)
	}

	// Completed sessions are rejected.
	if err := manyRepo.SaveMultipartUploadSession(ctx, biz.MultipartSessionRecord{
		VideoID: "vid_many", OwnerUID: "owner-1", RawObjectKey: "raw/owner-1/vid_many.mp4",
		SizeBytes: 200 << 20, UploadMode: biz.UploadModeMultipart, UploadID: "mp-many",
		PartSizeBytes: 1 << 20, TotalParts: 200, Completed: true,
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("SaveMultipartUploadSession completed failed: %v", err)
	}
	if _, err := manyUC.SignUploadParts(ctx, &vodv1.SignUploadPartsRequest{
		VideoId: "vid_many", OwnerUid: "owner-1", UploadId: "mp-many", PartNumbers: []int32{1},
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for completed session, got %v", err)
	}
}

func TestListUploadParts_Authoritative(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	uc, _, _, _ := setupMultipartUsecase(client)
	session := createMultipartSession(t, uc, 20<<20, "sha-list")
	client.authoritative = []*vodv1.UploadedPart{
		{PartNumber: 3, Etag: `"etag-3"`, SizeBytes: 4 << 20},
		{PartNumber: 1, Etag: `"etag-1"`, SizeBytes: 8 << 20},
	}
	resp, err := uc.ListUploadParts(ctx, &vodv1.ListUploadPartsRequest{
		VideoId: session.GetVideoId(), OwnerUid: "owner-1", UploadId: session.GetUploadId(),
	})
	if err != nil {
		t.Fatalf("ListUploadParts failed: %v", err)
	}
	if resp.GetPartSizeBytes() != 8<<20 || resp.GetTotalParts() != 3 || len(resp.GetParts()) != 2 {
		t.Fatalf("unexpected ListUploadParts response: %+v", resp)
	}
	if resp.GetParts()[0].GetPartNumber() != 1 || resp.GetParts()[1].GetPartNumber() != 3 {
		t.Fatalf("parts not sorted: %+v", resp.GetParts())
	}
	if _, err := uc.ListUploadParts(ctx, &vodv1.ListUploadPartsRequest{
		VideoId: session.GetVideoId(), OwnerUid: "other", UploadId: session.GetUploadId(),
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected Forbidden on owner mismatch, got %v", err)
	}
	if _, err := uc.ListUploadParts(ctx, &vodv1.ListUploadPartsRequest{
		VideoId: session.GetVideoId(), OwnerUid: "owner-1", UploadId: "wrong",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument on upload_id mismatch, got %v", err)
	}
	if _, err := uc.ListUploadParts(ctx, &vodv1.ListUploadPartsRequest{
		VideoId: session.GetVideoId(), UploadId: session.GetUploadId(),
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument on missing owner, got %v", err)
	}
}

func TestMultipartOwnership_FailClosedOnEmptyOwner(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	uc, repo, wf, _ := setupMultipartUsecase(client)
	session := createMultipartSession(t, uc, 20<<20, "sha-owner-failclosed")

	if _, err := uc.SignUploadParts(ctx, &vodv1.SignUploadPartsRequest{
		VideoId: session.GetVideoId(), UploadId: session.GetUploadId(), PartNumbers: []int32{1},
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("SignUploadParts empty owner must be InvalidArgument, got %v", err)
	}
	if _, err := uc.ListUploadParts(ctx, &vodv1.ListUploadPartsRequest{
		VideoId: session.GetVideoId(), UploadId: session.GetUploadId(),
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("ListUploadParts empty owner must be InvalidArgument, got %v", err)
	}
	if _, err := uc.AbortUpload(ctx, &vodv1.AbortUploadRequest{
		VideoId: session.GetVideoId(), UploadId: session.GetUploadId(),
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("AbortUpload empty owner must be InvalidArgument, got %v", err)
	}
	if len(client.presignCalls) != 0 || client.abortCalls != 0 || len(wf.Submitted) != 0 {
		t.Fatalf("fail-closed ownership must not touch storage or workflows")
	}
	if _, err := repo.GetUploadSession(ctx, session.GetVideoId()); err != nil {
		t.Fatalf("session should remain intact: %v", err)
	}
	video, err := repo.GetVideo(ctx, session.GetVideoId())
	if err != nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		t.Fatalf("video should remain UPLOADING: %v err=%v", video.GetStatus(), err)
	}
}

func TestCompleteUpload_MultipartSortsAndNormalizesETags(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	uc, repo, wf, _ := setupMultipartUsecase(client)
	session := createMultipartSession(t, uc, 20<<20, "sha-complete")
	resp, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:      session.GetVideoId(),
		RawObjectKey: session.GetRawObjectKey(),
		UploadId:     session.GetUploadId(),
		OwnerUid:     "owner-1",
		Parts: []*vodv1.UploadedPart{
			{PartNumber: 3, Etag: "etag-3", SizeBytes: 4 << 20},
			{PartNumber: 1, Etag: `"etag-1"`, SizeBytes: 8 << 20},
			{PartNumber: 2, Etag: " etag-2 ", SizeBytes: 8 << 20},
		},
	})
	if err != nil {
		t.Fatalf("CompleteUpload failed: %v", err)
	}
	if resp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING || len(wf.Submitted) != 1 {
		t.Fatalf("expected TRANSCODING and 1 workflow, got %+v submitted=%d", resp, len(wf.Submitted))
	}
	if client.completeCalls != 1 || client.listCalls != 0 {
		t.Fatalf("expected 1 complete and 0 list calls, got complete=%d list=%d", client.completeCalls, client.listCalls)
	}
	if client.completeID != session.GetUploadId() || client.completeRawKey != session.GetRawObjectKey() {
		t.Fatalf("unexpected complete target: id=%q key=%q", client.completeID, client.completeRawKey)
	}
	if len(client.completeParts) != 3 {
		t.Fatalf("expected 3 completed parts, got %d", len(client.completeParts))
	}
	for i, part := range client.completeParts {
		wantNumber := int32(i + 1)
		wantETag := fmt.Sprintf(`"etag-%d"`, i+1)
		if part.GetPartNumber() != wantNumber || part.GetEtag() != wantETag {
			t.Fatalf("part %d = (%d,%q), want (%d,%q)", i, part.GetPartNumber(), part.GetEtag(), wantNumber, wantETag)
		}
	}
	video, err := repo.GetVideo(ctx, session.GetVideoId())
	if err != nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING {
		t.Fatalf("video status = %v err=%v", video.GetStatus(), err)
	}
}

func TestCompleteUpload_MultipartCORSListPartsFallback(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	uc, _, wf, _ := setupMultipartUsecase(client)
	session := createMultipartSession(t, uc, 20<<20, "sha-cors")
	client.authoritative = []*vodv1.UploadedPart{
		{PartNumber: 1, Etag: `"server-1"`, SizeBytes: 8 << 20},
		{PartNumber: 2, Etag: `"server-2"`, SizeBytes: 8 << 20},
		{PartNumber: 3, Etag: `"server-3"`, SizeBytes: 4 << 20},
	}

	// Browser CORS hides ETag headers and only part numbers are reported.
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:  session.GetVideoId(),
		UploadId: session.GetUploadId(),
		OwnerUid: "owner-1",
		Parts: []*vodv1.UploadedPart{
			{PartNumber: 1},
			{PartNumber: 2},
			{PartNumber: 3},
		},
	}); err != nil {
		t.Fatalf("CompleteUpload with CORS fallback failed: %v", err)
	}
	if client.listCalls != 1 || client.completeCalls != 1 {
		t.Fatalf("expected 1 list and 1 complete call, got list=%d complete=%d", client.listCalls, client.completeCalls)
	}
	if len(client.completeParts) != 3 || client.completeParts[0].GetEtag() != `"server-1"` ||
		client.completeParts[2].GetEtag() != `"server-3"` {
		t.Fatalf("authoritative ETags not used: %+v", client.completeParts)
	}
	if len(wf.Submitted) != 1 {
		t.Fatalf("expected workflow submitted once, got %d", len(wf.Submitted))
	}
}

func TestCompleteUpload_MultipartEmptyPartsAndCoverageValidation(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	uc, _, wf, _ := setupMultipartUsecase(client)
	session := createMultipartSession(t, uc, 20<<20, "sha-missing")
	client.authoritative = []*vodv1.UploadedPart{
		{PartNumber: 1, Etag: `"e1"`, SizeBytes: 8 << 20},
		{PartNumber: 2, Etag: `"e2"`, SizeBytes: 8 << 20},
	}
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:  session.GetVideoId(),
		UploadId: session.GetUploadId(),
		OwnerUid: "owner-1",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for missing part, got %v", err)
	}
	if client.completeCalls != 0 || len(wf.Submitted) != 0 {
		t.Fatalf("missing part must not complete or submit workflow: complete=%d wf=%d", client.completeCalls, len(wf.Submitted))
	}

	// Missing ETag from both client and MinIO is rejected.
	client.authoritative = []*vodv1.UploadedPart{
		{PartNumber: 1, Etag: "", SizeBytes: 8 << 20},
		{PartNumber: 2, Etag: `"e2"`, SizeBytes: 8 << 20},
		{PartNumber: 3, Etag: `"e3"`, SizeBytes: 4 << 20},
	}
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:  session.GetVideoId(),
		UploadId: session.GetUploadId(),
		OwnerUid: "owner-1",
		Parts:    []*vodv1.UploadedPart{{PartNumber: 1}},
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for missing etag, got %v", err)
	}

	// upload_id mismatch must be rejected.
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:  session.GetVideoId(),
		UploadId: "wrong-upload",
		OwnerUid: "owner-1",
		Parts: []*vodv1.UploadedPart{
			{PartNumber: 1, Etag: `"e1"`}, {PartNumber: 2, Etag: `"e2"`}, {PartNumber: 3, Etag: `"e3"`},
		},
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for upload_id mismatch, got %v", err)
	}
}

func TestAbortUpload_CleansUpAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	client := newFakeMultipartClient()
	uc, repo, _, _ := setupMultipartUsecase(client)
	session := createMultipartSession(t, uc, 20<<20, "sha-abort")

	resp, err := uc.AbortUpload(ctx, &vodv1.AbortUploadRequest{
		VideoId: session.GetVideoId(), OwnerUid: "owner-1", UploadId: session.GetUploadId(),
	})
	if err != nil {
		t.Fatalf("AbortUpload failed: %v", err)
	}
	if !resp.GetAborted() {
		t.Fatalf("expected aborted=true, got %+v", resp)
	}
	if client.abortCalls != 1 || client.abortRawKey != session.GetRawObjectKey() ||
		client.abortUploadID != session.GetUploadId() {
		t.Fatalf("unexpected abort client call: %+v", client)
	}
	if _, err := repo.GetUploadSession(ctx, session.GetVideoId()); !commonv1.IsErrorReasonVideoNotFound(err) {
		t.Fatalf("expected session removed, got %v", err)
	}
	video, err := repo.GetVideo(ctx, session.GetVideoId())
	if err != nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_FAILED {
		t.Fatalf("expected FAILED video after abort, got %v err=%v", video.GetStatus(), err)
	}

	// Repeated abort of the same already-cleaned video is idempotent.
	if resp, err := uc.AbortUpload(ctx, &vodv1.AbortUploadRequest{
		VideoId: session.GetVideoId(), OwnerUid: "owner-1", UploadId: session.GetUploadId(),
	}); err != nil || !resp.GetAborted() {
		t.Fatalf("idempotent abort = (%+v, %v)", resp, err)
	}
	if client.abortCalls != 1 {
		t.Fatalf("idempotent abort should not repeat storage call, calls=%d", client.abortCalls)
	}

	if _, err := uc.AbortUpload(ctx, &vodv1.AbortUploadRequest{
		VideoId: session.GetVideoId(), OwnerUid: "other", UploadId: session.GetUploadId(),
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected Forbidden for owner mismatch, got %v", err)
	}
	if _, err := uc.AbortUpload(ctx, &vodv1.AbortUploadRequest{
		VideoId: "vid_unknown", OwnerUid: "owner-1", UploadId: "any",
	}); !commonv1.IsErrorReasonVideoNotFound(err) {
		t.Fatalf("expected VideoNotFound for unknown video, got %v", err)
	}
}

func TestMultipartConfigOverride(t *testing.T) {
	client := newFakeMultipartClient()
	uc, _, _, _ := setupMultipartUsecase(client)
	uc.WithMultipartConfig(1024, 5<<20)
	session := createMultipartSession(t, uc, 2048, "sha-config")
	if session.GetUploadMode() != biz.UploadModeMultipart || session.GetTotalParts() != 1 ||
		session.GetPartSizeBytes() != 5<<20 {
		t.Fatalf("unexpected overridden multipart plan: %+v", session)
	}
}

func TestCompleteUpload_SinglePathUnchanged(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	signer := &stubStorageSigner{}
	wf := data.NewLocalTemporalClient()
	uc := biz.NewVodUsecase(repo, signer, wf).WithMultipartStorage(newFakeMultipartClient())
	up, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-1", Title: "single", Filename: "single.mp4", SizeBytes: 1024,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession failed: %v", err)
	}
	if up.GetUploadMode() != biz.UploadModeSingle {
		t.Fatalf("upload mode = %q", up.GetUploadMode())
	}
	comp, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: up.GetVideoId(), RawObjectKey: up.GetRawObjectKey(), OwnerUid: "owner-1",
	})
	if err != nil {
		t.Fatalf("CompleteUpload single failed: %v", err)
	}
	if comp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING || len(wf.Submitted) != 1 {
		t.Fatalf("unexpected single complete response: %+v submitted=%d", comp, len(wf.Submitted))
	}
}
