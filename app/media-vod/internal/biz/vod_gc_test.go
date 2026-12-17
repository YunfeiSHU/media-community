package biz_test

import (
	"context"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
)

func TestVodUsecase_CleanupExpiredUploadSessions(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryVodRepo()
	uc := biz.NewVodUsecase(repo, data.NewMinioStorageSigner(), data.NewLocalTemporalClient())
	now := time.Now()

	create := func(videoID string, status vodv1.VideoStatus) {
		t.Helper()
		if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
			VideoId:       videoID,
			OwnerUid:      "owner_gc",
			Title:         videoID,
			Status:        status,
			AuditStatus:   commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
			CreatedAtUnix: now.Unix(),
		}); err != nil {
			t.Fatalf("CreateVideo failed: %v", err)
		}
	}

	create("vid_gc_expired", vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
	create("vid_gc_fresh", vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
	create("vid_gc_completed", vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
	create("vid_gc_transcoding", vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING)
	create("vid_gc_ready", vodv1.VideoStatus_VIDEO_STATUS_READY)

	for _, videoID := range []string{"vid_gc_expired", "vid_gc_completed", "vid_gc_transcoding", "vid_gc_ready"} {
		if err := repo.SaveUploadSession(ctx, videoID, "owner_gc", "raw/owner/"+videoID+".mp4", 10, now.Add(-time.Hour)); err != nil {
			t.Fatalf("SaveUploadSession(%s) failed: %v", videoID, err)
		}
	}
	if err := repo.SaveUploadSession(ctx, "vid_gc_fresh", "owner_gc", "raw/owner/fresh.mp4", 10, now.Add(time.Hour)); err != nil {
		t.Fatalf("SaveUploadSession(fresh) failed: %v", err)
	}
	if err := repo.MarkUploadCompleted(ctx, "vid_gc_completed"); err != nil {
		t.Fatalf("MarkUploadCompleted failed: %v", err)
	}

	removed, err := uc.CleanupExpiredUploadSessions(ctx, now)
	if err != nil {
		t.Fatalf("CleanupExpiredUploadSessions failed: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	// Idempotent and safe repeated invocation.
	removedAgain, err := uc.CleanupExpiredUploadSessions(ctx, now)
	if err != nil || removedAgain != 0 {
		t.Fatalf("second cleanup = (%d, %v), want (0, nil)", removedAgain, err)
	}
	// The freshly-uploading video still exists and keeps its session.
	if _, err := uc.GetVideo(ctx, "vid_gc_fresh"); err != nil {
		t.Fatalf("fresh uploading video should remain: %v", err)
	}
}

// repoWithoutGC embeds the VodRepo interface but intentionally does not
// implement UploadSessionGCStore.
type repoWithoutGC struct {
	biz.VodRepo
}

func TestVodUsecase_CleanupExpiredUploadSessions_SkipsRepoWithoutGCStore(t *testing.T) {
	ctx := context.Background()
	uc := biz.NewVodUsecase(
		repoWithoutGC{VodRepo: data.NewMemoryVodRepo()},
		data.NewMinioStorageSigner(),
		data.NewLocalTemporalClient(),
	)
	removed, err := uc.CleanupExpiredUploadSessions(ctx, time.Now())
	if err != nil {
		t.Fatalf("expected no error for repo without GC store, got %v", err)
	}
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}

	// Zero `before` is normalized and nil repo remains safe.
	empty := &biz.VodUsecase{}
	if removed, err := empty.CleanupExpiredUploadSessions(ctx, time.Time{}); err != nil || removed != 0 {
		t.Fatalf("empty usecase cleanup = (%d, %v), want (0, nil)", removed, err)
	}
}
