package data

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"google.golang.org/protobuf/proto"
)

// MemoryVodRepo provides a thread-safe in-memory implementation of biz.VodRepo for local dev & tests.
type MemoryVodRepo struct {
	mu           sync.RWMutex
	videos       map[string]*vodv1.VideoAsset
	shaIndex     map[string]map[string]struct{}
	videoSizes   map[string]int64
	updatedAt    map[string]time.Time
	sessions     map[string]*memoryUploadSession
	tiers        map[string]*memoryTierState
	watchHistory map[string]*memoryWatchHistory
	watchSeq     uint64
}

type memoryUploadSession struct {
	sessionID     string
	ownerUID      string
	rawKey        string
	sizeBytes     int64
	completed     bool
	expiresAt     time.Time
	createdAt     time.Time
	uploadMode    string
	uploadID      string
	partSizeBytes int64
	totalParts    int32
	sha256        string
}

type memoryTierState struct {
	stage       int16
	heatScore   int64
	hqQueuedAt  time.Time
	hqUpdatedAt time.Time
}

type memoryWatchHistory struct {
	item      *vodv1.WatchHistoryItem
	watchedAt time.Time
	seq       uint64
}

// NewMemoryVodRepo initializes a MemoryVodRepo.
func NewMemoryVodRepo() *MemoryVodRepo {
	return &MemoryVodRepo{
		videos:       make(map[string]*vodv1.VideoAsset),
		shaIndex:     make(map[string]map[string]struct{}),
		videoSizes:   make(map[string]int64),
		updatedAt:    make(map[string]time.Time),
		sessions:     make(map[string]*memoryUploadSession),
		tiers:        make(map[string]*memoryTierState),
		watchHistory: make(map[string]*memoryWatchHistory),
	}
}

var _ biz.UploadSessionGCStore = (*MemoryVodRepo)(nil)
var _ biz.TieredTranscodeStore = (*MemoryVodRepo)(nil)
var _ biz.MultipartSessionStore = (*MemoryVodRepo)(nil)
var _ biz.OptionalVideoFingerprintStore = (*MemoryVodRepo)(nil)
var _ biz.OptionalVideoDeleter = (*MemoryVodRepo)(nil)
var _ biz.HQUpgradeReleaseStore = (*MemoryVodRepo)(nil)
var _ biz.StuckVideoReaperStore = (*MemoryVodRepo)(nil)
var _ biz.OptionalInFlightVideoFinder = (*MemoryVodRepo)(nil)
var _ biz.OptionalInFlightVideoFinder = (*PostgresVodRepo)(nil)

func (r *MemoryVodRepo) FindReadyBySHA256(_ context.Context, sha string, sizeBytes int64) (*vodv1.VideoAsset, error) {
	if sizeBytes <= 0 {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no ready video for fingerprint and size")
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	candidates := r.shaIndex[sha]
	if len(candidates) == 0 {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no ready video for sha256")
	}
	for vid := range candidates {
		v, exists := r.videos[vid]
		if !exists || v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
			continue
		}
		storedSize, hasSize := r.videoSizes[vid]
		if !hasSize || storedSize <= 0 || storedSize != sizeBytes {
			continue
		}
		return proto.Clone(v).(*vodv1.VideoAsset), nil
	}
	return nil, commonv1.ErrorErrorReasonVideoNotFound("no ready video for sha256 and size")
}

