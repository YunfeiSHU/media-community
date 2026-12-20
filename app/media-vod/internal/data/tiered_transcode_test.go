package data

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"go.temporal.io/sdk/client"
)

func seedReadyVideo(t *testing.T, repo *MemoryVodRepo, videoID string) {
	t.Helper()
	if err := repo.CreateVideo(context.Background(), &vodv1.VideoAsset{
		VideoId:     videoID,
		OwnerUid:    "owner",
		Title:       videoID,
		Status:      vodv1.VideoStatus_VIDEO_STATUS_READY,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
		DrmEnabled:  true,
		Profiles: []*commonv1.MediaProfile{
			{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, PlaylistPath: "/vod-media/" + videoID + "/720p/index.m3u8"},
			{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, PlaylistPath: "/vod-media/" + videoID + "/480p/index.m3u8"},
		},
		HlsManifestPath:  "/vod-media/" + videoID + "/master.m3u8",
		DashManifestPath: "/vod-media/" + videoID + "/master.m3u8",
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
}

func TestMemoryVodRepo_HQUpgradeKeepsReadyAndMergesProfiles(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	videoID := "vid_hq_merge"
	seedReadyVideo(t, repo, videoID)

	updated, err := repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:          videoID,
		Success:          true,
		Stage:            "hq",
		HlsManifestPath:  "/vod-media/" + videoID + "/master.m3u8?v=2",
		DashManifestPath: "/vod-media/" + videoID + "/master.m3u8?v=2",
		Profiles: []*commonv1.MediaProfile{
			{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264, PlaylistPath: "/vod-media/" + videoID + "/1080p/index.m3u8"},
			{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H265, PlaylistPath: "/vod-media/" + videoID + "/1080p_hevc/index.m3u8"},
		},
	})
	if err != nil {
		t.Fatalf("UpdateTranscodeResult failed: %v", err)
	}
	if updated.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("status = %v, want READY (HQ upgrade must not interrupt playback)", updated.GetStatus())
	}
	qualities := make(map[string]commonv1.VideoCodec, len(updated.GetProfiles()))
	for _, profile := range updated.GetProfiles() {
		qualities[profile.GetQuality()] = profile.GetCodec()
	}
	if len(qualities) != 4 {
		t.Fatalf("merged profiles = %d, want 4: %v", len(qualities), qualities)
	}
	for _, quality := range []string{"480p", "720p", "1080p", "1080p_hevc"} {
		if _, ok := qualities[quality]; !ok {
			t.Fatalf("merged profiles missing %s: %v", quality, qualities)
		}
	}
	if qualities["1080p_hevc"] != commonv1.VideoCodec_VIDEO_CODEC_H265 {
		t.Fatalf("1080p_hevc codec = %v, want H265", qualities["1080p_hevc"])
	}
	if repo.TranscodeStage(videoID) != biz.TranscodeStageHQReady {
		t.Fatalf("stage = %d, want HQ_READY", repo.TranscodeStage(videoID))
	}
	if repo.HQUpdatedAt(videoID).IsZero() {
		t.Fatalf("hq_updated_at was not set")
	}
	if !strings.Contains(updated.GetHlsManifestPath(), "?v=2") {
		t.Fatalf("hls manifest path not updated: %q", updated.GetHlsManifestPath())
	}

	// Repeating the same HQ callback must upsert, not duplicate profiles.
	repeated, err := repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId: videoID,
		Success: true,
		Profiles: []*commonv1.MediaProfile{
			{Quality: "1080p_hevc", Width: 1920, Height: 1080, BitrateKbps: 3600, Codec: commonv1.VideoCodec_VIDEO_CODEC_H265, PlaylistPath: "/vod-media/" + videoID + "/1080p_hevc/index.m3u8"},
		},
	})
	if err != nil {
		t.Fatalf("repeated UpdateTranscodeResult failed: %v", err)
	}
	if len(repeated.GetProfiles()) != 4 {
		t.Fatalf("repeated merge profiles = %d, want 4", len(repeated.GetProfiles()))
	}

	// An HQ-stage failure callback must never demote an already READY video.
	hqFailure, err := repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId: videoID,
		Success: false,
		Stage:   "hq",
	})
	if err != nil {
		t.Fatalf("HQ failure callback on READY video errored: %v", err)
	}
	if hqFailure.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		t.Fatalf("HQ failure callback demoted READY video to %v", hqFailure.GetStatus())
	}
}

