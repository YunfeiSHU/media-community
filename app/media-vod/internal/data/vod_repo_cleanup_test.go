package data

import (
	"context"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

func createTestVideo(t *testing.T, repo *MemoryVodRepo, videoID string, status vodv1.VideoStatus) {
	t.Helper()
	if err := repo.CreateVideo(context.Background(), &vodv1.VideoAsset{
		VideoId:       videoID,
		OwnerUid:      "owner_gc",
		Title:         videoID,
		Status:        status,
		AuditStatus:   commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
		CreatedAtUnix: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("CreateVideo(%s) failed: %v", videoID, err)
	}
}

func TestMemoryVodRepo_CleanupExpiredUploadSessions(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	now := time.Now()

	createTestVideo(t, repo, "vid_upload_expired", vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
	createTestVideo(t, repo, "vid_upload_fresh", vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
	createTestVideo(t, repo, "vid_completed_expired", vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
	createTestVideo(t, repo, "vid_transcoding_expired", vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING)
	createTestVideo(t, repo, "vid_ready_expired", vodv1.VideoStatus_VIDEO_STATUS_READY)

	if err := repo.SaveUploadSession(ctx, "vid_upload_expired", "owner_gc", "raw/owner/a.mp4", 10, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("save expired session: %v", err)
	}
	if err := repo.SaveUploadSession(ctx, "vid_upload_fresh", "owner_gc", "raw/owner/b.mp4", 10, now.Add(time.Hour)); err != nil {
		t.Fatalf("save fresh session: %v", err)
	}
	if err := repo.SaveUploadSession(ctx, "vid_completed_expired", "owner_gc", "raw/owner/c.mp4", 10, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("save completed session: %v", err)
	}
	if err := repo.MarkUploadCompleted(ctx, "vid_completed_expired"); err != nil {
		t.Fatalf("MarkUploadCompleted failed: %v", err)
	}
	if err := repo.SaveUploadSession(ctx, "vid_transcoding_expired", "owner_gc", "raw/owner/d.mp4", 10, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("save transcoding session: %v", err)
	}
	if err := repo.SaveUploadSession(ctx, "vid_ready_expired", "owner_gc", "raw/owner/e.mp4", 10, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("save ready session: %v", err)
	}

	removed, err := repo.CleanupExpiredUploadSessions(ctx, now)
	if err != nil {
		t.Fatalf("CleanupExpiredUploadSessions failed: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	repo.mu.RLock()
	_, expiredExists := repo.sessions["vid_upload_expired"]
	_, freshExists := repo.sessions["vid_upload_fresh"]
	_, completedExists := repo.sessions["vid_completed_expired"]
	_, transcodingExists := repo.sessions["vid_transcoding_expired"]
	_, readyExists := repo.sessions["vid_ready_expired"]
	repo.mu.RUnlock()
	if expiredExists {
		t.Fatalf("expired uploading session should be deleted")
	}
	if !freshExists || !completedExists || !transcodingExists || !readyExists {
		t.Fatalf("preserved sessions mismatch: fresh=%v completed=%v transcoding=%v ready=%v",
			freshExists, completedExists, transcodingExists, readyExists)
	}

	// Idempotent second run removes nothing.
	removedAgain, err := repo.CleanupExpiredUploadSessions(ctx, now)
	if err != nil {
		t.Fatalf("second CleanupExpiredUploadSessions failed: %v", err)
	}
	if removedAgain != 0 {
		t.Fatalf("second cleanup removed = %d, want 0", removedAgain)
	}
}

func TestMemoryVodRepo_CleanupExpiredUploadSessions_ConcurrentIdempotent(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	now := time.Now()
	const total = 24
	for i := 0; i < total; i++ {
		videoID := "vid_gc_concurrent_" + randomIDHex(4)
		createTestVideo(t, repo, videoID, vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
		if err := repo.SaveUploadSession(ctx, videoID, "owner_gc", "raw/owner/"+videoID+".mp4", 10, now.Add(-time.Hour)); err != nil {
			t.Fatalf("save session %d: %v", i, err)
		}
	}

	workers := 8
	var wg sync.WaitGroup
	results := make(chan int64, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			removed, err := repo.CleanupExpiredUploadSessions(ctx, now)
			if err != nil {
				t.Errorf("concurrent cleanup failed: %v", err)
				return
			}
			results <- removed
		}()
	}
	wg.Wait()
	close(results)
	var sum int64
	for removed := range results {
		sum += removed
	}
	if sum != total {
		t.Fatalf("concurrent removed sum = %d, want %d", sum, total)
	}
	repo.mu.RLock()
	remaining := len(repo.sessions)
	repo.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("remaining sessions = %d, want 0", remaining)
	}
	removed, err := repo.CleanupExpiredUploadSessions(ctx, now)
	if err != nil || removed != 0 {
		t.Fatalf("post-concurrency cleanup = (%d, %v), want (0, nil)", removed, err)
	}
}

func TestPostgresVodRepo_CleanupExpiredUploadSessions_RequiresPool(t *testing.T) {
	var nilRepo *PostgresVodRepo
	if _, err := nilRepo.CleanupExpiredUploadSessions(context.Background(), time.Now()); err == nil {
		t.Fatalf("expected error for nil repo")
	}
	repo := NewPostgresVodRepo(nil)
	if _, err := repo.CleanupExpiredUploadSessions(context.Background(), time.Now()); err == nil {
		t.Fatalf("expected error for nil pool")
	}
}
