package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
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
	FindReadyBySHA256(ctx context.Context, sha256 string, sizeBytes int64) (*vodv1.VideoAsset, error)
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

// RawObjectInfo describes the stored raw object metadata used to verify
// single-shot direct uploads before completing an upload session.
type RawObjectInfo struct {
	SizeBytes int64
	ETag      string
}

// ObjectStatClient is an optional storage capability that fetches raw object
// metadata. MinioStorageSigner implements it so CompleteUpload can verify the
// uploaded object exists, is non-empty, and matches the declared size.
type ObjectStatClient interface {
	StatObject(ctx context.Context, rawObjectKey string) (RawObjectInfo, error)
}

// ErrRawObjectNotFound indicates the raw object does not exist in storage.
var ErrRawObjectNotFound = errors.New("vod: raw object not found")

// OptionalVideoSHAStore is an optional extension implemented by durable repos
// that can persist the upload request's SHA256 for instant-hit deduplication.
type OptionalVideoSHAStore interface {
	SetVideoSHA256(ctx context.Context, videoID, sha256 string) error
}

// OptionalVideoFingerprintStore is an optional extension implemented by durable
// repos that can persist both the client fingerprint and the declared file size
// used by instant-hit deduplication.
type OptionalVideoFingerprintStore interface {
	SetVideoFingerprint(ctx context.Context, videoID, sha256 string, sizeBytes int64) error
}

// OptionalVideoDeleter is an optional extension implemented by durable repos
// that can roll back an orphaned UPLOADING video when CreateUploadSession fails
// after CreateVideo. Implementations must never delete videos that already
// moved into transcoding or became playable.
type OptionalVideoDeleter interface {
	DeleteUploadingVideo(ctx context.Context, videoID string) error
}

// OptionalInFlightVideoFinder is an optional extension implemented by durable
// repos that can locate an in-flight TRANSCODING or AUDITING video belonging to
// the same owner with the same fingerprint and declared size, preventing
// duplicate uploads and double transcoding while a job is already running.
type OptionalInFlightVideoFinder interface {
	FindInFlightByOwnerSHA256(ctx context.Context, ownerUID, sha256 string, sizeBytes int64) (*vodv1.VideoAsset, error)
}

// UploadSessionGCStore is an optional extension implemented by durable repos
// that can purge expired, incomplete upload sessions.
type UploadSessionGCStore interface {
	CleanupExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error)
}

// HQUpgradeReleaseStore is an optional extension implemented by durable repos
// that can roll back or permanently disable a stuck HQ upgrade.
type HQUpgradeReleaseStore interface {
	ReleaseHQUpgrade(ctx context.Context, videoID string, permanent bool, reason string) (bool, error)
}

// StuckVideoReaperStore is an optional extension implemented by durable repos
// that can reconcile videos stuck in TRANSCODING or HQ_QUEUED states.
type StuckVideoReaperStore interface {
	ReapStuckTranscodingVideos(ctx context.Context, before time.Time) (int64, error)
	ReconcileStuckHQUpgrades(ctx context.Context, before time.Time) (int64, error)
}

// WorkflowClient triggers Temporal transcoding DAGs asynchronously.
type WorkflowClient interface {
	StartVodTranscodeDAG(ctx context.Context, videoID, rawObjectKey string, enableDRM bool) (workflowID string, err error)
}

// ModerationOutcome captures the moderation decision applied to a video.
type ModerationOutcome struct {
	Status      vodv1.VideoStatus
	AuditStatus commonv1.MediaAuditStatus
	Reason      string
}

const (
	// SampledFingerprintPrefix marks a sampled fingerprint computed from the
	// head/tail chunks of a large file.
	SampledFingerprintPrefix = "s1:"
	// FallbackFingerprintPrefix marks a weak metadata-only fallback fingerprint
	// that must never be used for instant-hit deduplication.
	FallbackFingerprintPrefix = "fb:"
)

