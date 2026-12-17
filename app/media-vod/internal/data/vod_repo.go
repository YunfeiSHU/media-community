package data

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"google.golang.org/protobuf/proto"
)

// MemoryVodRepo provides a thread-safe in-memory implementation of biz.VodRepo for local dev & tests.
type MemoryVodRepo struct {
	mu       sync.RWMutex
	videos   map[string]*vodv1.VideoAsset
	shaIndex map[string]string
	sessions map[string]*memoryUploadSession
}

type memoryUploadSession struct {
	ownerUID  string
	rawKey    string
	completed bool
	expiresAt time.Time
}

// NewMemoryVodRepo initializes a MemoryVodRepo.
func NewMemoryVodRepo() *MemoryVodRepo {
	return &MemoryVodRepo{
		videos:   make(map[string]*vodv1.VideoAsset),
		shaIndex: make(map[string]string),
		sessions: make(map[string]*memoryUploadSession),
	}
}

var _ biz.UploadSessionGCStore = (*MemoryVodRepo)(nil)

func (r *MemoryVodRepo) FindReadyBySHA256(_ context.Context, sha string) (*vodv1.VideoAsset, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	vid, ok := r.shaIndex[sha]
	if !ok {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no ready video for sha256")
	}
	v, exists := r.videos[vid]
	if !exists || v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no ready video for sha256")
	}
	return proto.Clone(v).(*vodv1.VideoAsset), nil
}

func (r *MemoryVodRepo) CreateVideo(_ context.Context, asset *vodv1.VideoAsset) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.videos[asset.GetVideoId()] = proto.Clone(asset).(*vodv1.VideoAsset)
	return nil
}

func (r *MemoryVodRepo) GetVideo(_ context.Context, videoID string) (*vodv1.VideoAsset, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.videos[videoID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	return proto.Clone(v).(*vodv1.VideoAsset), nil
}

func (r *MemoryVodRepo) ListVideos(_ context.Context, ownerUID string, onlyReady bool, page, pageSize int32) ([]*vodv1.VideoAsset, int64, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var filtered []*vodv1.VideoAsset
	for _, v := range r.videos {
		if ownerUID != "" && v.GetOwnerUid() != ownerUID {
			continue
		}
		if onlyReady && v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
			continue
		}
		filtered = append(filtered, proto.Clone(v).(*vodv1.VideoAsset))
	}
	total := int64(len(filtered))
	start := int((page - 1) * pageSize)
	if start >= len(filtered) {
		return nil, total, nil
	}
	end := start + int(pageSize)
	if end > len(filtered) {
		end = len(filtered)
	}
	return filtered[start:end], total, nil
}