func TestMemoryVodRepo_NonReadyTranscodeResultLegacyBehavior(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	videoID := "vid_legacy"
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:     videoID,
		OwnerUid:    "owner",
		Title:       videoID,
		Status:      vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	updated, err := repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId:    videoID,
		Success:    true,
		DurationMs: 12345,
		Profiles: []*commonv1.MediaProfile{
			{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
		},
	})
	if err != nil {
		t.Fatalf("UpdateTranscodeResult failed: %v", err)
	}
	if updated.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_AUDITING {
		t.Fatalf("status = %v, want AUDITING", updated.GetStatus())
	}
	if updated.GetDurationMs() != 12345 || len(updated.GetProfiles()) != 1 {
		t.Fatalf("unexpected legacy update: %+v", updated)
	}
	failed, err := repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId: videoID,
		Success: false,
	})
	if err != nil {
		t.Fatalf("failure UpdateTranscodeResult failed: %v", err)
	}
	if failed.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_FAILED {
		t.Fatalf("status = %v, want FAILED", failed.GetStatus())
	}
}

func TestMemoryVodRepo_TieredTranscodeCASStateMachine(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	videoID := "vid_cas"
	seedReadyVideo(t, repo, videoID)
	if err := repo.SaveUploadSession(ctx, videoID, "owner", "raw/owner/vid_cas.mp4", 100, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SaveUploadSession failed: %v", err)
	}

	candidate, claimed, err := repo.ClaimHQUpgrade(ctx, videoID, 77)
	if err != nil || !claimed || candidate == nil {
		t.Fatalf("first claim = (%+v, %v, %v), want claimed", candidate, claimed, err)
	}
	if candidate.RawObjectKey != "raw/owner/vid_cas.mp4" || !candidate.EnableDRM || candidate.HeatScore != 77 {
		t.Fatalf("unexpected candidate: %+v", candidate)
	}
	if repo.TranscodeStage(videoID) != biz.TranscodeStageHQQueued {
		t.Fatalf("stage = %d, want HQ_QUEUED", repo.TranscodeStage(videoID))
	}

	second, claimedAgain, err := repo.ClaimHQUpgrade(ctx, videoID, 90)
	if err != nil || claimedAgain || second != nil {
		t.Fatalf("second claim = (%+v, %v, %v), want not claimed", second, claimedAgain, err)
	}
	if err := repo.ReleaseHQUpgradeClaim(ctx, videoID); err != nil {
		t.Fatalf("ReleaseHQUpgradeClaim failed: %v", err)
	}
	if repo.TranscodeStage(videoID) != biz.TranscodeStageFastOnly {
		t.Fatalf("stage after release = %d, want FAST_ONLY", repo.TranscodeStage(videoID))
	}

	again, claimedAgain, err := repo.ClaimHQUpgrade(ctx, videoID, 90)
	if err != nil || !claimedAgain || again == nil {
		t.Fatalf("claim after release failed: candidate=%+v claimed=%v err=%v", again, claimedAgain, err)
	}
	if err := repo.MarkHQReady(ctx, videoID); err != nil {
		t.Fatalf("MarkHQReady failed: %v", err)
	}
	if repo.TranscodeStage(videoID) != biz.TranscodeStageHQReady || repo.HQUpdatedAt(videoID).IsZero() {
		t.Fatalf("MarkHQReady state mismatch: stage=%d hq_at=%v", repo.TranscodeStage(videoID), repo.HQUpdatedAt(videoID))
	}
	if err := repo.MarkHQReady(ctx, "vid_missing"); err == nil {
		t.Fatalf("MarkHQReady missing video should error")
	}
	notReady := NewMemoryVodRepo()
	if err := notReady.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_transcoding", OwnerUid: "o", Title: "t",
		Status: vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if _, claimed, err := notReady.ClaimHQUpgrade(ctx, "vid_transcoding", 100); err != nil || claimed {
		t.Fatalf("non-READY claim = (%v, %v), want not claimed", claimed, err)
	}
}