// VodUsecase implements VOD domain logic decoupled from storage and media engines.
type VodUsecase struct {
	repo                    VodRepo
	signer                  StorageSigner
	workflow                WorkflowClient
	auditor                 moderation.ContentAuditor
	nowFn                   func() time.Time
	multipartStorage        MultipartStorageClient
	objectStat              ObjectStatClient
	multipartThresholdBytes int64
	multipartPartSizeBytes  int64
}

// NewVodUsecase constructs a VodUsecase.
func NewVodUsecase(repo VodRepo, signer StorageSigner, workflow WorkflowClient) *VodUsecase {
	uc := &VodUsecase{
		repo:                    repo,
		signer:                  signer,
		workflow:                workflow,
		nowFn:                   time.Now,
		multipartThresholdBytes: DefaultMultipartThresholdBytes,
		multipartPartSizeBytes:  DefaultMultipartPartSizeBytes,
	}
	if client, ok := signer.(MultipartStorageClient); ok && client != nil {
		uc.multipartStorage = client
	}
	if client, ok := signer.(ObjectStatClient); ok && client != nil {
		uc.objectStat = client
	}
	return uc
}

// WithObjectStatClient configures the optional raw object metadata client used
// by CompleteUpload to verify single-shot direct uploads.
func (uc *VodUsecase) WithObjectStatClient(client ObjectStatClient) *VodUsecase {
	if client != nil {
		uc.objectStat = client
	}
	return uc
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
	outcome, err := uc.SubmitForModerationWithResult(ctx, videoID, frameLabels, audioTranscript)
	if err != nil {
		return vodv1.VideoStatus_VIDEO_STATUS_UNSPECIFIED, err
	}
	return outcome.Status, nil
}

// SubmitForModerationWithResult performs the same fail-closed audit as
// SubmitForModeration and additionally reports the audit status and reason so
// RPC callers can surface the moderation conclusion.
func (uc *VodUsecase) SubmitForModerationWithResult(ctx context.Context, videoID string, frameLabels []string, audioTranscript string) (ModerationOutcome, error) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return ModerationOutcome{}, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if uc.auditor == nil {
		log.Printf("vod moderation warning: video %s fail-closed, content auditor is not configured", videoID)
		return ModerationOutcome{}, commonv1.ErrorErrorReasonUnspecified("content auditor is not configured")
	}
	result, err := uc.auditor.AuditMedia(ctx, moderation.MediaAuditInput{
		VideoID:         videoID,
		FrameLabels:     append([]string(nil), frameLabels...),
		AudioTranscript: audioTranscript,
	})
	if err != nil {
		log.Printf("vod moderation warning: video %s fail-closed, audit media failed: %v", videoID, err)
		return ModerationOutcome{}, commonv1.ErrorErrorReasonUnspecified("audit media: %v", err)
	}
	switch result.Status {
	case commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
		commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED:
	default:
		return ModerationOutcome{}, commonv1.ErrorErrorReasonUnspecified("unsupported audit status: %v", result.Status)
	}
	status, err := uc.ApplyModerationResult(ctx, &vodv1.ApplyModerationResultRequest{
		VideoId:     videoID,
		AuditStatus: result.Status,
		Reason:      result.Reason,
	})
	if err != nil {
		return ModerationOutcome{}, err
	}
	return ModerationOutcome{
		Status:      status,
		AuditStatus: result.Status,
		Reason:      result.Reason,
	}, nil
}

