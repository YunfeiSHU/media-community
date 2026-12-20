package biz_test

import (
	"context"
	"strings"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
)

func TestVodUsecase_FullUploadTranscodeAndModerationFlow(t *testing.T) {
	t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", "true")
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	signer := data.NewMinioStorageSigner()
	wf := data.NewLocalTemporalClient()
	uc := biz.NewVodUsecase(repo, signer, wf)

	// 1. Create upload session
	upResp, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid:  "u-1001",
		Title:     "Go Kratos Architecture Talk",
		Filename:  "talk.mp4",
		SizeBytes: 102400,
		Sha256:    "abc123sha",
		EnableDrm: false,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession failed: %v", err)
	}
	if upResp.GetInstantHit() || upResp.GetUploadUrl() == "" || upResp.GetRawObjectKey() == "" {
		t.Fatalf("unexpected upload response: %+v", upResp)
	}

	// 2. Complete upload -> triggers Temporal DAG
	compResp, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:      upResp.GetVideoId(),
		RawObjectKey: upResp.GetRawObjectKey(),
		OwnerUid:     "u-1001",
	})
	if err != nil {
		t.Fatalf("CompleteUpload failed: %v", err)
	}
	if compResp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING || len(wf.Submitted) != 1 {
		t.Fatalf("expected TRANSCODING and 1 workflow submitted, got %+v", compResp)
	}

	// 3. Callback from transcode-worker
	nextStatus, err := uc.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:          upResp.GetVideoId(),
		Success:          true,
		DurationMs:       60000,
		CoverPath:        "vod/cover.jpg",
		SpritePath:       "vod/sprite.jpg",
		DashManifestPath: "vod/manifest.mpd",
		HlsManifestPath:  "vod/master.m3u8",
		Profiles: []*commonv1.MediaProfile{
			{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
		},
	})
	if err != nil || nextStatus != vodv1.VideoStatus_VIDEO_STATUS_AUDITING {
		t.Fatalf("expected AUDITING status, got %v err=%v", nextStatus, err)
	}

	// 4. Moderation APPROVED -> READY + instant-hit deduplication works
	readyStatus, err := uc.ApplyModerationResult(ctx, &vodv1.ApplyModerationResultRequest{
		VideoId:     upResp.GetVideoId(),
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
	})
	if err != nil || readyStatus != vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("expected READY status, got %v err=%v", readyStatus, err)
	}

	repo.RegisterReadySHA256("abc123sha", upResp.GetVideoId())
	hitResp, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid:  "u-2002",
		Title:     "Re-upload same file",
		Filename:  "copy.mp4",
		SizeBytes: 102400,
		Sha256:    "abc123sha",
	})
	if err != nil || !hitResp.GetInstantHit() || hitResp.GetVideoId() != upResp.GetVideoId() {
		t.Fatalf("expected SHA256 instant hit, got %+v err=%v", hitResp, err)
	}

	// 5. Validation error on empty input
	if _, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument error, got %v", err)
	}
}

type recordingWorkflowClient struct {
	started []struct {
		videoID string
		rawKey  string
	}
}

func (r *recordingWorkflowClient) StartVodTranscodeDAG(_ context.Context, videoID, rawObjectKey string, _ bool) (string, error) {
	r.started = append(r.started, struct {
		videoID string
		rawKey  string
	}{videoID: videoID, rawKey: rawObjectKey})
	return "wf-vod-" + videoID, nil
}

func markVideoReadyForTest(t *testing.T, uc *biz.VodUsecase, videoID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := uc.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:         videoID,
		Success:         true,
		HlsManifestPath: "vod-media/" + videoID + "/master.m3u8",
	}); err != nil {
		t.Fatalf("UpdateTranscodeResult failed: %v", err)
	}
	if _, err := uc.ApplyModerationResult(ctx, &vodv1.ApplyModerationResultRequest{
		VideoId:     videoID,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
	}); err != nil {
		t.Fatalf("ApplyModerationResult failed: %v", err)
	}
}

