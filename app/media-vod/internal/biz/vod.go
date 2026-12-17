package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/pkg/moderation"
)

// UploadPresign describes direct-to-object-storage upload credentials.
type UploadPresign struct {
	UploadURL     string
	TusEndpoint   string
	RawObjectKey  string
	ExpiresAtUnix int64
}

// VodRepo abstracts metadata persistence for the vod schema.
type VodRepo interface {
	FindReadyBySHA256(ctx context.Context, sha256 string) (*vodv1.VideoAsset, error)
	CreateVideo(ctx context.Context, asset *vodv1.VideoAsset) error
	GetVideo(ctx context.Context, videoID string) (*vodv1.VideoAsset, error)
	ListVideos(ctx context.Context, ownerUID string, onlyReady bool, page, pageSize int32) ([]*vodv1.VideoAsset, int64, error)
	SaveUploadSession(ctx context.Context, videoID, ownerUID, rawKey string, sizeBytes int64, expiresAt time.Time) error
	MarkUploadCompleted(ctx context.Context, videoID string) error
	UpdateTranscodeResult(ctx context.Context, req *vodv1.UpdateTranscodeResultRequest) (*vodv1.VideoAsset, error)
	UpdateAuditStatus(ctx context.Context, videoID string, audit commonv1.MediaAuditStatus, status vodv1.VideoStatus) error
}

// StorageSigner generates browser direct-upload URLs (OSS STS / MinIO presign / tusd).
type StorageSigner interface {
	PresignUpload(ctx context.Context, ownerUID, videoID, filename string, sizeBytes int64) (UploadPresign, error)
}

// OptionalVideoSHAStore is an optional extension implemented by durable repos
// that can persist the upload request's SHA256 for instant-hit deduplication.
type OptionalVideoSHAStore interface {
	SetVideoSHA256(ctx context.Context, videoID, sha256 string) error
}

// UploadSessionGCStore is an optional extension implemented by durable repos
// that can purge expired, incomplete upload sessions.
type UploadSessionGCStore interface {
	CleanupExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error)
}

// WorkflowClient triggers Temporal transcoding DAGs asynchronously.
type WorkflowClient interface {
	StartVodTranscodeDAG(ctx context.Context, videoID, rawObjectKey string, enableDRM bool) (workflowID string, err error)
}

// VodUsecase implements VOD domain logic decoupled from storage and media engines.
type VodUsecase struct {
	repo     VodRepo
	signer   StorageSigner
	workflow WorkflowClient
	auditor  moderation.ContentAuditor
	nowFn    func() time.Time
}

// NewVodUsecase constructs a VodUsecase.
func NewVodUsecase(repo VodRepo, signer StorageSigner, workflow WorkflowClient) *VodUsecase {
	return &VodUsecase{
		repo:     repo,
		signer:   signer,
		workflow: workflow,
		nowFn:    time.Now,
	}
}

// WithContentAuditor configures the optional media content auditor used by
// SubmitForModeration.
func (uc *VodUsecase) WithContentAuditor(auditor moderation.ContentAuditor) *VodUsecase {
	if auditor != nil {
		uc.auditor = auditor
	}
	return uc
}

// SubmitForModeration audits sampled video frame labels and the audio ASR
// transcript, then applies the aggregated decision: only APPROVED videos move
// to READY, while REJECTED videos are set to BLOCKED.
func (uc *VodUsecase) SubmitForModeration(ctx context.Context, videoID string, frameLabels []string, audioTranscript string) (vodv1.VideoStatus, error) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if uc.auditor == nil {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, commonv1.ErrorErrorReasonUnspecified("content auditor is not configured")
	}
	result, err := uc.auditor.AuditMedia(ctx, moderation.MediaAuditInput{
		VideoID:         videoID,
		FrameLabels:     append([]string(nil), frameLabels...),
		AudioTranscript: audioTranscript,
	})
	if err != nil {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, commonv1.ErrorErrorReasonUnspecified("audit media: %v", err)
	}
	switch result.Status {
	case commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
		commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED:
	default:
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, commonv1.ErrorErrorReasonUnspecified("unsupported audit status: %v", result.Status)
	}
	return uc.ApplyModerationResult(ctx, &vodv1.ApplyModerationResultRequest{
		VideoId:     videoID,
		AuditStatus: result.Status,
		Reason:      result.Reason,
	})
}

