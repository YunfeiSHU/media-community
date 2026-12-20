package integration_test

import (
	"context"
	"testing"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/bff-web"
	mediavod "github.com/media-project/media-project/app/media-vod"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestVodCompleteUploadOwnershipAndPlaybackGateIntegration(t *testing.T) {
	t.Setenv("MINIO_REAL_PIPELINE", "")
	vodSrv, err := mediavod.StartLoopback()
	if err != nil {
		t.Fatalf("start media-vod loopback: %v", err)
	}
	t.Cleanup(vodSrv.Stop)

	bffSrv, err := bffweb.StartLoopback(bffweb.DownstreamEndpoints{VodAddr: vodSrv.GRPCAddr})
	if err != nil {
		t.Fatalf("start bff-web loopback: %v", err)
	}
	t.Cleanup(bffSrv.Stop)

	bffClient := bffwebv1.NewBffWebServiceClient(newGRPCConn(t, bffSrv.GRPCAddr))
	vodClient := vodv1.NewVodServiceClient(newGRPCConn(t, vodSrv.GRPCAddr))

	tokenA := signViewerToken(t, "vod-owner-a")
	tokenB := signViewerToken(t, "vod-owner-b")
	ctxA := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+tokenA)
	ctxB := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+tokenB)

	up, err := bffClient.CreateVodUpload(ctxA, &bffwebv1.CreateVodUploadRequest{
		Title:     "ownership regression",
		Filename:  "owner.mp4",
		SizeBytes: 1024,
		Sha256:    "sha-integration-owner",
	})
	if err != nil {
		t.Fatalf("CreateVodUpload failed: %v", err)
	}
	if up.GetVideoId() == "" {
		t.Fatalf("CreateVodUpload returned empty video_id")
	}

	// Cross-user completion must be rejected before touching the video.
	if _, err := bffClient.CompleteVodUpload(ctxB, &bffwebv1.CompleteVodUploadRequest{
		VideoId:      up.GetVideoId(),
		RawObjectKey: up.GetRawObjectKey(),
	}); err == nil {
		t.Fatalf("cross-user CompleteVodUpload must be rejected")
	} else if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("cross-user CompleteVodUpload code = %v, want PermissionDenied (err=%v)", status.Code(err), err)
	}

	// Owner completion succeeds and moves the video to TRANSCODING.
	completeResp, err := bffClient.CompleteVodUpload(ctxA, &bffwebv1.CompleteVodUploadRequest{
		VideoId:      up.GetVideoId(),
		RawObjectKey: up.GetRawObjectKey(),
	})
	if err != nil {
		t.Fatalf("owner CompleteVodUpload failed: %v", err)
	}
	if completeResp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING {
		t.Fatalf("complete status = %v, want TRANSCODING", completeResp.GetStatus())
	}

	// Drive the asset to READY, then verify re-completing is rejected.
	if _, err := vodClient.UpdateTranscodeResult(context.Background(), &vodv1.UpdateTranscodeResultRequest{
		VideoId:          up.GetVideoId(),
		Success:          true,
		HlsManifestPath:  "vod-media/" + up.GetVideoId() + "/master.m3u8",
		DashManifestPath: "vod-media/" + up.GetVideoId() + "/manifest.mpd",
	}); err != nil {
		t.Fatalf("UpdateTranscodeResult failed: %v", err)
	}
	if _, err := vodClient.ApplyModerationResult(context.Background(), &vodv1.ApplyModerationResultRequest{
		VideoId:     up.GetVideoId(),
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
	}); err != nil {
		t.Fatalf("ApplyModerationResult APPROVED failed: %v", err)
	}
	if _, err := vodClient.CompleteUpload(context.Background(), &vodv1.CompleteUploadRequest{
		VideoId:  up.GetVideoId(),
		OwnerUid: "vod-owner-a",
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("READY re-complete code = %v, want InvalidArgument (err=%v)", status.Code(err), err)
	}

	// Empty owner_uid must be InvalidArgument.
	if _, err := vodClient.CompleteUpload(context.Background(), &vodv1.CompleteUploadRequest{
		VideoId: up.GetVideoId(),
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty owner CompleteUpload code = %v, want InvalidArgument (err=%v)", status.Code(err), err)
	}

	// BLOCKED videos must be rejected by playback.
	if _, err := vodClient.ApplyModerationResult(context.Background(), &vodv1.ApplyModerationResultRequest{
		VideoId:     up.GetVideoId(),
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED,
	}); err != nil {
		t.Fatalf("ApplyModerationResult REJECTED failed: %v", err)
	}
	if _, err := bffClient.GetVodPlayback(ctxA, &bffwebv1.GetVodPlaybackRequest{
		VideoId: up.GetVideoId(),
	}); err == nil {
		t.Fatalf("BLOCKED video playback must be rejected")
	}
}
