package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
	"github.com/media-project/media-project/pkg/moderation"
)

func createServiceTestVideo(t *testing.T, repo *data.MemoryVodRepo, videoID, title, description string, status vodv1.VideoStatus) {
	t.Helper()
	if err := repo.CreateVideo(context.Background(), &vodv1.VideoAsset{
		VideoId:     videoID,
		OwnerUid:    "owner-mod",
		Title:       title,
		Description: description,
		Status:      status,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	}); err != nil {
		t.Fatalf("CreateVideo(%s) failed: %v", videoID, err)
	}
}

func newServiceWithAuditor(repo *data.MemoryVodRepo, auditor moderation.ContentAuditor) *VodService {
	uc := biz.NewVodUsecase(repo, data.NewMinioStorageSigner(), data.NewLocalTemporalClient())
	if auditor != nil {
		uc = uc.WithContentAuditor(auditor)
	}
	return NewVodService(uc)
}

func TestVodService_SubmitModerationApprovedBlockedAndTitleFallback(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	auditor := moderation.NewRuleContentAuditor(moderation.NewTrieFilter([]string{"违禁词", "badword"}))
	svc := newServiceWithAuditor(repo, auditor)

	createServiceTestVideo(t, repo, "vid_clean", "Clean title", "Safe description", vodv1.VideoStatus_VIDEO_STATUS_AUDITING)
	cleanResp, err := svc.SubmitModeration(ctx, &vodv1.SubmitModerationRequest{
		VideoId:         "vid_clean",
		FrameLabels:     []string{"safe", "normal"},
		AudioTranscript: "欢迎大家观看",
	})
	if err != nil {
		t.Fatalf("SubmitModeration clean failed: %v", err)
	}
	if cleanResp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY ||
		cleanResp.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED {
		t.Fatalf("unexpected clean moderation response: %+v", cleanResp)
	}
	if strings.Contains(cleanResp.GetReason(), "auto-approved after transcode") {
		t.Fatalf("legacy auto-approval reason leaked into moderation response: %q", cleanResp.GetReason())
	}
	cleanAsset, _ := repo.GetVideo(ctx, "vid_clean")
	if cleanAsset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY ||
		cleanAsset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED {
		t.Fatalf("clean video not READY/APPROVED: %+v", cleanAsset)
	}

	createServiceTestVideo(t, repo, "vid_frame_risk", "normal", "", vodv1.VideoStatus_VIDEO_STATUS_AUDITING)
	blockedResp, err := svc.SubmitModeration(ctx, &vodv1.SubmitModerationRequest{
		VideoId:         "vid_frame_risk",
		FrameLabels:     []string{"nsfw"},
		AudioTranscript: "正常音频",
	})
	if err != nil {
		t.Fatalf("SubmitModeration frame risk failed: %v", err)
	}
	if blockedResp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED ||
		blockedResp.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED ||
		!strings.Contains(blockedResp.GetReason(), "porn") {
		t.Fatalf("unexpected blocked moderation response: %+v", blockedResp)
	}
	blockedAsset, _ := repo.GetVideo(ctx, "vid_frame_risk")
	if blockedAsset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED ||
		blockedAsset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("risk video not BLOCKED/REJECTED: %+v", blockedAsset)
	}

	// No transcript supplied: title + description must be sent to moderation.
	createServiceTestVideo(t, repo, "vid_title_risk", "标题含有违禁词", "普通简介", vodv1.VideoStatus_VIDEO_STATUS_AUDITING)
	titleResp, err := svc.SubmitModeration(ctx, &vodv1.SubmitModerationRequest{
		VideoId: "vid_title_risk",
	})
	if err != nil {
		t.Fatalf("SubmitModeration title fallback failed: %v", err)
	}
	if titleResp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED ||
		titleResp.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("title/description risk not blocked: %+v", titleResp)
	}
}

type failingServiceAuditor struct {
	err error
}

func (f failingServiceAuditor) AuditMedia(_ context.Context, _ moderation.MediaAuditInput) (moderation.MediaAuditResult, error) {
	return moderation.MediaAuditResult{}, f.err
}