func TestCompleteUpload_OwnershipRawKeyAndStateGuards(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	wf := &recordingWorkflowClient{}
	uc := biz.NewVodUsecase(repo, &stubStorageSigner{}, wf)

	up, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-a", Title: "auth", Filename: "auth.mp4", SizeBytes: 1024,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession failed: %v", err)
	}
	videoID := up.GetVideoId()

	// Empty owner_uid is rejected before touching the video.
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: videoID, RawObjectKey: up.GetRawObjectKey(),
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for empty owner_uid, got %v", err)
	}
	// Cross-user completion is forbidden and leaves the video UPLOADING.
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: videoID, RawObjectKey: up.GetRawObjectKey(), OwnerUid: "owner-b",
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected Forbidden for cross-user complete, got %v", err)
	}
	if video, err := repo.GetVideo(ctx, videoID); err != nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		t.Fatalf("cross-user complete must not change status: %v err=%v", video.GetStatus(), err)
	}
	if len(wf.started) != 0 {
		t.Fatalf("rejected completions must not start workflows: %d", len(wf.started))
	}

	// The owner completes with a forged raw key; the persisted session raw key wins.
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:      videoID,
		RawObjectKey: "raw/owner-b/stolen.mp4",
		OwnerUid:     "owner-a",
	}); err != nil {
		t.Fatalf("owner CompleteUpload failed: %v", err)
	}
	if len(wf.started) != 1 || wf.started[0].rawKey != up.GetRawObjectKey() {
		t.Fatalf("workflow must use session raw key %q, got %+v", up.GetRawObjectKey(), wf.started)
	}

	// Re-completing a READY video is rejected and keeps READY.
	markVideoReadyForTest(t, uc, videoID)
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: videoID, RawObjectKey: up.GetRawObjectKey(), OwnerUid: "owner-a",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for READY re-complete, got %v", err)
	}
	if video, err := repo.GetVideo(ctx, videoID); err != nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("READY video status changed after rejected complete: %v err=%v", video.GetStatus(), err)
	}
	if len(wf.started) != 1 {
		t.Fatalf("READY re-complete must not start a workflow: %d", len(wf.started))
	}

	// BLOCKED videos also reject completion.
	if _, err := uc.ApplyModerationResult(ctx, &vodv1.ApplyModerationResultRequest{
		VideoId:     videoID,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED,
	}); err != nil {
		t.Fatalf("ApplyModerationResult REJECTED failed: %v", err)
	}
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: videoID, RawObjectKey: up.GetRawObjectKey(), OwnerUid: "owner-a",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for BLOCKED complete, got %v", err)
	}

	// Without a session record, the fallback client raw key must be under raw/<owner>/.
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_no_session", OwnerUid: "owner-a", Title: "no session",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: "vid_no_session", RawObjectKey: "raw/owner-b/stolen.mp4", OwnerUid: "owner-a",
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for foreign raw key, got %v", err)
	}
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: "vid_no_session", RawObjectKey: "raw/owner-a/ok.mp4", OwnerUid: "owner-a",
	}); err != nil {
		t.Fatalf("fallback owner raw key complete failed: %v", err)
	}
}

