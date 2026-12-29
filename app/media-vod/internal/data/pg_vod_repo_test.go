package data

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

type fakeVodRowScanner struct {
	values []any
}

func (f fakeVodRowScanner) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = f.values[i].(string)
		case *int16:
			*p = int16(f.values[i].(int))
		case *int64:
			*p = f.values[i].(int64)
		case *bool:
			*p = f.values[i].(bool)
		case *time.Time:
			*p = f.values[i].(time.Time)
		}
	}
	return nil
}

func TestScanVodVideo_MapsFieldsAndTimestamps(t *testing.T) {
	created := time.Unix(1_700_000_000, 0).UTC()
	row := fakeVodRowScanner{values: []any{
		"vid_1", "u_1", "Title", "Desc", "sha256", 4, 2,
		int64(61000), "/vod-media/vid_1/cover.jpg", "/vod-media/vid_1/sprite.jpg",
		"/vod-media/vid_1/master.m3u8", "/vod-media/vid_1/master.m3u8",
		true, true, "wm_seed", created, created,
	}}
	asset, err := scanVodVideo(row)
	if err != nil {
		t.Fatalf("scanVodVideo failed: %v", err)
	}
	if asset.GetVideoId() != "vid_1" || asset.GetOwnerUid() != "u_1" || asset.GetTitle() != "Title" {
		t.Fatalf("unexpected identity fields: %+v", asset)
	}
	if asset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("status = %v, want READY", asset.GetStatus())
	}
	if asset.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED {
		t.Fatalf("audit = %v, want APPROVED", asset.GetAuditStatus())
	}
	if asset.GetDurationMs() != 61000 || asset.GetCoverUrl() != "/vod-media/vid_1/cover.jpg" {
		t.Fatalf("unexpected media fields: %+v", asset)
	}
	if !asset.GetDrmEnabled() || !asset.GetVipRequired() || asset.GetWatermarkSeed() != "wm_seed" {
		t.Fatalf("unexpected drm/vip/watermark fields: %+v", asset)
	}
	if asset.GetCreatedAtUnix() != created.Unix() {
		t.Fatalf("created_at_unix = %d, want %d", asset.GetCreatedAtUnix(), created.Unix())
	}
}

func TestVodTranscodeInput_JSONCompatibility(t *testing.T) {
	input := VodTranscodeInput{VideoID: "vid_1", RawObjectKey: "raw/u/a.mp4", EnableDRM: true}
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	text := string(encoded)
	for _, key := range []string{`"VideoID"`, `"video_id"`, `"RawObjectKey"`, `"raw_object_key"`, `"EnableDRM"`, `"enable_drm"`} {
		if !strings.Contains(text, key) {
			t.Fatalf("marshaled payload missing %s: %s", key, text)
		}
	}

	for _, raw := range []string{
		`{"VideoID":"vid_2","RawObjectKey":"raw/a.mp4","EnableDRM":true}`,
		`{"video_id":"vid_2","raw_object_key":"raw/a.mp4","enable_drm":true}`,
	} {
		var decoded VodTranscodeInput
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatalf("unmarshal %s failed: %v", raw, err)
		}
		if decoded.VideoID != "vid_2" || decoded.RawObjectKey != "raw/a.mp4" || !decoded.EnableDRM {
			t.Fatalf("unexpected decoded input: %+v", decoded)
		}
	}
}

func TestPostgresVodRepo_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run PostgreSQL integration test")
	}
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://app:app_dev_password@127.0.0.1:5432/video_platform?sslmode=disable"
	}
	ctx := context.Background()
	repo, err := NewPostgresVodRepoWithDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("connect postgres failed: %v", err)
	}
	defer repo.Close()

	videoID := "vid_it_" + randomIDHex(6)
	sha := "sha_it_" + randomIDHex(8)
	defer func() {
		_, _ = repo.Pool().Exec(context.Background(), `DELETE FROM vod.videos WHERE video_id = $1`, videoID)
	}()

	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:       videoID,
		OwnerUid:      "owner_it",
		Title:         "integration",
		Status:        vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		AuditStatus:   commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
		CreatedAtUnix: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if err := repo.SetVideoFingerprint(ctx, videoID, sha, 1234); err != nil {
		t.Fatalf("SetVideoFingerprint failed: %v", err)
	}
	if err := repo.SaveUploadSession(ctx, videoID, "owner_it", "raw/owner/video.mp4", 1234, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("SaveUploadSession failed: %v", err)
	}
	if err := repo.MarkUploadCompleted(ctx, videoID); err != nil {
		t.Fatalf("MarkUploadCompleted failed: %v", err)
	}
	got, err := repo.GetVideo(ctx, videoID)
	if err != nil {
		t.Fatalf("GetVideo failed: %v", err)
	}
	if got.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING {
		t.Fatalf("status after MarkUploadCompleted = %v", got.GetStatus())
	}
	updated, err := repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:          videoID,
		Success:          true,
		DurationMs:       4000,
		CoverPath:        "/vod-media/" + videoID + "/cover.jpg",
		SpritePath:       "/vod-media/" + videoID + "/sprite.jpg",
		HlsManifestPath:  "/vod-media/" + videoID + "/master.m3u8",
		DashManifestPath: "/vod-media/" + videoID + "/master.m3u8",
		Profiles: []*commonv1.MediaProfile{{
			Quality: "360p", Width: 640, Height: 360, BitrateKbps: 800,
			Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, PlaylistPath: "/vod-media/" + videoID + "/master.m3u8",
		}},
	})
	if err != nil {
		t.Fatalf("UpdateTranscodeResult failed: %v", err)
	}
	if updated.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_AUDITING || len(updated.GetProfiles()) != 1 {
		t.Fatalf("unexpected transcode result: %+v", updated)
	}
	if err := repo.UpdateAuditStatus(ctx, videoID, commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED, vodv1.VideoStatus_VIDEO_STATUS_READY); err != nil {
		t.Fatalf("UpdateAuditStatus failed: %v", err)
	}
	hit, err := repo.FindReadyBySHA256(ctx, sha, 1234)
	if err != nil {
		t.Fatalf("FindReadyBySHA256 failed: %v", err)
	}
	if hit.GetVideoId() != videoID {
		t.Fatalf("FindReadyBySHA256 returned %s, want %s", hit.GetVideoId(), videoID)
	}
	if _, err := repo.FindReadyBySHA256(ctx, sha, 4321); err == nil {
		t.Fatalf("FindReadyBySHA256 with different size must miss")
	}
	if _, err := repo.FindReadyBySHA256(ctx, sha, 0); err == nil {
		t.Fatalf("FindReadyBySHA256 with unknown size must miss")
	}
	items, total, err := repo.ListVideos(ctx, "owner_it", true, 1, 20)
	if err != nil {
		t.Fatalf("ListVideos failed: %v", err)
	}
	found := false
	for _, item := range items {
		if item.GetVideoId() == videoID {
			found = true
		}
	}
	if !found || total < 1 {
		t.Fatalf("ListVideos missing created video: found=%v total=%d", found, total)
	}
}