func (r *MemoryVodRepo) FindInFlightByOwnerSHA256(_ context.Context, ownerUID, sha string, sizeBytes int64) (*vodv1.VideoAsset, error) {
	ownerUID = strings.TrimSpace(ownerUID)
	sha = strings.TrimSpace(sha)
	if ownerUID == "" || sha == "" || sizeBytes <= 0 {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no in-flight video for owner, fingerprint and size")
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	candidates := r.shaIndex[sha]
	if len(candidates) == 0 {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no in-flight video for sha256")
	}
	for vid := range candidates {
		v, exists := r.videos[vid]
		if !exists || v.GetOwnerUid() != ownerUID {
			continue
		}
		status := v.GetStatus()
		if status != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING && status != vodv1.VideoStatus_VIDEO_STATUS_AUDITING {
			continue
		}
		storedSize, hasSize := r.videoSizes[vid]
		if !hasSize || storedSize <= 0 || storedSize != sizeBytes {
			continue
		}
		return proto.Clone(v).(*vodv1.VideoAsset), nil
	}
	return nil, commonv1.ErrorErrorReasonVideoNotFound("no in-flight video for owner, sha256 and size")
}

func (r *MemoryVodRepo) CreateVideo(_ context.Context, asset *vodv1.VideoAsset) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.videos[asset.GetVideoId()] = proto.Clone(asset).(*vodv1.VideoAsset)
	created := time.Now()
	if asset.GetCreatedAtUnix() > 0 {
		created = time.Unix(asset.GetCreatedAtUnix(), 0)
	}
	if r.updatedAt == nil {
		r.updatedAt = make(map[string]time.Time)
	}
	r.updatedAt[asset.GetVideoId()] = created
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

func (r *MemoryVodRepo) SaveUploadSession(_ context.Context, videoID, ownerUID, rawKey string, sizeBytes int64, expiresAt time.Time) error {
	if expiresAt.IsZero() {
		expiresAt = time.Now().Add(15 * time.Minute)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[videoID] = &memoryUploadSession{
		sessionID:  "sess_" + randomIDHex(8),
		ownerUID:   ownerUID,
		rawKey:     rawKey,
		sizeBytes:  sizeBytes,
		completed:  false,
		expiresAt:  expiresAt,
		createdAt:  time.Now(),
		uploadMode: biz.UploadModeSingle,
	}
	return nil
}

// SaveMultipartUploadSession persists a multipart upload session for resume.
func (r *MemoryVodRepo) SaveMultipartUploadSession(_ context.Context, rec biz.MultipartSessionRecord) error {
	if strings.TrimSpace(rec.VideoID) == "" {
		return fmt.Errorf("vod: video_id is required for multipart session")
	}
	now := time.Now()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.ExpiresAt.IsZero() {
		rec.ExpiresAt = now.Add(24 * time.Hour)
	}
	if rec.UploadMode == "" {
		rec.UploadMode = biz.UploadModeMultipart
	}
	if rec.SessionID == "" {
		rec.SessionID = "sess_" + randomIDHex(8)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[rec.VideoID] = &memoryUploadSession{
		sessionID:     rec.SessionID,
		ownerUID:      rec.OwnerUID,
		rawKey:        rec.RawObjectKey,
		sizeBytes:     rec.SizeBytes,
		completed:     rec.Completed,
		expiresAt:     rec.ExpiresAt,
		createdAt:     rec.CreatedAt,
		uploadMode:    rec.UploadMode,
		uploadID:      rec.UploadID,
		partSizeBytes: rec.PartSizeBytes,
		totalParts:    rec.TotalParts,
		sha256:        rec.SHA256,
	}
	return nil
}

func memorySessionRecord(session *memoryUploadSession) *biz.MultipartSessionRecord {
	if session == nil {
		return nil
	}
	return &biz.MultipartSessionRecord{
		SessionID:     session.sessionID,
		VideoID:       "",
		OwnerUID:      session.ownerUID,
		RawObjectKey:  session.rawKey,
		SizeBytes:     session.sizeBytes,
		UploadMode:    session.uploadMode,
		UploadID:      session.uploadID,
		PartSizeBytes: session.partSizeBytes,
		TotalParts:    session.totalParts,
		SHA256:        session.sha256,
		Completed:     session.completed,
		ExpiresAt:     session.expiresAt,
		CreatedAt:     session.createdAt,
	}
}

// GetUploadSession returns the persisted upload session for a video.
func (r *MemoryVodRepo) GetUploadSession(_ context.Context, videoID string) (*biz.MultipartSessionRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	session, ok := r.sessions[videoID]
	if !ok || session == nil {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("upload session %s not found", videoID)
	}
	rec := memorySessionRecord(session)
	rec.VideoID = videoID
	return rec, nil
}

// FindResumableMultipartSession finds an incomplete, unexpired multipart session
// matching the owner, SHA256 and file size for cross-refresh resume.
func (r *MemoryVodRepo) FindResumableMultipartSession(_ context.Context, ownerUID, sha256 string, sizeBytes int64, now time.Time) (*biz.MultipartSessionRecord, error) {
	if now.IsZero() {
		now = time.Now()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var bestVideoID string
	var best *memoryUploadSession
	for videoID, session := range r.sessions {
		if session == nil || session.completed || session.uploadMode != biz.UploadModeMultipart || session.uploadID == "" {
			continue
		}
		if session.ownerUID != ownerUID || session.sha256 != sha256 || session.sizeBytes != sizeBytes {
			continue
		}
		if !session.expiresAt.After(now) {
			continue
		}
		if best == nil || session.expiresAt.After(best.expiresAt) {
			best = session
			bestVideoID = videoID
		}
	}
	if best == nil {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("no resumable multipart upload session")
	}
	rec := memorySessionRecord(best)
	rec.VideoID = bestVideoID
	return rec, nil
}

// AbortUploadSession removes the upload session and marks an uploading video FAILED.
func (r *MemoryVodRepo) AbortUploadSession(_ context.Context, videoID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, videoID)
	if video, ok := r.videos[videoID]; ok && video != nil &&
		video.GetStatus() == vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		video.Status = vodv1.VideoStatus_VIDEO_STATUS_FAILED
		r.touchLocked(videoID)
	}
	return nil
}

// DeleteUploadingVideo removes an orphaned video record created by a failed
// CreateUploadSession, but only while it is still in the UPLOADING state.
// Videos already transcoding or playable are never deleted.
func (r *MemoryVodRepo) DeleteUploadingVideo(_ context.Context, videoID string) error {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	video, ok := r.videos[videoID]
	if !ok || video == nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		return nil
	}
	delete(r.videos, videoID)
	delete(r.updatedAt, videoID)
	delete(r.videoSizes, videoID)
	delete(r.sessions, videoID)
	for sha, videoIDs := range r.shaIndex {
		delete(videoIDs, videoID)
		if len(videoIDs) == 0 {
			delete(r.shaIndex, sha)
		}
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
	if v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_UPLOADING {
		return commonv1.ErrorErrorReasonInvalidArgument("video is not in UPLOADING state")
	}
	v.Status = vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING
	r.touchLocked(videoID)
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
	stage := strings.ToLower(strings.TrimSpace(req.GetStage()))
	if stage == "hq" && (v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY || !req.GetSuccess()) {
		log.Printf("vod transcode: ignoring HQ callback for video %s (status=%s success=%v)",
			req.GetVideoId(), v.GetStatus(), req.GetSuccess())
		return proto.Clone(v).(*vodv1.VideoAsset), nil
	}
	if !req.GetSuccess() {
		v.Status = vodv1.VideoStatus_VIDEO_STATUS_FAILED
		r.touchLocked(req.GetVideoId())
		return proto.Clone(v).(*vodv1.VideoAsset), nil
	}
	if v.GetStatus() == vodv1.VideoStatus_VIDEO_STATUS_READY {
		// Stage-2 HQ callback on an already-live video: keep it READY, merge
		// new profiles and advance transcode_stage to HQ_READY.
		if hls := strings.TrimSpace(req.GetHlsManifestPath()); hls != "" {
			v.HlsManifestPath = hls
		}
		if dash := strings.TrimSpace(req.GetDashManifestPath()); dash != "" {
			v.DashManifestPath = dash
		}
		added := cloneProfiles(req.GetProfiles())
		fallback := strings.TrimSpace(req.GetHlsManifestPath())
		if fallback != "" {
			for _, profile := range added {
				if strings.TrimSpace(profile.GetPlaylistPath()) == "" {
					profile.PlaylistPath = fallback
				}
			}
		}
		v.Profiles = mergeProfiles(v.Profiles, added)
		state := r.ensureTierLocked(req.GetVideoId())
		state.stage = biz.TranscodeStageHQReady
		state.hqUpdatedAt = time.Now()
		r.touchLocked(req.GetVideoId())
		return proto.Clone(v).(*vodv1.VideoAsset), nil
	}
	if v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING &&
		v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_AUDITING {
		return nil, commonv1.ErrorErrorReasonInvalidArgument(
			"video %s cannot accept transcode success in current status %s",
			req.GetVideoId(), v.GetStatus())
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
	r.touchLocked(req.GetVideoId())
	return proto.Clone(v).(*vodv1.VideoAsset), nil
}

func (r *MemoryVodRepo) touchLocked(videoID string) {
	if r.updatedAt == nil {
		r.updatedAt = make(map[string]time.Time)
	}
	r.updatedAt[videoID] = time.Now()
}

func (r *MemoryVodRepo) ensureTierLocked(videoID string) *memoryTierState {
	if r.tiers == nil {
		r.tiers = make(map[string]*memoryTierState)
	}
	state, ok := r.tiers[videoID]
	if !ok || state == nil {
		state = &memoryTierState{stage: biz.TranscodeStageFastOnly}
		r.tiers[videoID] = state
	}
	if state.stage == 0 {
		state.stage = biz.TranscodeStageFastOnly
	}
	return state
}

func cloneProfiles(profiles []*commonv1.MediaProfile) []*commonv1.MediaProfile {
	out := make([]*commonv1.MediaProfile, 0, len(profiles))
	for _, profile := range profiles {
		if profile == nil {
			continue
		}
		out = append(out, proto.Clone(profile).(*commonv1.MediaProfile))
	}
	return out
}

func profileMergeKey(profile *commonv1.MediaProfile) string {
	if profile == nil {
		return ""
	}
	return strings.TrimSpace(profile.GetQuality()) + "|" + strconv.Itoa(int(profile.GetCodec()))
}

func mergeProfiles(existing, added []*commonv1.MediaProfile) []*commonv1.MediaProfile {
	merged := make([]*commonv1.MediaProfile, 0, len(existing)+len(added))
	index := make(map[string]int, len(existing)+len(added))
	for _, profile := range existing {
		if profile == nil {
			continue
		}
		key := profileMergeKey(profile)
		clone := proto.Clone(profile).(*commonv1.MediaProfile)
		if pos, ok := index[key]; ok {
			merged[pos] = clone
			continue
		}
		index[key] = len(merged)
		merged = append(merged, clone)
	}
	for _, profile := range added {
		if profile == nil {
			continue
		}
		key := profileMergeKey(profile)
		clone := proto.Clone(profile).(*commonv1.MediaProfile)
		if pos, ok := index[key]; ok {
			merged[pos] = clone
			continue
		}
		index[key] = len(merged)
		merged = append(merged, clone)
	}
	return merged
}

// ClaimHQUpgrade atomically claims a READY, FAST_ONLY video for HQ upgrading.
func (r *MemoryVodRepo) ClaimHQUpgrade(_ context.Context, videoID string, heatScore int64) (*biz.HeatUpgradeCandidate, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.videos[videoID]
	if !ok || v.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		return nil, false, nil
	}
	state := r.ensureTierLocked(videoID)
	if state.stage != biz.TranscodeStageFastOnly {
		return nil, false, nil
	}
	rawKey := ""
	if session, ok := r.sessions[videoID]; ok && session != nil {
		rawKey = session.rawKey
	}
	state.stage = biz.TranscodeStageHQQueued
	state.heatScore = heatScore
	state.hqQueuedAt = time.Now()
	r.touchLocked(videoID)
	return &biz.HeatUpgradeCandidate{
		VideoID:      videoID,
		RawObjectKey: rawKey,
		EnableDRM:    v.GetDrmEnabled(),
		HeatScore:    heatScore,
	}, true, nil
}

// ReleaseHQUpgradeClaim rolls an undispatched HQ_QUEUED claim back to FAST_ONLY.
func (r *MemoryVodRepo) ReleaseHQUpgradeClaim(_ context.Context, videoID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, ok := r.tiers[videoID]
	if ok && state != nil && state.stage == biz.TranscodeStageHQQueued {
		state.stage = biz.TranscodeStageFastOnly
		state.hqQueuedAt = time.Time{}
		r.touchLocked(videoID)
	}
	return nil
}

// MarkHQReady advances a video to the HQ_READY transcode stage.
func (r *MemoryVodRepo) MarkHQReady(_ context.Context, videoID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.videos[videoID]; !ok {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	state := r.ensureTierLocked(videoID)
	state.stage = biz.TranscodeStageHQReady
	state.hqUpdatedAt = time.Now()
	r.touchLocked(videoID)
	return nil
}

// ReleaseHQUpgrade rolls back an HQ_QUEUED video to FAST_ONLY, or permanently
// marks it HQ_UNAVAILABLE. It never changes the video's playback status.
func (r *MemoryVodRepo) ReleaseHQUpgrade(_ context.Context, videoID string, permanent bool, reason string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return false, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	state, ok := r.tiers[videoID]
	if !ok || state == nil || state.stage != biz.TranscodeStageHQQueued {
		return false, nil
	}
	if permanent {
		state.stage = biz.TranscodeStageHQUnavailable
		log.Printf("vod audit: video %s marked HQ_UNAVAILABLE (reason=%q)", videoID, reason)
	} else {
		state.stage = biz.TranscodeStageFastOnly
		log.Printf("vod audit: video %s HQ_QUEUED rolled back to FAST_ONLY (reason=%q)", videoID, reason)
	}
	state.hqQueuedAt = time.Time{}
	r.touchLocked(videoID)
	return true, nil
}

// ReapStuckTranscodingVideos marks videos stuck in TRANSCODING before the
// cutoff as FAILED. The operation is idempotent.
func (r *MemoryVodRepo) ReapStuckTranscodingVideos(_ context.Context, before time.Time) (int64, error) {
	if before.IsZero() {
		before = time.Now()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var reaped int64
	for videoID, video := range r.videos {
		if video == nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING {
			continue
		}
		updated := r.updatedAt[videoID]
		if updated.IsZero() {
			continue
		}
		if !updated.Before(before) {
			continue
		}
		video.Status = vodv1.VideoStatus_VIDEO_STATUS_FAILED
		r.updatedAt[videoID] = time.Now()
		reaped++
		log.Printf("vod audit: reaped stuck TRANSCODING video %s as FAILED (threshold %s)",
			videoID, before.UTC().Format(time.RFC3339))
	}
	return reaped, nil
}

// ReconcileStuckHQUpgrades rolls videos stuck in HQ_QUEUED before the cutoff
// back to FAST_ONLY. The operation is idempotent.
func (r *MemoryVodRepo) ReconcileStuckHQUpgrades(_ context.Context, before time.Time) (int64, error) {
	if before.IsZero() {
		before = time.Now()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var reconciled int64
	for videoID, state := range r.tiers {
		if state == nil || state.stage != biz.TranscodeStageHQQueued {
			continue
		}
		updated := state.hqQueuedAt
		if updated.IsZero() {
			updated = r.updatedAt[videoID]
		}
		if updated.IsZero() || !updated.Before(before) {
			continue
		}
		state.stage = biz.TranscodeStageFastOnly
		state.hqQueuedAt = time.Time{}
		r.touchLocked(videoID)
		reconciled++
		log.Printf("vod audit: reconciled stuck HQ_QUEUED video %s back to FAST_ONLY (threshold %s)",
			videoID, before.UTC().Format(time.RFC3339))
	}
	return reconciled, nil
}

// TranscodeStage returns the persisted tier stage for a video.
func (r *MemoryVodRepo) TranscodeStage(videoID string) int16 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if state, ok := r.tiers[videoID]; ok && state != nil && state.stage != 0 {
		return state.stage
	}
	return biz.TranscodeStageFastOnly
}

// HeatScore returns the persisted heat score for a video.
func (r *MemoryVodRepo) HeatScore(videoID string) int64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if state, ok := r.tiers[videoID]; ok && state != nil {
		return state.heatScore
	}
	return 0
}

// HQUpdatedAt returns the HQ completion timestamp for a video.
func (r *MemoryVodRepo) HQUpdatedAt(videoID string) time.Time {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if state, ok := r.tiers[videoID]; ok && state != nil {
		return state.hqUpdatedAt
	}
	return time.Time{}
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
	r.touchLocked(videoID)
	return nil
}

// RegisterReadySHA256 indexes a ready video's SHA256 hash for instant deduplication.
func (r *MemoryVodRepo) RegisterReadySHA256(sha, videoID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.indexSHALocked(sha, videoID)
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
	r.indexSHALocked(sha, videoID)
	return nil
}

// SetVideoFingerprint implements biz.OptionalVideoFingerprintStore for
// in-memory uploads, persisting both the fingerprint and declared file size.
func (r *MemoryVodRepo) SetVideoFingerprint(_ context.Context, videoID, sha string, sizeBytes int64) error {
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.videos[videoID]; !ok {
		return commonv1.ErrorErrorReasonVideoNotFound("video %s not found", videoID)
	}
	r.videoSizes[videoID] = sizeBytes
	if sha = strings.TrimSpace(sha); sha != "" {
		r.indexSHALocked(sha, videoID)
	}
	return nil
}

func (r *MemoryVodRepo) indexSHALocked(sha, videoID string) {
	if sha == "" || videoID == "" {
		return
	}
	videos := r.shaIndex[sha]
	if videos == nil {
		videos = make(map[string]struct{})
		r.shaIndex[sha] = videos
	}
	videos[videoID] = struct{}{}
}

// MinioStorageSigner issues S3/MinIO AWS SigV4 presigned PUT URLs and tusd endpoints.
type MinioStorageSigner struct {
	Endpoint       string
	PublicEndpoint string
	Bucket         string
	TusEndpoint    string
	AccessKey      string
	Secret         string
	Region         string
}

// NewMinioStorageSigner constructs a MinioStorageSigner from environment or local defaults.
func NewMinioStorageSigner() *MinioStorageSigner {
	cfg := LoadMinioConfigFromEnv()
	return &MinioStorageSigner{
		Endpoint:       cfg.Endpoint,
		PublicEndpoint: cfg.PublicEndpoint,
		Bucket:         cfg.RawBucket,
		TusEndpoint:    envOr("TUS_ENDPOINT", "http://localhost:1080/files/"),
		AccessKey:      cfg.AccessKey,
		Secret:         cfg.SecretKey,
		Region:         cfg.Region,
	}
}

func (s *MinioStorageSigner) PresignUpload(_ context.Context, ownerUID, videoID, filename string, _ int64) (biz.UploadPresign, error) {
	ext := filepath.Ext(filename)
	rawKey := fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, ext)
	ttl := 15 * time.Minute
	exp := time.Now().Add(ttl).Unix()
	uploadURL, err := PresignS3URL(http.MethodPut, s.publicEndpoint(), s.AccessKey, s.Secret, s.Region, s.Bucket, rawKey, ttl, time.Now())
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