// CreateUploadSession handles instant-hit deduplication or issues presigned upload credentials.
func (uc *VodUsecase) CreateUploadSession(ctx context.Context, req *vodv1.CreateUploadSessionRequest) (*vodv1.CreateUploadSessionResponse, error) {
	if req.GetOwnerUid() == "" || req.GetTitle() == "" || req.GetFilename() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("owner_uid, title and filename are required")
	}
	sha256Value := strings.TrimSpace(req.GetSha256())
	if sha256Value != "" && !strings.HasPrefix(sha256Value, FallbackFingerprintPrefix) {
		if existing, err := uc.repo.FindReadyBySHA256(ctx, sha256Value, req.GetSizeBytes()); err == nil && existing != nil {
			return &vodv1.CreateUploadSessionResponse{
				VideoId:    existing.GetVideoId(),
				InstantHit: true,
			}, nil
		}
		if finder, ok := uc.repo.(OptionalInFlightVideoFinder); ok {
			if inFlight, err := finder.FindInFlightByOwnerSHA256(ctx, req.GetOwnerUid(), sha256Value, req.GetSizeBytes()); err == nil && inFlight != nil {
				return &vodv1.CreateUploadSessionResponse{
					VideoId:    inFlight.GetVideoId(),
					InstantHit: true,
					Resumed:    true,
				}, nil
			}
		}
	}

	nowFn := uc.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	plan := uc.detectUploadMode(req.GetSizeBytes())
	multipartClient, hasMultipart := uc.multipartStorageClient()
	if plan.Mode == UploadModeMultipart && hasMultipart {
		if store, ok := uc.multipartSessionStore(); ok && sha256Value != "" {
			resumed, err := store.FindResumableMultipartSession(
				ctx,
				req.GetOwnerUid(),
				sha256Value,
				req.GetSizeBytes(),
				now,
			)
			if err == nil && resumed != nil && resumed.UploadID != "" && resumed.RawObjectKey != "" {
				parts, listErr := multipartClient.ListParts(ctx, resumed.RawObjectKey, resumed.UploadID)
				if listErr == nil {
					return &vodv1.CreateUploadSessionResponse{
						VideoId:       resumed.VideoID,
						UploadMode:    UploadModeMultipart,
						UploadId:      resumed.UploadID,
						PartSizeBytes: resumed.PartSizeBytes,
						TotalParts:    resumed.TotalParts,
						Resumed:       true,
						UploadedParts: sortUploadedParts(parts),
						RawObjectKey:  resumed.RawObjectKey,
						ExpiresAtUnix: resumed.ExpiresAt.Unix(),
					}, nil
				}
				// The persisted uploadId is gone in MinIO: gracefully create a new
				// multipart session below instead of failing the request.
			}
		}

		videoID := "vid_" + randomHex(8)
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
		committed := false
		defer func() {
			if !committed {
				uc.rollbackOrphanUploadingVideo(ctx, videoID)
			}
		}()
		if err := uc.persistVideoFingerprint(ctx, videoID, sha256Value, req.GetSizeBytes()); err != nil {
			return nil, err
		}

		rawKey := defaultRawObjectKey(req.GetOwnerUid(), videoID, req.GetFilename())
		uploadID, err := multipartClient.CreateMultipartUpload(ctx, rawKey, detectUploadContentType(req.GetFilename()))
		if err != nil {
			return nil, err
		}
		expiresAt := now.Add(multipartUploadSessionTTL)
		record := MultipartSessionRecord{
			VideoID:       videoID,
			OwnerUID:      req.GetOwnerUid(),
			RawObjectKey:  rawKey,
			SizeBytes:     req.GetSizeBytes(),
			UploadMode:    UploadModeMultipart,
			UploadID:      uploadID,
			PartSizeBytes: plan.PartSizeBytes,
			TotalParts:    plan.TotalParts,
			SHA256:        sha256Value,
			Completed:     false,
			ExpiresAt:     expiresAt,
			CreatedAt:     now,
		}
		if store, ok := uc.multipartSessionStore(); ok {
			if err := store.SaveMultipartUploadSession(ctx, record); err != nil {
				uc.abortMultipartUploadBestEffort(ctx, multipartClient, rawKey, uploadID)
				return nil, err
			}
		} else if err := uc.repo.SaveUploadSession(ctx, videoID, req.GetOwnerUid(), rawKey, req.GetSizeBytes(), expiresAt); err != nil {
			uc.abortMultipartUploadBestEffort(ctx, multipartClient, rawKey, uploadID)
			return nil, err
		}
		committed = true
		return &vodv1.CreateUploadSessionResponse{
			VideoId:       videoID,
			UploadMode:    UploadModeMultipart,
			UploadId:      uploadID,
			PartSizeBytes: plan.PartSizeBytes,
			TotalParts:    plan.TotalParts,
			RawObjectKey:  rawKey,
			ExpiresAtUnix: expiresAt.Unix(),
		}, nil
	}

	videoID := "vid_" + randomHex(8)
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
	committed := false
	defer func() {
		if !committed {
			uc.rollbackOrphanUploadingVideo(ctx, videoID)
		}
	}()
	if err := uc.persistVideoFingerprint(ctx, videoID, sha256Value, req.GetSizeBytes()); err != nil {
		return nil, err
	}

	presign, err := uc.signer.PresignUpload(ctx, req.GetOwnerUid(), videoID, req.GetFilename(), req.GetSizeBytes())
	if err != nil {
		return nil, err
	}
	if err := uc.repo.SaveUploadSession(ctx, videoID, req.GetOwnerUid(), presign.RawObjectKey, req.GetSizeBytes(), time.Unix(presign.ExpiresAtUnix, 0)); err != nil {
		return nil, err
	}

	committed = true
	return &vodv1.CreateUploadSessionResponse{
		VideoId:       videoID,
		InstantHit:    false,
		UploadMode:    UploadModeSingle,
		UploadUrl:     presign.UploadURL,
		TusEndpoint:   presign.TusEndpoint,
		RawObjectKey:  presign.RawObjectKey,
		ExpiresAtUnix: presign.ExpiresAtUnix,
	}, nil
}

