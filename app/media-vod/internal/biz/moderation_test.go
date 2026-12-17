package biz_test

import (
	"context"
	"errors"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
	"github.com/media-project/media-project/pkg/moderation"
)

func createAuditingVideo(t *testing.T, repo *data.MemoryVodRepo, videoID string) {
	t.Helper()
	err := repo.CreateVideo(context.Background(), &vodv1.VideoAsset{
		VideoId:     videoID,
		OwnerUid:    "anchor-1",
		Title:       "VOD " + videoID,
		Status:      vodv1.VideoStatus_VIDEO_STATUS_AUDITING,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	})
	if err != nil {
		t.Fatalf("CreateVideo(%s) failed: %v", videoID, err)
	}
}

func TestVodUsecase_SubmitForModerationApprovedAndBlocked(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	filter := moderation.NewTrieFilter([]string{"违禁词", "badword"})
	auditor := moderation.NewRuleContentAuditor(filter)
	uc := biz.NewVodUsecase(repo, data.NewMinioStorageSigner(), data.NewLocalTemporalClient()).
		WithContentAuditor(auditor)

	// Clean frames + clean transcript -> APPROVED -> READY.
	createAuditingVideo(t, repo, "vid-clean")
	status, err := uc.SubmitForModeration(ctx, "vid-clean", []string{"safe", "normal"}, "欢迎大家观看")
	if err != nil {
		t.Fatalf("SubmitForModeration clean failed: %v", err)
	}
	if status != vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("clean status = %v, want READY", status)
	}
	cleanAsset, err := uc.GetVideo(ctx, "vid-clean")
	if err != nil {
		t.Fatalf("GetVideo clean failed: %v", err)
	}
	if cleanAsset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY ||
		cleanAsset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED {
		t.Fatalf("clean asset not approved/ready: %+v", cleanAsset)
	}

	// Explicit frame label -> REJECTED -> BLOCKED.
	createAuditingVideo(t, repo, "vid-frame")
	frameStatus, err := uc.SubmitForModeration(ctx, "vid-frame", []string{"nsfw"}, "正常音频")
	if err != nil {
		t.Fatalf("SubmitForModeration frame risk failed: %v", err)
	}
	if frameStatus != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED {
		t.Fatalf("frame risk status = %v, want BLOCKED", frameStatus)
	}
	frameAsset, _ := uc.GetVideo(ctx, "vid-frame")
	if frameAsset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED ||
		frameAsset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("frame risk asset not blocked/rejected: %+v", frameAsset)
	}

	// Audio ASR transcript sensitive word with clean frames -> REJECTED -> BLOCKED.
	createAuditingVideo(t, repo, "vid-audio")
	audioStatus, err := uc.SubmitForModeration(ctx, "vid-audio", []string{"safe"}, "这段语音里包含 bad word 内容")
	if err != nil {
		t.Fatalf("SubmitForModeration audio risk failed: %v", err)
	}
	if audioStatus != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED {
		t.Fatalf("audio risk status = %v, want BLOCKED", audioStatus)
	}
	audioAsset, _ := uc.GetVideo(ctx, "vid-audio")
	if audioAsset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("audio risk asset not rejected: %+v", audioAsset)
	}

	// Only APPROVED videos are exposed by only_ready listing.
	list, err := uc.ListVideos(ctx, &vodv1.ListVideosRequest{OnlyReady: true})
	if err != nil {
		t.Fatalf("ListVideos failed: %v", err)
	}
	if len(list.GetVideos()) != 1 || list.GetVideos()[0].GetVideoId() != "vid-clean" {
		t.Fatalf("only-ready videos = %+v, want only vid-clean", list.GetVideos())
	}
}

func TestVodUsecase_SubmitForModerationRequiresAuditorAndHandlesErrors(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	createAuditingVideo(t, repo, "vid-no-auditor")
	uc := biz.NewVodUsecase(repo, data.NewMinioStorageSigner(), data.NewLocalTemporalClient())

	if _, err := uc.SubmitForModeration(ctx, "vid-no-auditor", nil, ""); err == nil {
		t.Fatalf("expected error when content auditor is not configured")
	}
	asset, _ := uc.GetVideo(ctx, "vid-no-auditor")
	if asset.GetStatus() == vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("video without moderation must never become READY: %+v", asset)
	}

	if _, err := uc.SubmitForModeration(ctx, " ", nil, ""); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for empty video_id, got %v", err)
	}

	failing := &stubAuditor{err: errors.New("audit backend unavailable")}
	failUC := biz.NewVodUsecase(repo, data.NewMinioStorageSigner(), data.NewLocalTemporalClient()).
		WithContentAuditor(failing)
	createAuditingVideo(t, repo, "vid-audit-error")
	if _, err := failUC.SubmitForModeration(ctx, "vid-audit-error", []string{"safe"}, "clean"); err == nil {
		t.Fatalf("expected auditor error to propagate")
	}
	asset, _ = uc.GetVideo(ctx, "vid-audit-error")
	if asset.GetStatus() == vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("video must stay non-READY when auditor fails: %+v", asset)
	}

	createAuditingVideo(t, repo, "vid-missing")
	if _, err := uc.WithContentAuditor(moderation.NewRuleContentAuditor(moderation.NewTrieFilter(nil))).
		SubmitForModeration(ctx, "vid-missing", []string{"safe"}, "clean"); err != nil {
		t.Fatalf("existing auditing video should be moderated: %v", err)
	}
	if _, err := uc.SubmitForModeration(ctx, "vid-does-not-exist", nil, ""); err == nil {
		t.Fatalf("expected error for missing video")
	}
}

type stubAuditor struct {
	result moderation.MediaAuditResult
	err    error
}

func (s *stubAuditor) AuditMedia(_ context.Context, _ moderation.MediaAuditInput) (moderation.MediaAuditResult, error) {
	if s.err != nil {
		return moderation.MediaAuditResult{}, s.err
	}
	return s.result, nil
}