func (r *MemoryVodRepo) SaveUploadSession(_ context.Context, videoID, ownerUID, rawKey string, _ int64, expiresAt time.Time) error {
	if expiresAt.IsZero() {
		expiresAt = time.Now().Add(15 * time.Minute)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[videoID] = &memoryUploadSession{
		ownerUID:  ownerUID,
		rawKey:    rawKey,
		completed: false,
		expiresAt: expiresAt,
	}
	return nil
}

func (r *MemoryVodRepo) MarkUploadCompleted(_ context.Context, videoID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.videos[videoID]
	if !ok {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	v.Status = vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING
	if session, ok := r.sessions[videoID]; ok && session != nil {
		session.completed = true
	}
	return nil
}

// CleanupExpiredUploadSessions removes expired incomplete upload sessions for
// videos that are still UPLOADING. Completed, unexpired, active transcoding and
// READY sessions are preserved. The operation is idempotent.
func (r *MemoryVodRepo) CleanupExpiredUploadSessions(_ context.Context, before time.Time) (int64, error) {
	if before.IsZero() {
		before = time.Now()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var removed int64
	for videoID, session := range r.sessions {
		if session == nil || session.completed {
			continue
		}
		if !session.expiresAt.Before(before) {
			continue
		}
		video, ok := r.videos[videoID]
		if !ok || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
			continue
		}
		delete(r.sessions, videoID)
		removed++
	}
	return removed, nil
}

func (r *MemoryVodRepo) UpdateTranscodeResult(_ context.Context, req *vodv1.UpdateTranscodeResultRequest) (*vodv1.VideoAsset, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.videos[req.GetVideoId()]
	if !ok {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("video %s not found", req.GetVideoId())
	}
	if !req.GetSuccess() {
		v.Status = vodv1.VideoStatus_VIDEO_STATUS_FAILED
		return proto.Clone(v).(*vodv1.VideoAsset), nil
	}
	v.Status = vodv1.VideoStatus_VIDEO_STATUS_AUDITING
	v.DurationMs = req.GetDurationMs()
	v.CoverUrl = req.GetCoverPath()
	v.SpriteUrl = req.GetSpritePath()
	v.DashManifestPath = req.GetDashManifestPath()
	v.HlsManifestPath = req.GetHlsManifestPath()
	v.DrmEnabled = req.GetDrmEnabled()
	v.WatermarkSeed = req.GetWatermarkSeed()
	v.Profiles = req.GetProfiles()
	return proto.Clone(v).(*vodv1.VideoAsset), nil
}

func (r *MemoryVodRepo) UpdateAuditStatus(_ context.Context, videoID string, audit commonv1.MediaAuditStatus, status vodv1.VideoStatus) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.videos[videoID]
	if !ok {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	v.AuditStatus = audit
	v.Status = status
	return nil
}

// RegisterReadySHA256 indexes a ready video's SHA256 hash for instant deduplication.
func (r *MemoryVodRepo) RegisterReadySHA256(sha, videoID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shaIndex[sha] = videoID
}

// SetVideoSHA256 implements biz.OptionalVideoSHAStore for in-memory uploads.
func (r *MemoryVodRepo) SetVideoSHA256(_ context.Context, videoID, sha string) error {
	if sha == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.videos[videoID]; !ok {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	r.shaIndex[sha] = videoID
	return nil
}

// MinioStorageSigner issues S3/MinIO AWS SigV4 presigned PUT URLs and tusd endpoints.
type MinioStorageSigner struct {
	Endpoint    string
	Bucket      string
	TusEndpoint string
	AccessKey   string
	Secret      string
	Region      string
}

// NewMinioStorageSigner constructs a MinioStorageSigner from environment or local defaults.
func NewMinioStorageSigner() *MinioStorageSigner {
	cfg := LoadMinioConfigFromEnv()
	return &MinioStorageSigner{
		Endpoint:    cfg.PublicEndpoint,
		Bucket:      cfg.RawBucket,
		TusEndpoint: envOr("TUS_ENDPOINT", "http://localhost:1080/files/"),
		AccessKey:   cfg.AccessKey,
		Secret:      cfg.SecretKey,
		Region:      cfg.Region,
	}
}

func (s *MinioStorageSigner) PresignUpload(_ context.Context, ownerUID, videoID, filename string, _ int64) (biz.UploadPresign, error) {
	ext := filepath.Ext(filename)
	rawKey := fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, ext)
	ttl := 15 * time.Minute
	exp := time.Now().Add(ttl).Unix()
	uploadURL, err := PresignS3URL(http.MethodPut, s.Endpoint, s.AccessKey, s.Secret, s.Region, s.Bucket, rawKey, ttl, time.Now())
	if err != nil {
		return biz.UploadPresign{}, err
	}
	return biz.UploadPresign{
		UploadURL:     uploadURL,
		TusEndpoint:   s.TusEndpoint,
		RawObjectKey:  rawKey,
		ExpiresAtUnix: exp,
	}, nil
}

// NewLocalTemporalClientWithRepo constructs a LocalTemporalClient wired to MemoryVodRepo.
func NewLocalTemporalClientWithRepo(repo *MemoryVodRepo) *LocalTemporalClient {
	c := NewLocalTemporalClient()
	c.AttachRepo(repo)
	return c
}
