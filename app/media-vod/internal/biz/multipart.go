package biz

import (
	"context"
	"fmt"
	"mime"
	"path/filepath"
	"sort"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

const (
	// UploadModeSingle routes small files through a direct single PUT upload.
	UploadModeSingle = "single"
	// UploadModeMultipart routes large files through S3/MinIO multipart upload.
	UploadModeMultipart = "multipart"

	// DefaultMultipartThresholdBytes is the default size threshold (16 MiB)
	// above which uploads switch from single PUT to multipart upload.
	DefaultMultipartThresholdBytes int64 = 16 << 20
	// DefaultMultipartPartSizeBytes is the default multipart part size (8 MiB).
	DefaultMultipartPartSizeBytes int64 = 8 << 20
	// MinS3MultipartPartSizeBytes is the S3 specification minimum part size (5 MiB),
	// except for the final part.
	MinS3MultipartPartSizeBytes int64 = 5 << 20
	// MaxS3MultipartParts is the S3 specification maximum number of parts.
	MaxS3MultipartParts = 10000

	multipartPartAlignBytes   int64 = 1 << 20
	multipartUploadSessionTTL       = 24 * time.Hour
	multipartUploadPartURLTTL       = 15 * time.Minute
	maxSignPartsPerRequest          = 100
)

// MultipartPlan describes the upload mode and part layout selected for a file.
type MultipartPlan struct {
	Mode          string
	PartSizeBytes int64
	TotalParts    int32
}

// PlanMultipartUpload selects single vs multipart upload and computes a part
// layout that stays within the S3 10,000-part limit.
func PlanMultipartUpload(sizeBytes, thresholdBytes, preferredPartSize int64) MultipartPlan {
	if thresholdBytes <= 0 {
		thresholdBytes = DefaultMultipartThresholdBytes
	}
	if preferredPartSize <= 0 {
		preferredPartSize = DefaultMultipartPartSizeBytes
	}
	if preferredPartSize < MinS3MultipartPartSizeBytes {
		preferredPartSize = MinS3MultipartPartSizeBytes
	}
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	if sizeBytes < thresholdBytes {
		return MultipartPlan{Mode: UploadModeSingle}
	}

	partSize := preferredPartSize
	totalParts := ceilDivInt64(sizeBytes, partSize)
	if totalParts < 1 {
		totalParts = 1
	}
	if totalParts > MaxS3MultipartParts {
		minPartSize := ceilDivInt64(sizeBytes, MaxS3MultipartParts)
		if minPartSize > partSize {
			partSize = minPartSize
		}
		partSize = alignUpInt64(partSize, multipartPartAlignBytes)
		totalParts = ceilDivInt64(sizeBytes, partSize)
		for totalParts > MaxS3MultipartParts {
			partSize = alignUpInt64(partSize+multipartPartAlignBytes, multipartPartAlignBytes)
			totalParts = ceilDivInt64(sizeBytes, partSize)
		}
	}
	return MultipartPlan{
		Mode:          UploadModeMultipart,
		PartSizeBytes: partSize,
		TotalParts:    int32(totalParts),
	}
}

func ceilDivInt64(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	q := a / b
	if a%b != 0 {
		q++
	}
	return q
}

func alignUpInt64(v, align int64) int64 {
	if align <= 1 || v <= 0 {
		return v
	}
	rem := v % align
	if rem == 0 {
		return v
	}
	return v + (align - rem)
}

// MultipartStorageClient is an optional extension implemented by storage
// signers that support S3/MinIO native multipart uploads.
type MultipartStorageClient interface {
	CreateMultipartUpload(ctx context.Context, rawObjectKey, contentType string) (string, error)
	PresignUploadPart(ctx context.Context, rawObjectKey, uploadID string, partNumber int32, ttl time.Duration) (string, int64, error)
	ListParts(ctx context.Context, rawObjectKey, uploadID string) ([]*vodv1.UploadedPart, error)
	CompleteMultipartUpload(ctx context.Context, rawObjectKey, uploadID string, parts []*vodv1.UploadedPart) (string, error)
	AbortMultipartUpload(ctx context.Context, rawObjectKey, uploadID string) error
}

// MultipartSessionRecord is the persisted state of a multipart upload session.
type MultipartSessionRecord struct {
	SessionID     string
	VideoID       string
	OwnerUID      string
	RawObjectKey  string
	SizeBytes     int64
	UploadMode    string
	UploadID      string
	PartSizeBytes int64
	TotalParts    int32
	SHA256        string
	Completed     bool
	ExpiresAt     time.Time
	CreatedAt     time.Time
}

// MultipartSessionStore is an optional extension implemented by repos that
// persist multipart upload sessions for cross-refresh resume and cleanup.
type MultipartSessionStore interface {
	SaveMultipartUploadSession(ctx context.Context, rec MultipartSessionRecord) error
	GetUploadSession(ctx context.Context, videoID string) (*MultipartSessionRecord, error)
	FindResumableMultipartSession(ctx context.Context, ownerUID, sha256 string, sizeBytes int64, now time.Time) (*MultipartSessionRecord, error)
	AbortUploadSession(ctx context.Context, videoID string) error
}

// WithMultipartStorage configures an explicit multipart storage client.
func (uc *VodUsecase) WithMultipartStorage(client MultipartStorageClient) *VodUsecase {
	if uc != nil && client != nil {
		uc.multipartStorage = client
	}
	return uc
}

// WithMultipartConfig overrides the multipart upload threshold and part size.
func (uc *VodUsecase) WithMultipartConfig(thresholdBytes, partSizeBytes int64) *VodUsecase {
	if uc == nil {
		return uc
	}
	if thresholdBytes > 0 {
		uc.multipartThresholdBytes = thresholdBytes
	}
	if partSizeBytes > 0 {
		uc.multipartPartSizeBytes = partSizeBytes
	}
	return uc
}

func (uc *VodUsecase) multipartStorageClient() (MultipartStorageClient, bool) {
	if uc == nil {
		return nil, false
	}
	if uc.multipartStorage != nil {
		return uc.multipartStorage, true
	}
	if client, ok := uc.signer.(MultipartStorageClient); ok && client != nil {
		return client, true
	}
	return nil, false
}

func (uc *VodUsecase) multipartSessionStore() (MultipartSessionStore, bool) {
	if uc == nil || uc.repo == nil {
		return nil, false
	}
	store, ok := uc.repo.(MultipartSessionStore)
	if !ok || store == nil {
		return nil, false
	}
	return store, true
}

func (uc *VodUsecase) detectUploadMode(sizeBytes int64) MultipartPlan {
	return PlanMultipartUpload(sizeBytes, uc.multipartThresholdBytes, uc.multipartPartSizeBytes)
}

func detectUploadContentType(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".m3u8":
		return "application/vnd.apple.mpegurl"
	case ".m4s":
		return "video/iso.segment"
	case ".ts":
		return "video/mp2t"
	case ".mp4":
		return "video/mp4"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	default:
		if ct := mime.TypeByExtension(filepath.Ext(filename)); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}

func defaultRawObjectKey(ownerUID, videoID, filename string) string {
	return fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, filepath.Ext(filename))
}

