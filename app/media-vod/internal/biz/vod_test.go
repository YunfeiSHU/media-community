package biz_test

import (
	"context"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
)

func TestVodUsecase_FullUploadTranscodeAndModerationFlow(t *testing.T) {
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
		OwnerUid: "u-2002",
		Title:    "Re-upload same file",
		Filename: "copy.mp4",
		Sha256:   "abc123sha",
	})
	if err != nil || !hitResp.GetInstantHit() || hitResp.GetVideoId() != upResp.GetVideoId() {
		t.Fatalf("expected SHA256 instant hit, got %+v err=%v", hitResp, err)
	}

	// 5. Validation error on empty input
	if _, err := uc.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument error, got %v", err)
	}
}