func TestCreateUploadSession_FingerprintTypeAndSizeIsolation(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	uc := biz.NewVodUsecase(repo, &stubStorageSigner{}, data.NewLocalTemporalClient())

	fullHash := strings.Repeat("a", 64)
	sampled := biz.SampledFingerprintPrefix + fullHash

	first, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-a", Title: "first", Filename: "first.mp4", SizeBytes: 1000, Sha256: sampled,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession first failed: %v", err)
	}
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: first.GetVideoId(), RawObjectKey: first.GetRawObjectKey(), OwnerUid: "owner-a",
	}); err != nil {
		t.Fatalf("CompleteUpload first failed: %v", err)
	}
	markVideoReadyForTest(t, uc, first.GetVideoId())

	// Same fingerprint, different size -> no instant hit.
	differentSize, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-b", Title: "other size", Filename: "other.mp4", SizeBytes: 2000, Sha256: sampled,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession different size failed: %v", err)
	}
	if differentSize.GetInstantHit() || differentSize.GetVideoId() == first.GetVideoId() {
		t.Fatalf("same fingerprint with different size must not instant hit: %+v", differentSize)
	}

	// Sampled prefix and full SHA256 must not be mixed even at the same size.
	fullRequest, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-b", Title: "full", Filename: "full.mp4", SizeBytes: 1000, Sha256: fullHash,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession full hash failed: %v", err)
	}
	if fullRequest.GetInstantHit() {
		t.Fatalf("full SHA256 must not match stored sampled fingerprint: %+v", fullRequest)
	}

	// Same fingerprint and same size -> instant hit.
	hit, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-b", Title: "hit", Filename: "hit.mp4", SizeBytes: 1000, Sha256: sampled,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession hit failed: %v", err)
	}
	if !hit.GetInstantHit() || hit.GetVideoId() != first.GetVideoId() {
		t.Fatalf("expected instant hit for matching fingerprint and size, got %+v", hit)
	}

	// Reverse direction: full hash stored, sampled request must not hit.
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_ready_full", OwnerUid: "owner-a", Title: "ready full",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_READY,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
	}); err != nil {
		t.Fatalf("CreateVideo ready full failed: %v", err)
	}
	if err := repo.SetVideoFingerprint(ctx, "vid_ready_full", "full-only-hash", 3000); err != nil {
		t.Fatalf("SetVideoFingerprint failed: %v", err)
	}
	reverse, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-b", Title: "reverse", Filename: "reverse.mp4", SizeBytes: 3000,
		Sha256: biz.SampledFingerprintPrefix + "full-only-hash",
	})
	if err != nil {
		t.Fatalf("CreateUploadSession reverse failed: %v", err)
	}
	if reverse.GetInstantHit() {
		t.Fatalf("sampled fingerprint must not match stored full hash: %+v", reverse)
	}

	// fb: fallback fingerprints never trigger instant hits, even when stored READY.
	fbHash := biz.FallbackFingerprintPrefix + fullHash
	fbFirst, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-c", Title: "fb first", Filename: "fb.mp4", SizeBytes: 1500, Sha256: fbHash,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession fb first failed: %v", err)
	}
	if fbFirst.GetInstantHit() {
		t.Fatalf("fb fingerprint must not instant hit on creation: %+v", fbFirst)
	}
	if _, err := uc.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId: fbFirst.GetVideoId(), RawObjectKey: fbFirst.GetRawObjectKey(), OwnerUid: "owner-c",
	}); err != nil {
		t.Fatalf("CompleteUpload fb first failed: %v", err)
	}
	markVideoReadyForTest(t, uc, fbFirst.GetVideoId())
	fbSecond, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-c", Title: "fb second", Filename: "fb2.mp4", SizeBytes: 1500, Sha256: fbHash,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession fb second failed: %v", err)
	}
	if fbSecond.GetInstantHit() {
		t.Fatalf("fb fallback fingerprint must never instant hit: %+v", fbSecond)
	}

	// Legacy rows with size_bytes=0 must not cause false hits.
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_legacy", OwnerUid: "owner-a", Title: "legacy",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_READY,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
	}); err != nil {
		t.Fatalf("CreateVideo legacy failed: %v", err)
	}
	if err := repo.SetVideoSHA256(ctx, "vid_legacy", "legacy-sha"); err != nil {
		t.Fatalf("SetVideoSHA256 legacy failed: %v", err)
	}
	legacy, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: "owner-b", Title: "legacy", Filename: "legacy.mp4", SizeBytes: 100, Sha256: "legacy-sha",
	})
	if err != nil {
		t.Fatalf("CreateUploadSession legacy failed: %v", err)
	}
	if legacy.GetInstantHit() {
		t.Fatalf("legacy size_bytes=0 row must not instant hit: %+v", legacy)
	}
}