func TestLocalTemporalClient_RecordsHQSubmitted(t *testing.T) {
	client := NewLocalTemporalClient()
	wfID, err := client.StartVodHeatUpgradeDAG(context.Background(), "vid_9", "raw/a.mp4", true, 123)
	if err != nil {
		t.Fatalf("StartVodHeatUpgradeDAG failed: %v", err)
	}
	if wfID != "wf-vod-hq-vid_9" {
		t.Fatalf("workflow id = %q, want wf-vod-hq-vid_9", wfID)
	}
	client.mu.lock()
	submitted := append([]string(nil), client.HQSubmitted...)
	fallbackSubmitted := append([]string(nil), client.Submitted...)
	client.mu.unlock()
	if len(submitted) != 1 || submitted[0] != "wf-vod-hq-vid_9" {
		t.Fatalf("HQSubmitted = %v", submitted)
	}
	if len(fallbackSubmitted) != 0 {
		t.Fatalf("stage-2 should not be recorded as stage-1 Submitted: %v", fallbackSubmitted)
	}
}

func TestVodTranscodeInput_JSONTieredFieldsCompatibility(t *testing.T) {
	input := VodTranscodeInput{
		VideoID:      "vid_2",
		RawObjectKey: "raw/x.mp4",
		EnableDRM:    true,
		Tier:         "hq",
		HeatScore:    88,
		EnableHEVC:   true,
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	text := string(encoded)
	for _, key := range []string{`"Tier"`, `"tier"`, `"HeatScore"`, `"heat_score"`, `"EnableHEVC"`, `"enable_hevc"`} {
		if !strings.Contains(text, key) {
			t.Fatalf("marshaled payload missing %s: %s", key, text)
		}
	}
	for _, raw := range []string{
		`{"VideoID":"vid_2","RawObjectKey":"raw/x.mp4","EnableDRM":true,"Tier":"hq","HeatScore":88,"EnableHEVC":true}`,
		`{"video_id":"vid_2","raw_object_key":"raw/x.mp4","enable_drm":true,"tier":"hq","heat_score":88,"enable_hevc":true}`,
	} {
		var decoded VodTranscodeInput
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatalf("unmarshal %s failed: %v", raw, err)
		}
		if decoded.Tier != "hq" || decoded.HeatScore != 88 || !decoded.EnableHEVC {
			t.Fatalf("unexpected decoded input: %+v", decoded)
		}
	}
}