func sortUploadedParts(parts []*vodv1.UploadedPart) []*vodv1.UploadedPart {
	out := make([]*vodv1.UploadedPart, 0, len(parts))
	for _, p := range parts {
		if p == nil {
			continue
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].GetPartNumber() < out[j].GetPartNumber()
	})
	return out
}

func normalizePartETag(etag string) string {
	etag = strings.TrimSpace(etag)
	etag = strings.Trim(etag, `"`)
	if etag == "" {
		return ""
	}
	return `"` + etag + `"`
}

// mergeMultipartParts merges client-reported parts with the authoritative
// MinIO ListParts result, fills missing ETags, validates full coverage of
// 1..totalParts, sorts by part number and normalizes ETags.
func mergeMultipartParts(requestParts, authoritative []*vodv1.UploadedPart, totalParts int32) ([]*vodv1.UploadedPart, error) {
	byNumber := make(map[int32]*vodv1.UploadedPart, len(authoritative)+len(requestParts))
	for _, part := range authoritative {
		if part == nil {
			continue
		}
		number := part.GetPartNumber()
		if number <= 0 {
			continue
		}
		byNumber[number] = &vodv1.UploadedPart{
			PartNumber: number,
			Etag:       normalizePartETag(part.GetEtag()),
			SizeBytes:  part.GetSizeBytes(),
		}
	}
	for _, part := range requestParts {
		if part == nil {
			continue
		}
		number := part.GetPartNumber()
		if number <= 0 {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("invalid part_number %d", number)
		}
		if totalParts > 0 && number > totalParts {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("part_number %d exceeds total_parts %d", number, totalParts)
		}
		existing := byNumber[number]
		etag := ""
		if existing != nil {
			// ListParts is authoritative; prefer its ETag when available.
			etag = existing.Etag
		}
		if etag == "" {
			etag = normalizePartETag(part.GetEtag())
		}
		if etag == "" {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("part %d is missing etag", number)
		}
		sizeBytes := part.GetSizeBytes()
		if existing != nil && existing.SizeBytes > 0 {
			sizeBytes = existing.SizeBytes
		}
		byNumber[number] = &vodv1.UploadedPart{
			PartNumber: number,
			Etag:       etag,
			SizeBytes:  sizeBytes,
		}
	}
	if totalParts > 0 {
		sorted := make([]*vodv1.UploadedPart, 0, totalParts)
		for number := int32(1); number <= totalParts; number++ {
			part, ok := byNumber[number]
			if !ok || part.GetEtag() == "" {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("multipart upload is missing part %d of %d", number, totalParts)
			}
			sorted = append(sorted, part)
		}
		for number := range byNumber {
			if number < 1 || number > totalParts {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("part_number %d out of range [1,%d]", number, totalParts)
			}
		}
		return sorted, nil
	}
	if len(byNumber) == 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload parts are required")
	}
	sorted := make([]*vodv1.UploadedPart, 0, len(byNumber))
	for _, part := range byNumber {
		if part.GetEtag() == "" {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("part %d is missing etag", part.GetPartNumber())
		}
		sorted = append(sorted, part)
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].GetPartNumber() < sorted[j].GetPartNumber()
	})
	for i, part := range sorted {
		if part.GetPartNumber() != int32(i+1) {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("multipart upload is missing part %d", i+1)
		}
	}
	return sorted, nil
}