// rollbackOrphanUploadingVideo best-effort deletes a video record that was
// created during CreateUploadSession but never received a usable upload
// session. Repos that do not implement OptionalVideoDeleter are left untouched.
func (uc *VodUsecase) rollbackOrphanUploadingVideo(ctx context.Context, videoID string) {
	if uc == nil || uc.repo == nil || strings.TrimSpace(videoID) == "" {
		return
	}
	deleter, ok := uc.repo.(OptionalVideoDeleter)
	if !ok || deleter == nil {
		return
	}
	cleanupCtx := context.Background()
	if ctx != nil {
		cleanupCtx = context.WithoutCancel(ctx)
	}
	cleanupCtx, cancel := context.WithTimeout(cleanupCtx, 10*time.Second)
	defer cancel()
	if err := deleter.DeleteUploadingVideo(cleanupCtx, videoID); err != nil {
		log.Printf("vod upload session rollback warning: delete orphan UPLOADING video %s failed: %v", videoID, err)
	}
}

// abortMultipartUploadBestEffort cleans up in-flight S3/MinIO multipart parts
// when session persistence fails after CreateMultipartUpload succeeded.
func (uc *VodUsecase) abortMultipartUploadBestEffort(ctx context.Context, client MultipartStorageClient, rawObjectKey, uploadID string) {
	if client == nil || strings.TrimSpace(rawObjectKey) == "" || strings.TrimSpace(uploadID) == "" {
		return
	}
	cleanupCtx := context.Background()
	if ctx != nil {
		cleanupCtx = context.WithoutCancel(ctx)
	}
	cleanupCtx, cancel := context.WithTimeout(cleanupCtx, 10*time.Second)
	defer cancel()
	if err := client.AbortMultipartUpload(cleanupCtx, rawObjectKey, uploadID); err != nil {
		log.Printf("vod upload session rollback warning: abort multipart upload %s (%s) failed: %v", rawObjectKey, uploadID, err)
	}
}