func TestMemoryVodRepo_UpdateTranscodeResultHQNoOpOnNonReady(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	videoID := "vid_blocked_hq"
	seedReadyVideo(t, repo, videoID)
	if err := repo.SaveUploadSession(ctx, videoID, "owner", "raw/owner/"+videoID+".mp4", 100, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SaveUploadSession failed: %v", err)
	}
	if _, claimed, err := repo.ClaimHQUpgrade(ctx, videoID, 90); err != nil || !claimed {
		t.Fatalf("ClaimHQUpgrade = (claimed=%v, err=%v), want claimed", claimed, err)
	}
	if err := repo.UpdateAuditStatus(ctx, videoID,
		commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED,
		vodv1.VideoStatus_VIDEO_STATUS_BLOCKED); err != nil {
		t.Fatalf("UpdateAuditStatus failed: %v", err)
	}
	before, _ := repo.GetVideo(ctx, videoID)
	if before.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED || len(before.GetProfiles()) != 2 {
		t.Fatalf("unexpected blocked baseline: %+v", before)
	}

	after, err := repo.UpdateTranscodeResult(ctx, &vodv1.UpdateTranscodeResultRequest{
		VideoId: videoID,
		Success: true,
		Stage:   "hq",
		Profiles: []*commonv1.MediaProfile{
			{Quality: "1080p", Width: 1920, Height: 1080, BitrateKbps: 5000, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
		},
	})
	if err != nil {
		t.Fatalf("HQ callback on BLOCKED video should be a no-op: %v", err)
	}
	if after.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED ||
		after.GetAuditStatus() != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("HQ callback must not overwrite BLOCKED status: %+v", after)
	}
	if len(after.GetProfiles()) != 2 {
		t.Fatalf("HQ callback must not replace BLOCKED profiles: %+v", after.GetProfiles())
	}
	if after.GetProfiles()[0].GetQuality() != "720p" || after.GetProfiles()[1].GetQuality() != "480p" {
		t.Fatalf("blocked video profiles changed: %+v", after.GetProfiles())
	}
	if repo.TranscodeStage(videoID) != biz.TranscodeStageHQQueued {
		t.Fatalf("HQ no-op must not advance transcode_stage: %d", repo.TranscodeStage(videoID))
	}
}

func TestMemoryVodRepo_UpdateTranscodeResultStageGuards(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	seed := func(videoID string, status vodv1.VideoStatus) {
		t.Helper()
		if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
			VideoId: videoID, OwnerUid: "owner", Title: videoID, Status: status,
			AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
		}); err != nil {
			t.Fatalf("CreateVideo(%s) failed: %v", videoID, err)
		}
	}
	successReq := func(videoID, stage string) *vodv1.UpdateTranscodeResultRequest {
		return &vodv1.UpdateTranscodeResultRequest{
			VideoId: videoID, Success: true, Stage: stage,
			Profiles: []*commonv1.MediaProfile{
				{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, Codec: commonv1.VideoCodec_VIDEO_CODEC_H264},
			},
		}
	}

	seed("vid_failed", vodv1.VideoStatus_VIDEO_STATUS_FAILED)
	if _, err := repo.UpdateTranscodeResult(ctx, successReq("vid_failed", "fast")); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("FAILED stage-1 callback error = %v, want InvalidArgument", err)
	}
	failed, _ := repo.GetVideo(ctx, "vid_failed")
	if failed.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_FAILED || len(failed.GetProfiles()) != 0 {
		t.Fatalf("FAILED video must not be overwritten: %+v", failed)
	}

	seed("vid_uploading", vodv1.VideoStatus_VIDEO_STATUS_UPLOADING)
	if _, err := repo.UpdateTranscodeResult(ctx, successReq("vid_uploading", "standard")); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("UPLOADING callback error = %v, want InvalidArgument", err)
	}
	uploading, _ := repo.GetVideo(ctx, "vid_uploading")
	if uploading.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		t.Fatalf("UPLOADING video must not become AUDITING: %+v", uploading)
	}

	seed("vid_blocked", vodv1.VideoStatus_VIDEO_STATUS_BLOCKED)
	if _, err := repo.UpdateTranscodeResult(ctx, successReq("vid_blocked", "standard")); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("BLOCKED stage-1 callback error = %v, want InvalidArgument", err)
	}
	blocked, _ := repo.GetVideo(ctx, "vid_blocked")
	if blocked.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_BLOCKED {
		t.Fatalf("BLOCKED video must stay BLOCKED: %+v", blocked)
	}

	// HQ callback on FAILED is a no-op returning the current asset.
	seed("vid_failed_hq", vodv1.VideoStatus_VIDEO_STATUS_FAILED)
	hqNoop, err := repo.UpdateTranscodeResult(ctx, successReq("vid_failed_hq", "hq"))
	if err != nil {
		t.Fatalf("HQ callback on FAILED should no-op without error: %v", err)
	}
	if hqNoop.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_FAILED || len(hqNoop.GetProfiles()) != 0 {
		t.Fatalf("HQ callback on FAILED changed asset: %+v", hqNoop)
	}
}