func TestVodService_SubmitModerationFailClosedWithoutAuditorOrOnError(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()

	createServiceTestVideo(t, repo, "vid_no_auditor", "clean", "", vodv1.VideoStatus_VIDEO_STATUS_AUDITING)
	noAuditorSvc := newServiceWithAuditor(repo, nil)
	if _, err := noAuditorSvc.SubmitModeration(ctx, &vodv1.SubmitModerationRequest{
		VideoId:         "vid_no_auditor",
		AudioTranscript: "clean",
	}); err == nil {
		t.Fatalf("expected error when content auditor is missing")
	}
	asset, _ := repo.GetVideo(ctx, "vid_no_auditor")
	if asset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_AUDITING ||
		asset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING {
		t.Fatalf("missing auditor must keep video AUDITING/PENDING: %+v", asset)
	}

	createServiceTestVideo(t, repo, "vid_auditor_err", "clean", "", vodv1.VideoStatus_VIDEO_STATUS_AUDITING)
	failSvc := newServiceWithAuditor(repo, failingServiceAuditor{err: errors.New("audit backend unavailable")})
	if _, err := failSvc.SubmitModeration(ctx, &vodv1.SubmitModerationRequest{
		VideoId:         "vid_auditor_err",
		AudioTranscript: "clean",
	}); err == nil {
		t.Fatalf("expected auditor error to propagate")
	}
	asset, _ = repo.GetVideo(ctx, "vid_auditor_err")
	if asset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_AUDITING ||
		asset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING {
		t.Fatalf("auditor error must keep video AUDITING/PENDING: %+v", asset)
	}

	if _, err := noAuditorSvc.SubmitModeration(ctx, &vodv1.SubmitModerationRequest{}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("empty video_id should be InvalidArgument, got %v", err)
	}
}

func TestVodService_ReleaseHQUpgradeRollbackAndPermanent(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	svc := newServiceWithAuditor(repo, moderation.NewRuleContentAuditor(moderation.NewTrieFilter(nil)))
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:     "vid_hq_release",
		OwnerUid:    "owner",
		Title:       "hq",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_READY,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if err := repo.SaveUploadSession(ctx, "vid_hq_release", "owner", "raw/owner/vid_hq_release.mp4", 10, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SaveUploadSession failed: %v", err)
	}
	if _, claimed, err := repo.ClaimHQUpgrade(ctx, "vid_hq_release", 88); err != nil || !claimed {
		t.Fatalf("ClaimHQUpgrade = (claimed=%v, err=%v), want claimed", claimed, err)
	}

	resp, err := svc.ReleaseHQUpgrade(ctx, &vodv1.ReleaseHQUpgradeRequest{
		VideoId: "vid_hq_release",
		Reason:  "activity failed",
	})
	if err != nil || !resp.GetReleased() {
		t.Fatalf("ReleaseHQUpgrade rollback = (%+v, %v), want released", resp, err)
	}
	if repo.TranscodeStage("vid_hq_release") != biz.TranscodeStageFastOnly {
		t.Fatalf("stage after rollback = %d, want FAST_ONLY", repo.TranscodeStage("vid_hq_release"))
	}
	video, _ := repo.GetVideo(ctx, "vid_hq_release")
	if video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("release must never change READY status: %+v", video)
	}

	if _, claimed, err := repo.ClaimHQUpgrade(ctx, "vid_hq_release", 99); err != nil || !claimed {
		t.Fatalf("second ClaimHQUpgrade = (claimed=%v, err=%v), want claimed", claimed, err)
	}
	resp, err = svc.ReleaseHQUpgrade(ctx, &vodv1.ReleaseHQUpgradeRequest{
		VideoId:   "vid_hq_release",
		Permanent: true,
		Reason:    "NoSuchKey",
	})
	if err != nil || !resp.GetReleased() {
		t.Fatalf("permanent ReleaseHQUpgrade = (%+v, %v), want released", resp, err)
	}
	if repo.TranscodeStage("vid_hq_release") != biz.TranscodeStageHQUnavailable {
		t.Fatalf("stage after permanent release = %d, want HQ_UNAVAILABLE",
			repo.TranscodeStage("vid_hq_release"))
	}
	video, _ = repo.GetVideo(ctx, "vid_hq_release")
	if video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY ||
		video.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED {
		t.Fatalf("permanent release must keep READY/APPROVED: %+v", video)
	}
	if _, claimed, err := repo.ClaimHQUpgrade(ctx, "vid_hq_release", 100); err != nil || claimed {
		t.Fatalf("HQ_UNAVAILABLE video must not be claimable: claimed=%v err=%v", claimed, err)
	}
	resp, err = svc.ReleaseHQUpgrade(ctx, &vodv1.ReleaseHQUpgradeRequest{
		VideoId:   "vid_hq_release",
		Permanent: true,
	})
	if err != nil || resp.GetReleased() {
		t.Fatalf("idempotent permanent release = (%+v, %v), want not released", resp, err)
	}
	if _, err := svc.ReleaseHQUpgrade(ctx, &vodv1.ReleaseHQUpgradeRequest{}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("empty video_id should be InvalidArgument, got %v", err)
	}
}