func (uc *VodUsecase) persistVideoFingerprint(ctx context.Context, videoID, sha256Value string, sizeBytes int64) error {
	if store, ok := uc.repo.(OptionalVideoFingerprintStore); ok {
		return store.SetVideoFingerprint(ctx, videoID, sha256Value, sizeBytes)
	}
	if sha256Value != "" {
		if shaStore, ok := uc.repo.(OptionalVideoSHAStore); ok {
			return shaStore.SetVideoSHA256(ctx, videoID, sha256Value)
		}
	}
	return nil
}

// CompleteUpload marks the upload finished and starts the Temporal transcode DAG.
func (uc *VodUsecase) CompleteUpload(ctx context.Context, req *vodv1.CompleteUploadRequest) (*vodv1.CompleteUploadResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and raw_object_key are required")
	}
	ownerUID := strings.TrimSpace(req.GetOwnerUid())
	if ownerUID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("owner_uid is required")
	}
	asset, err := uc.repo.GetVideo(ctx, videoID)
	if err != nil {
		return nil, err
	}
	if err := validateOwnerUID(asset.GetOwnerUid(), ownerUID); err != nil {
		return nil, err
	}
	if asset.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video is not in UPLOADING state")
	}

	var session *MultipartSessionRecord
	if store, ok := uc.multipartSessionStore(); ok {
		if rec, getErr := store.GetUploadSession(ctx, videoID); getErr == nil {
			session = rec
		} else if !commonv1.IsErrorReasonVideoNotFound(getErr) {
			return nil, getErr
		}
	}
	isMultipart := strings.TrimSpace(req.GetUploadId()) != "" ||
		(session != nil && session.UploadMode == UploadModeMultipart)

	if !isMultipart {
		rawKey := strings.TrimSpace(req.GetRawObjectKey())
		if session != nil && strings.TrimSpace(session.RawObjectKey) != "" {
			rawKey = strings.TrimSpace(session.RawObjectKey)
		} else {
			if rawKey == "" {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and raw_object_key are required")
			}
			if !strings.HasPrefix(rawKey, "raw/"+ownerUID+"/") {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("raw_object_key must be under raw/%s/", ownerUID)
			}
		}
		if uc.objectStat != nil {
			info, err := uc.objectStat.StatObject(ctx, rawKey)
			if err != nil {
				if errors.Is(err, ErrRawObjectNotFound) {
					return nil, commonv1.ErrorErrorReasonInvalidArgument("raw object not found in storage: %s", rawKey)
				}
				return nil, err
			}
			if info.SizeBytes <= 0 {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("raw object is empty: %s", rawKey)
			}
			if session != nil && session.SizeBytes > 0 && info.SizeBytes != session.SizeBytes {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("raw object size mismatch: expected %d bytes, got %d bytes", session.SizeBytes, info.SizeBytes)
			}
		}
		if err := uc.repo.MarkUploadCompleted(ctx, videoID); err != nil {
			return nil, err
		}
		wfID, err := uc.workflow.StartVodTranscodeDAG(ctx, videoID, rawKey, asset.GetDrmEnabled())
		if err != nil {
			return nil, err
		}
		return &vodv1.CompleteUploadResponse{
			WorkflowId: wfID,
			Status:     vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
		}, nil
	}

	client, ok := uc.multipartStorageClient()
	if !ok {
		return nil, commonv1.ErrorErrorReasonUnspecified("multipart storage is not configured")
	}
	uploadID := strings.TrimSpace(req.GetUploadId())
	rawKey := strings.TrimSpace(req.GetRawObjectKey())
	rawKeyFromSession := false
	var totalParts int32
	if session != nil && session.UploadMode == UploadModeMultipart && session.UploadID != "" {
		if uploadID == "" {
			uploadID = session.UploadID
		} else if uploadID != session.UploadID {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("upload_id does not match upload session")
		}
		if session.RawObjectKey != "" {
			rawKey = session.RawObjectKey
			rawKeyFromSession = true
		}
		totalParts = session.TotalParts
	} else if session != nil && rawKey == "" {
		rawKey = session.RawObjectKey
		rawKeyFromSession = true
	}
	if uploadID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload_id is required")
	}
	if rawKey == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and raw_object_key are required")
	}
	if !rawKeyFromSession && !strings.HasPrefix(rawKey, "raw/"+ownerUID+"/") {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("raw_object_key must be under raw/%s/", ownerUID)
	}
	if session != nil && session.Completed {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload session already completed")
	}

	requestParts := req.GetParts()
	needListParts := len(requestParts) == 0
	if !needListParts {
		for _, part := range requestParts {
			if part == nil || strings.TrimSpace(part.GetEtag()) == "" {
				needListParts = true
				break
			}
		}
	}
	var authoritative []*vodv1.UploadedPart
	if needListParts {
		authoritative, err = client.ListParts(ctx, rawKey, uploadID)
		if err != nil {
			return nil, err
		}
	}
	parts, err := mergeMultipartParts(requestParts, authoritative, totalParts)
	if err != nil {
		return nil, err
	}
	if _, err := client.CompleteMultipartUpload(ctx, rawKey, uploadID, parts); err != nil {
		return nil, err
	}

	if err := uc.repo.MarkUploadCompleted(ctx, videoID); err != nil {
		return nil, err
	}
	wfID, err := uc.workflow.StartVodTranscodeDAG(ctx, videoID, rawKey, asset.GetDrmEnabled())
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