// SignUploadParts issues short-lived presigned UploadPart URLs in batches.
func (uc *VodUsecase) SignUploadParts(ctx context.Context, req *vodv1.SignUploadPartsRequest) (*vodv1.SignUploadPartsResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	uploadID := strings.TrimSpace(req.GetUploadId())
	ownerUID := strings.TrimSpace(req.GetOwnerUid())
	if videoID == "" || uploadID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and upload_id are required")
	}
	if ownerUID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("owner_uid is required")
	}
	requested := req.GetPartNumbers()
	if len(requested) == 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("part_numbers is required")
	}
	store, ok := uc.multipartSessionStore()
	if !ok {
		return nil, commonv1.ErrorErrorReasonUnspecified("multipart session store is not configured")
	}
	session, err := store.GetUploadSession(ctx, videoID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("upload session %s not found", videoID)
	}
	if err := validateOwnerUID(session.OwnerUID, ownerUID); err != nil {
		return nil, err
	}
	if session.Completed {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload session already completed")
	}
	if session.UploadMode != UploadModeMultipart || session.UploadID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload session is not multipart")
	}
	if session.UploadID != uploadID {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload_id does not match upload session")
	}
	if session.TotalParts <= 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload session has invalid total_parts")
	}
	seen := make(map[int32]struct{}, len(requested))
	unique := make([]int32, 0, len(requested))
	for _, number := range requested {
		if number <= 0 || number > session.TotalParts {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("part_number %d out of range [1,%d]", number, session.TotalParts)
		}
		if _, dup := seen[number]; dup {
			continue
		}
		seen[number] = struct{}{}
		unique = append(unique, number)
	}
	if len(unique) > maxSignPartsPerRequest {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("too many part_numbers: max %d", maxSignPartsPerRequest)
	}
	sort.Slice(unique, func(i, j int) bool { return unique[i] < unique[j] })

	client, ok := uc.multipartStorageClient()
	if !ok {
		return nil, commonv1.ErrorErrorReasonUnspecified("multipart storage is not configured")
	}
	parts := make([]*vodv1.SignedUploadPart, 0, len(unique))
	for _, number := range unique {
		uploadURL, expiresAt, err := client.PresignUploadPart(ctx, session.RawObjectKey, session.UploadID, number, multipartUploadPartURLTTL)
		if err != nil {
			return nil, err
		}
		parts = append(parts, &vodv1.SignedUploadPart{
			PartNumber:    number,
			UploadUrl:     uploadURL,
			ExpiresAtUnix: expiresAt,
		})
	}
	return &vodv1.SignUploadPartsResponse{
		VideoId:  videoID,
		UploadId: session.UploadID,
		Parts:    parts,
	}, nil
}