func TestMemoryVodRepo_ReapStuckTranscodingVideos(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	now := time.Now()
	createWithAge := func(videoID string, status vodv1.VideoStatus, age time.Duration) {
		t.Helper()
		if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
			VideoId: videoID, OwnerUid: "owner", Title: videoID, Status: status,
			AuditStatus:   commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
			CreatedAtUnix: now.Add(-age).Unix(),
		}); err != nil {
			t.Fatalf("CreateVideo(%s) failed: %v", videoID, err)
		}
	}
	createWithAge("vid_stuck", vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING, 2*time.Hour)
	createWithAge("vid_fresh", vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING, 10*time.Minute)
	createWithAge("vid_auditing", vodv1.VideoStatus_VIDEO_STATUS_AUDITING, 3*time.Hour)
	createWithAge("vid_ready", vodv1.VideoStatus_VIDEO_STATUS_READY, 3*time.Hour)

	reaped, err := repo.ReapStuckTranscodingVideos(ctx, now.Add(-90*time.Minute))
	if err != nil {
		t.Fatalf("ReapStuckTranscodingVideos failed: %v", err)
	}
	if reaped != 1 {
		t.Fatalf("reaped = %d, want 1", reaped)
	}
	for videoID, want := range map[string]vodv1.VideoStatus{
		"vid_stuck":    vodv1.VideoStatus_VIDEO_STATUS_FAILED,
		"vid_fresh":    vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
		"vid_auditing": vodv1.VideoStatus_VIDEO_STATUS_AUDITING,
		"vid_ready":    vodv1.VideoStatus_VIDEO_STATUS_READY,
	} {
		video, _ := repo.GetVideo(ctx, videoID)
		if video.GetStatus() != want {
			t.Fatalf("%s status = %v, want %v", videoID, video.GetStatus(), want)
		}
	}
	reapedAgain, err := repo.ReapStuckTranscodingVideos(ctx, now.Add(-90*time.Minute))
	if err != nil || reapedAgain != 0 {
		t.Fatalf("second reap = (%d, %v), want (0, nil)", reapedAgain, err)
	}
}

func TestMemoryVodRepo_ReconcileStuckHQUpgrades(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	now := time.Now()
	seedReadyVideo(t, repo, "vid_hq_stuck")
	seedReadyVideo(t, repo, "vid_hq_fresh")
	for _, videoID := range []string{"vid_hq_stuck", "vid_hq_fresh"} {
		if err := repo.SaveUploadSession(ctx, videoID, "owner", "raw/owner/"+videoID+".mp4", 100, now.Add(time.Hour)); err != nil {
			t.Fatalf("SaveUploadSession(%s) failed: %v", videoID, err)
		}
		if _, claimed, err := repo.ClaimHQUpgrade(ctx, videoID, 80); err != nil || !claimed {
			t.Fatalf("ClaimHQUpgrade(%s) failed: claimed=%v err=%v", videoID, claimed, err)
		}
	}
	repo.mu.Lock()
	repo.tiers["vid_hq_stuck"].hqQueuedAt = now.Add(-3 * time.Hour)
	repo.updatedAt["vid_hq_stuck"] = now.Add(-3 * time.Hour)
	repo.mu.Unlock()

	reconciled, err := repo.ReconcileStuckHQUpgrades(ctx, now.Add(-2*time.Hour))
	if err != nil {
		t.Fatalf("ReconcileStuckHQUpgrades failed: %v", err)
	}
	if reconciled != 1 {
		t.Fatalf("reconciled = %d, want 1", reconciled)
	}
	if stage := repo.TranscodeStage("vid_hq_stuck"); stage != biz.TranscodeStageFastOnly {
		t.Fatalf("stuck stage after reconcile = %d, want FAST_ONLY", stage)
	}
	if stage := repo.TranscodeStage("vid_hq_fresh"); stage != biz.TranscodeStageHQQueued {
		t.Fatalf("fresh stage = %d, want HQ_QUEUED", stage)
	}
	reconciledAgain, err := repo.ReconcileStuckHQUpgrades(ctx, now.Add(-2*time.Hour))
	if err != nil || reconciledAgain != 0 {
		t.Fatalf("second reconcile = (%d, %v), want (0, nil)", reconciledAgain, err)
	}
}