// ReleaseHQUpgrade rolls back an HQ_QUEUED video to FAST_ONLY, or permanently
// marks it HQ-unavailable when permanent is true (for example when the raw
// object has expired). It never changes the video's playback status.
func (uc *VodUsecase) ReleaseHQUpgrade(ctx context.Context, req *vodv1.ReleaseHQUpgradeRequest) (bool, error) {
	if uc == nil || uc.repo == nil {
		return false, commonv1.ErrorErrorReasonUnspecified("vod repository is not configured")
	}
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return false, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	store, ok := uc.repo.(HQUpgradeReleaseStore)
	if !ok {
		return false, commonv1.ErrorErrorReasonUnspecified("hq upgrade release is not supported by the repository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	released, err := store.ReleaseHQUpgrade(ctx, videoID, req.GetPermanent(), req.GetReason())
	if err != nil {
		return false, err
	}
	if released {
		log.Printf("vod audit: release hq upgrade video=%s permanent=%v reason=%q", videoID, req.GetPermanent(), req.GetReason())
	}
	return released, nil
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

// ReapStuckTranscodingVideos marks videos stuck in TRANSCODING before the
// cutoff as FAILED. It is a no-op when the repository does not support reaping.
func (uc *VodUsecase) ReapStuckTranscodingVideos(ctx context.Context, before time.Time) (int64, error) {
	if uc == nil || uc.repo == nil {
		return 0, nil
	}
	store, ok := uc.repo.(StuckVideoReaperStore)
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
	reaped, err := store.ReapStuckTranscodingVideos(ctx, before)
	if err != nil {
		return 0, err
	}
	if reaped > 0 {
		log.Printf("vod audit: reaped %d stuck TRANSCODING video(s) as FAILED (before %s)", reaped, before.UTC().Format(time.RFC3339))
	}
	return reaped, nil
}

// ReconcileStuckHQUpgrades rolls back videos stuck in HQ_QUEUED before the
// cutoff to FAST_ONLY. It is a no-op when the repository lacks support.
func (uc *VodUsecase) ReconcileStuckHQUpgrades(ctx context.Context, before time.Time) (int64, error) {
	if uc == nil || uc.repo == nil {
		return 0, nil
	}
	store, ok := uc.repo.(StuckVideoReaperStore)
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
	reconciled, err := store.ReconcileStuckHQUpgrades(ctx, before)
	if err != nil {
		return 0, err
	}
	if reconciled > 0 {
		log.Printf("vod audit: reconciled %d stuck HQ_QUEUED video(s) back to FAST_ONLY (before %s)", reconciled, before.UTC().Format(time.RFC3339))
	}
	return reconciled, nil
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