// CreateUploadSession handles instant-hit deduplication or issues presigned upload credentials.
func (uc *VodUsecase) CreateUploadSession(ctx context.Context, req *vodv1.CreateUploadSessionRequest) (*vodv1.CreateUploadSessionResponse, error) {
	if req.GetOwnerUid() == "" || req.GetTitle() == "" || req.GetFilename() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("owner_uid, title and filename are required")
	}
	if req.GetSha256() != "" {
		if existing, err := uc.repo.FindReadyBySHA256(ctx, req.GetSha256()); err == nil && existing != nil {
			return &vodv1.CreateUploadSessionResponse{
				VideoId:    existing.GetVideoId(),
				InstantHit: true,
			}, nil
		}
	}

	videoID := "vid_" + randomHex(8)
	now := uc.nowFn()
	asset := &vodv1.VideoAsset{
		VideoId:       videoID,
		OwnerUid:      req.GetOwnerUid(),
		Title:         req.GetTitle(),
		Status:        vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		AuditStatus:   commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
		DrmEnabled:    req.GetEnableDrm(),
		CreatedAtUnix: now.Unix(),
	}
	if err := uc.repo.CreateVideo(ctx, asset); err != nil {
		return nil, err
	}
	if shaStore, ok := uc.repo.(OptionalVideoSHAStore); ok && req.GetSha256() != "" {
		if err := shaStore.SetVideoSHA256(ctx, videoID, req.GetSha256()); err != nil {
			return nil, err
		}
	}

	presign, err := uc.signer.PresignUpload(ctx, req.GetOwnerUid(), videoID, req.GetFilename(), req.GetSizeBytes())
	if err != nil {
		return nil, err
	}
	if err := uc.repo.SaveUploadSession(ctx, videoID, req.GetOwnerUid(), presign.RawObjectKey, req.GetSizeBytes(), time.Unix(presign.ExpiresAtUnix, 0)); err != nil {
		return nil, err
	}

	return &vodv1.CreateUploadSessionResponse{
		VideoId:       videoID,
		InstantHit:    false,
		UploadUrl:     presign.UploadURL,
		TusEndpoint:   presign.TusEndpoint,
		RawObjectKey:  presign.RawObjectKey,
		ExpiresAtUnix: presign.ExpiresAtUnix,
	}, nil
}

// CompleteUpload marks the upload finished and starts the Temporal transcode DAG.
func (uc *VodUsecase) CompleteUpload(ctx context.Context, req *vodv1.CompleteUploadRequest) (*vodv1.CompleteUploadResponse, error) {
	if req.GetVideoId() == "" || req.GetRawObjectKey() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and raw_object_key are required")
	}
	asset, err := uc.repo.GetVideo(ctx, req.GetVideoId())
	if err != nil {
		return nil, err
	}
	if err := uc.repo.MarkUploadCompleted(ctx, req.GetVideoId()); err != nil {
		return nil, err
	}
	wfID, err := uc.workflow.StartVodTranscodeDAG(ctx, req.GetVideoId(), req.GetRawObjectKey(), asset.GetDrmEnabled())
	if err != nil {
		return nil, err
	}
	return &vodv1.CompleteUploadResponse{
		WorkflowId: wfID,
		Status:     vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
	}, nil
}

// GetVideo retrieves a video asset by ID.
func (uc *VodUsecase) GetVideo(ctx context.Context, videoID string) (*vodv1.VideoAsset, error) {
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	return uc.repo.GetVideo(ctx, videoID)
}

// ListVideos returns paginated videos.
func (uc *VodUsecase) ListVideos(ctx context.Context, req *vodv1.ListVideosRequest) (*vodv1.ListVideosResponse, error) {
	page := int32(1)
	pageSize := int32(20)
	if req.GetPage() != nil {
		if req.GetPage().GetPage() > 0 {
			page = req.GetPage().GetPage()
		}
		if req.GetPage().GetPageSize() > 0 && req.GetPage().GetPageSize() <= 100 {
			pageSize = req.GetPage().GetPageSize()
		}
	}
	items, total, err := uc.repo.ListVideos(ctx, req.GetOwnerUid(), req.GetOnlyReady(), page, pageSize)
	if err != nil {
		return nil, err
	}
	return &vodv1.ListVideosResponse{
		Videos: items,
		Page: &commonv1.PageResponse{
			Page:     page,
			PageSize: pageSize,
			Total:    total,
		},
	}, nil
}

// UpdateTranscodeResult transitions video status upon transcode completion.
func (uc *VodUsecase) UpdateTranscodeResult(ctx context.Context, req *vodv1.UpdateTranscodeResultRequest) (vodv1.VideoStatus, error) {
	if req.GetVideoId() == "" {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	updated, err := uc.repo.UpdateTranscodeResult(ctx, req)
	if err != nil {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, err
	}
	return updated.GetStatus(), nil
}

// ApplyModerationResult promotes approved videos to READY or blocks rejected ones.
func (uc *VodUsecase) ApplyModerationResult(ctx context.Context, req *vodv1.ApplyModerationResultRequest) (vodv1.VideoStatus, error) {
	if req.GetVideoId() == "" {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	var nextStatus vodv1.VideoStatus
	switch req.GetAuditStatus() {
	case commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED:
		nextStatus = vodv1.VideoStatus_VIDEO_STATUS_READY
	case commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED:
		nextStatus = vodv1.VideoStatus_VIDEO_STATUS_BLOCKED
	default:
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, commonv1.ErrorErrorReasonInvalidArgument("unsupported audit_status: %v", req.GetAuditStatus())
	}
	if err := uc.repo.UpdateAuditStatus(ctx, req.GetVideoId(), req.GetAuditStatus(), nextStatus); err != nil {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, err
	}
	return nextStatus, nil
}

// CleanupExpiredUploadSessions purges expired upload sessions whose videos are
// still in the initial UPLOADING state. It is idempotent and safely returns
// (0, nil) when the underlying repo does not implement UploadSessionGCStore.
func (uc *VodUsecase) CleanupExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error) {
	if uc == nil || uc.repo == nil {
		return 0, nil
	}
	store, ok := uc.repo.(UploadSessionGCStore)
	if !ok {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if before.IsZero() {
		nowFn := uc.nowFn
		if nowFn == nil {
			nowFn = time.Now
		}
		before = nowFn()
	}
	return store.CleanupExpiredUploadSessions(ctx, before)
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