type fakeSDKWorkflowRun struct {
	client.WorkflowRun
	id string
}

func (r fakeSDKWorkflowRun) GetID() string { return r.id }

type fakeSDKClient struct {
	client.Client
	calls []struct {
		options  client.StartWorkflowOptions
		workflow interface{}
		input    VodTranscodeInput
	}
}

func (c *fakeSDKClient) ExecuteWorkflow(_ context.Context, options client.StartWorkflowOptions, workflow interface{}, args ...interface{}) (client.WorkflowRun, error) {
	var input VodTranscodeInput
	if len(args) > 0 {
		input, _ = args[0].(VodTranscodeInput)
	}
	c.calls = append(c.calls, struct {
		options  client.StartWorkflowOptions
		workflow interface{}
		input    VodTranscodeInput
	}{options: options, workflow: workflow, input: input})
	return fakeSDKWorkflowRun{id: options.ID}, nil
}

func TestTemporalWorkflowClient_TieredDispatch(t *testing.T) {
	t.Setenv("VOD_TIERED_TRANSCODE", "true")
	sdk := &fakeSDKClient{}
	c := NewTemporalWorkflowClientWithClient(sdk, "")
	id, err := c.StartVodTranscodeDAG(context.Background(), "vid_tier", "raw/tier.mp4", false)
	if err != nil {
		t.Fatalf("StartVodTranscodeDAG failed: %v", err)
	}
	if id != "wf-vod-vid_tier" {
		t.Fatalf("workflow id = %q, want wf-vod-vid_tier", id)
	}
	if len(sdk.calls) != 1 || sdk.calls[0].workflow != VodFastPublishWorkflowName ||
		sdk.calls[0].options.TaskQueue != VodTranscodeTaskQueue ||
		sdk.calls[0].input.Tier != "fast" {
		t.Fatalf("unexpected tiered stage-1 dispatch: %+v", sdk.calls)
	}

	hqID, err := c.StartVodHeatUpgradeDAG(context.Background(), "vid_tier", "raw/tier.mp4", true, 77)
	if err != nil {
		t.Fatalf("StartVodHeatUpgradeDAG failed: %v", err)
	}
	if hqID != "wf-vod-hq-vid_tier" {
		t.Fatalf("hq workflow id = %q, want wf-vod-hq-vid_tier", hqID)
	}
	call := sdk.calls[1]
	if call.workflow != VodHeatUpgradeWorkflowName ||
		call.options.ID != "wf-vod-hq-vid_tier" ||
		call.options.TaskQueue != VodTranscodeHQTaskQueue ||
		call.input.Tier != "hq" || call.input.HeatScore != 77 || !call.input.EnableDRM {
		t.Fatalf("unexpected stage-2 dispatch: %+v", call)
	}

	t.Setenv("VOD_TIERED_TRANSCODE", "false")
	legacySDK := &fakeSDKClient{}
	legacy := NewTemporalWorkflowClientWithClient(legacySDK, "")
	if _, err := legacy.StartVodTranscodeDAG(context.Background(), "vid_legacy", "raw/a.mp4", false); err != nil {
		t.Fatalf("legacy StartVodTranscodeDAG failed: %v", err)
	}
	if len(legacySDK.calls) != 1 || legacySDK.calls[0].workflow != VodTranscodeWorkflowName ||
		legacySDK.calls[0].input.Tier != "" {
		t.Fatalf("legacy dispatch mismatch: %+v", legacySDK.calls)
	}
}
