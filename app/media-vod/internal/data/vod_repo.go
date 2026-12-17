package data

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
	sessions map[string]string
}

// NewMemoryVodRepo initializes a MemoryVodRepo.
func NewMemoryVodRepo() *MemoryVodRepo {
	return &MemoryVodRepo{
		videos:   make(map[string]*vodv1.VideoAsset),
		shaIndex: make(map[string]string),
		sessions: make(map[string]string),
	}
}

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

func (r *MemoryVodRepo) SaveUploadSession(_ context.Context, videoID, ownerUID, rawKey string, _ int64, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[videoID] = ownerUID + ":" + rawKey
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
	return nil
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

// MinioStorageSigner issues S3/MinIO presigned PUT URLs and tusd endpoints.
type MinioStorageSigner struct {
	Endpoint    string
	Bucket      string
	TusEndpoint string
	Secret      string
}

// NewMinioStorageSigner constructs a MinioStorageSigner with local defaults.
func NewMinioStorageSigner() *MinioStorageSigner {
	return &MinioStorageSigner{
		Endpoint:    "http://localhost:9000",
		Bucket:      "raw-upload",
		TusEndpoint: "http://localhost:1080/files/",
		Secret:      "minioadmin",
	}
}

func (s *MinioStorageSigner) PresignUpload(_ context.Context, ownerUID, videoID, filename string, _ int64) (biz.UploadPresign, error) {
	ext := filepath.Ext(filename)
	rawKey := fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, ext)
	exp := time.Now().Add(15 * time.Minute).Unix()
	mac := hmac.New(sha256.New, []byte(s.Secret))
	_, _ = fmt.Fprintf(mac, "%s:%d", rawKey, exp)
	sig := hex.EncodeToString(mac.Sum(nil))[:16]
	return biz.UploadPresign{
		UploadURL:     fmt.Sprintf("%s/%s/%s?X-Amz-Expires=900&X-Amz-Signature=%s", s.Endpoint, s.Bucket, rawKey, sig),
		TusEndpoint:   s.TusEndpoint,
		RawObjectKey:  rawKey,
		ExpiresAtUnix: exp,
	}, nil
}

// LocalTemporalClient simulates Temporal workflow submission in local dev and tests.
type LocalTemporalClient struct {
	mu        sync.Mutex
	Submitted []string
}

// NewLocalTemporalClient constructs a LocalTemporalClient.
func NewLocalTemporalClient() *LocalTemporalClient {
	return &LocalTemporalClient{}
}

func (c *LocalTemporalClient) StartVodTranscodeDAG(_ context.Context, videoID, _ string, _ bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	wfID := "wf-vod-" + videoID
	c.Submitted = append(c.Submitted, wfID)
	return wfID, nil
}