// ListUploadParts returns the authoritative parts already stored in MinIO.
func (uc *VodUsecase) ListUploadParts(ctx context.Context, req *vodv1.ListUploadPartsRequest) (*vodv1.ListUploadPartsResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	uploadID := strings.TrimSpace(req.GetUploadId())
	ownerUID := strings.TrimSpace(req.GetOwnerUid())
	if videoID == "" || uploadID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and upload_id are required")
	}
	if ownerUID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("owner_uid is required")
	}
	store, ok := uc.multipartSessionStore()
	if !ok {
		return nil, commonv1.ErrorErrorReasonUnspecified("multipart session store is not configured")
	}
	session, err := store.GetUploadSession(ctx, videoID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("upload session %s not found", videoID)
	}
	if err := validateOwnerUID(session.OwnerUID, ownerUID); err != nil {
		return nil, err
	}
	if session.Completed {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload session already completed")
	}
	if session.UploadMode != UploadModeMultipart || session.UploadID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload session is not multipart")
	}
	if session.UploadID != uploadID {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("upload_id does not match upload session")
	}
	client, ok := uc.multipartStorageClient()
	if !ok {
		return nil, commonv1.ErrorErrorReasonUnspecified("multipart storage is not configured")
	}
	parts, err := client.ListParts(ctx, session.RawObjectKey, session.UploadID)
	if err != nil {
		return nil, err
	}
	return &vodv1.ListUploadPartsResponse{
		VideoId:       videoID,
		UploadId:      session.UploadID,
		PartSizeBytes: session.PartSizeBytes,
		TotalParts:    session.TotalParts,
		Parts:         sortUploadedParts(parts),
	}, nil
}

// AbortUpload aborts an in-flight multipart upload and cleans up its session.
func (uc *VodUsecase) AbortUpload(ctx context.Context, req *vodv1.AbortUploadRequest) (*vodv1.AbortUploadResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	uploadID := strings.TrimSpace(req.GetUploadId())
	ownerUID := strings.TrimSpace(req.GetOwnerUid())
	if videoID == "" || uploadID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and upload_id are required")
	}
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
	store, hasStore := uc.multipartSessionStore()
	var session *MultipartSessionRecord
	if hasStore {
		rec, getErr := store.GetUploadSession(ctx, videoID)
		if getErr == nil {
			session = rec
		} else if !commonv1.IsErrorReasonVideoNotFound(getErr) {
			return nil, getErr
		}
	}
	if session != nil {
		if err := validateOwnerUID(session.OwnerUID, ownerUID); err != nil {
			return nil, err
		}
		if session.UploadMode != UploadModeMultipart || session.UploadID == "" {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("upload session is not multipart")
		}
		if session.UploadID != uploadID {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("upload_id does not match upload session")
		}
		if client, ok := uc.multipartStorageClient(); ok {
			if err := client.AbortMultipartUpload(ctx, session.RawObjectKey, session.UploadID); err != nil {
				return nil, err
			}
		}
	}
	if hasStore {
		if err := store.AbortUploadSession(ctx, videoID); err != nil {
			return nil, err
		}
	} else if asset.GetStatus() == vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		if err := uc.repo.UpdateAuditStatus(ctx, videoID, asset.GetAuditStatus(), vodv1.VideoStatus_VIDEO_STATUS_FAILED); err != nil {
			return nil, err
		}
	}
	return &vodv1.AbortUploadResponse{Aborted: true}, nil
}

// validateOwnerUID enforces fail-closed ownership checks for upload resources.
func validateOwnerUID(expectedOwner, callerOwner string) error {
	callerOwner = strings.TrimSpace(callerOwner)
	if callerOwner == "" {
		return commonv1.ErrorErrorReasonInvalidArgument("owner_uid is required")
	}
	if expectedOwner != callerOwner {
		return commonv1.ErrorErrorReasonForbidden("resource does not belong to owner")
	}
	return nil
}
